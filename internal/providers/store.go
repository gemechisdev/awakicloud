package providers

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gemechischala/awaki/internal/llm"
	"github.com/google/uuid"
)

// Cloud is optional durable storage (e.g. Telegram storage chat).
type Cloud interface {
	LoadProvidersJSON() ([]byte, error)
	SaveProvidersJSON(data []byte) error
}

// Store persists providers and models as JSON (runtime-configurable, Awaki-style).
type Store struct {
	mu    sync.RWMutex
	path  string
	cfg   ConfigFile
	cloud Cloud
	rev   atomic.Uint64 // bumped on every persisted change

	healthMu    sync.Mutex
	health      map[string]Health // by model record id, see health.go
	healthSaved time.Time
}

// Revision changes whenever providers/models are modified. Callers use it to
// know when a cached LLM client no longer matches the stored configuration.
func (s *Store) Revision() uint64 { return s.rev.Load() }

func NewStore(dataDir string) (*Store, error) {
	return NewStoreWithCloud(dataDir, nil)
}

func NewStoreWithCloud(dataDir string, cloud Cloud) (*Store, error) {
	path := filepath.Join(dataDir, "providers.json")
	s := &Store{path: path, cloud: cloud}
	if err := s.load(); err != nil {
		if !os.IsNotExist(err) {
			return nil, err
		}
		s.cfg = ConfigFile{}
	}
	// Prefer cloud when local has no providers (fresh deploy).
	if len(s.cfg.Providers) == 0 && cloud != nil {
		if data, err := cloud.LoadProvidersJSON(); err == nil && len(data) > 0 {
			if json.Unmarshal(data, &s.cfg) == nil && len(s.cfg.Providers) > 0 {
				_ = os.MkdirAll(filepath.Dir(path), 0o755)
				_ = os.WriteFile(path, data, 0o600)
			}
		}
	}
	if len(s.cfg.Providers) == 0 {
		_ = s.saveLocalOnly()
	}
	return s, nil
}

func (s *Store) SetCloud(cloud Cloud) {
	s.mu.Lock()
	s.cloud = cloud
	s.mu.Unlock()
	// hydrate if still empty
	s.mu.RLock()
	empty := len(s.cfg.Providers) == 0
	s.mu.RUnlock()
	if empty && cloud != nil {
		if data, err := cloud.LoadProvidersJSON(); err == nil && len(data) > 0 {
			var cfg ConfigFile
			if json.Unmarshal(data, &cfg) == nil {
				s.mu.Lock()
				s.cfg = cfg
				s.mu.Unlock()
				_ = s.saveLocalOnly()
			}
		}
	}
}

func (s *Store) load() error {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, &s.cfg)
}

func (s *Store) saveLocalOnly() error {
	s.rev.Add(1)
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s.cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.path, data, 0o600)
}

func (s *Store) save() error {
	if err := s.saveLocalOnly(); err != nil {
		return err
	}
	if s.cloud != nil {
		data, err := json.MarshalIndent(s.cfg, "", "  ")
		if err == nil {
			if err := s.cloud.SaveProvidersJSON(data); err != nil {
				// local is source of truth for this process; cloud is best-effort durable
				_ = err
			}
		}
	}
	return nil
}

func (s *Store) Snapshot() ConfigFile {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := ConfigFile{ActiveModelID: s.cfg.ActiveModelID, ImageGenModelID: s.cfg.ImageGenModelID}
	out.Providers = append([]Provider(nil), s.cfg.Providers...)
	out.Models = append([]Model(nil), s.cfg.Models...)
	return out
}

// ImportConfig merges (or replaces) providers and models from an export, preserving
// original IDs when possible so model→provider links stay valid. When a provider's
// ID is missing locally but the same name (or name+base URL) already exists, models
// are remapped onto that local provider. When overwrite is true, matching records
// are replaced; otherwise existing IDs are left alone.
func (s *Store) ImportConfig(incoming ConfigFile, overwrite bool) (providersAdded, modelsAdded int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	byProvID := make(map[string]int, len(s.cfg.Providers))
	for i, p := range s.cfg.Providers {
		byProvID[p.ID] = i
	}

	// oldExportProviderID → localProviderID
	idMap := map[string]string{}

	for _, p := range incoming.Providers {
		origID := strings.TrimSpace(p.ID)
		if origID == "" {
			origID = uuid.NewString()
			p.ID = origID
		}
		p.Name = strings.TrimSpace(p.Name)
		p.BaseURL = strings.TrimRight(strings.TrimSpace(p.BaseURL), "/")
		p.APIKey = strings.TrimSpace(p.APIKey)
		if p.Name == "" || p.BaseURL == "" {
			continue
		}

		if idx, ok := byProvID[p.ID]; ok {
			idMap[origID] = p.ID
			if overwrite {
				s.cfg.Providers[idx] = p
				providersAdded++
			}
			continue
		}

		// Match existing by name+base (stable across re-imports with new UUIDs)
		matchedLocal := ""
		for _, cur := range s.cfg.Providers {
			if strings.EqualFold(cur.Name, p.Name) && cur.BaseURL == p.BaseURL {
				matchedLocal = cur.ID
				break
			}
		}
		if matchedLocal == "" {
			for _, cur := range s.cfg.Providers {
				if strings.EqualFold(cur.Name, p.Name) {
					matchedLocal = cur.ID
					break
				}
			}
		}
		if matchedLocal != "" {
			idMap[origID] = matchedLocal
			if overwrite {
				if idx, ok := byProvID[matchedLocal]; ok {
					p.ID = matchedLocal // keep local id
					s.cfg.Providers[idx] = p
					providersAdded++
				}
			}
			continue
		}

		// Brand new provider — keep exported ID
		s.cfg.Providers = append(s.cfg.Providers, p)
		byProvID[p.ID] = len(s.cfg.Providers) - 1
		idMap[origID] = p.ID
		providersAdded++
	}

	byProvID = make(map[string]int, len(s.cfg.Providers))
	for i, p := range s.cfg.Providers {
		byProvID[p.ID] = i
	}
	byModelID := make(map[string]int, len(s.cfg.Models))
	for i, m := range s.cfg.Models {
		byModelID[m.ID] = i
	}

	for _, m := range incoming.Models {
		if m.ID == "" {
			m.ID = uuid.NewString()
		}
		m.ProviderID = strings.TrimSpace(m.ProviderID)
		m.ModelID = strings.TrimSpace(m.ModelID)
		m.DisplayName = strings.TrimSpace(m.DisplayName)
		if m.ProviderID == "" || m.ModelID == "" {
			continue
		}
		if mapped, ok := idMap[m.ProviderID]; ok {
			m.ProviderID = mapped
		}
		if _, ok := byProvID[m.ProviderID]; !ok {
			continue
		}
		if m.DisplayName == "" {
			m.DisplayName = m.ModelID
		}
		if m.Capabilities == (Capabilities{}) {
			m.Capabilities = Capabilities{
				Tools: true, Images: true, ImageGeneration: false, Streaming: true, MaxTokensParameter: true,
			}
		}
		if idx, ok := byModelID[m.ID]; ok {
			if overwrite {
				s.cfg.Models[idx] = m
				modelsAdded++
			}
			continue
		}
		dup := false
		if !overwrite {
			for _, cur := range s.cfg.Models {
				if cur.ProviderID == m.ProviderID && cur.ModelID == m.ModelID {
					dup = true
					break
				}
			}
		}
		if dup {
			continue
		}
		s.cfg.Models = append(s.cfg.Models, m)
		byModelID[m.ID] = len(s.cfg.Models) - 1
		modelsAdded++
	}

	if incoming.ActiveModelID != "" {
		if _, ok := byModelID[incoming.ActiveModelID]; ok {
			s.cfg.ActiveModelID = incoming.ActiveModelID
		} else if s.cfg.ActiveModelID == "" && len(s.cfg.Models) > 0 {
			s.cfg.ActiveModelID = s.cfg.Models[0].ID
		}
	}
	if incoming.ImageGenModelID != "" {
		if _, ok := byModelID[incoming.ImageGenModelID]; ok {
			s.cfg.ImageGenModelID = incoming.ImageGenModelID
		}
	}

	if err := s.save(); err != nil {
		return providersAdded, modelsAdded, err
	}
	return providersAdded, modelsAdded, nil
}

// --- Providers CRUD ---

func (s *Store) ListProviders() []Provider {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]Provider(nil), s.cfg.Providers...)
}

func (s *Store) GetProvider(id string) (Provider, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.cfg.Providers {
		if p.ID == id {
			return p, true
		}
	}
	return Provider{}, false
}

func (s *Store) AddProvider(name, baseURL string, protocol Protocol, apiKey string) (Provider, error) {
	name = strings.TrimSpace(name)
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	apiKey = strings.TrimSpace(apiKey)
	if name == "" {
		return Provider{}, fmt.Errorf("name is required")
	}
	if baseURL == "" {
		return Provider{}, fmt.Errorf("base_url is required (no hardcoded defaults — set the endpoint like the Awaki app)")
	}
	if apiKey == "" {
		return Provider{}, fmt.Errorf("api_key is required")
	}
	if protocol == "" {
		return Provider{}, fmt.Errorf("protocol is required")
	}
	p := Provider{
		ID:       uuid.NewString(),
		Name:     name,
		BaseURL:  baseURL,
		Protocol: protocol,
		APIKey:   apiKey,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.Providers = append(s.cfg.Providers, p)
	if err := s.save(); err != nil {
		return Provider{}, err
	}
	return p, nil
}

func (s *Store) UpdateProvider(id string, name, baseURL, apiKey *string, protocol *Protocol) (Provider, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, p := range s.cfg.Providers {
		if p.ID != id {
			continue
		}
		if name != nil && strings.TrimSpace(*name) != "" {
			p.Name = strings.TrimSpace(*name)
		}
		if baseURL != nil && strings.TrimSpace(*baseURL) != "" {
			p.BaseURL = strings.TrimRight(strings.TrimSpace(*baseURL), "/")
		}
		if apiKey != nil && strings.TrimSpace(*apiKey) != "" {
			p.APIKey = strings.TrimSpace(*apiKey)
		}
		if protocol != nil && *protocol != "" {
			p.Protocol = *protocol
		}
		s.cfg.Providers[i] = p
		if err := s.save(); err != nil {
			return Provider{}, err
		}
		return p, nil
	}
	return Provider{}, fmt.Errorf("provider %q not found", id)
}

func (s *Store) DeleteProvider(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	found := false
	out := s.cfg.Providers[:0]
	for _, p := range s.cfg.Providers {
		if p.ID == id {
			found = true
			continue
		}
		out = append(out, p)
	}
	if !found {
		return fmt.Errorf("provider %q not found", id)
	}
	s.cfg.Providers = out
	// Drop models bound to this provider
	models := s.cfg.Models[:0]
	for _, m := range s.cfg.Models {
		if m.ProviderID == id {
			if s.cfg.ActiveModelID == m.ID {
				s.cfg.ActiveModelID = ""
			}
			continue
		}
		models = append(models, m)
	}
	s.cfg.Models = models
	return s.save()
}

// --- Models CRUD ---

func (s *Store) ListModels() []Model {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]Model(nil), s.cfg.Models...)
}

func (s *Store) ListModelsByProvider(providerID string) []Model {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Model
	for _, m := range s.cfg.Models {
		if m.ProviderID == providerID {
			out = append(out, m)
		}
	}
	return out
}

func (s *Store) GetModel(id string) (Model, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, m := range s.cfg.Models {
		if m.ID == id {
			return m, true
		}
	}
	return Model{}, false
}

func (s *Store) AddModel(providerID, modelID, displayName string, contextWindow int) (Model, error) {
	providerID = strings.TrimSpace(providerID)
	modelID = strings.TrimSpace(modelID)
	displayName = strings.TrimSpace(displayName)
	if providerID == "" || modelID == "" {
		return Model{}, fmt.Errorf("provider_id and model_id are required")
	}
	if _, ok := s.GetProvider(providerID); !ok {
		// re-check under lock below
	}
	if displayName == "" {
		displayName = modelID
	}
	m := Model{
		ID:            uuid.NewString(),
		ProviderID:    providerID,
		ModelID:       modelID,
		DisplayName:   displayName,
		ContextWindow: contextWindow,
		Capabilities: Capabilities{
			Tools: true, Images: true, ImageGeneration: false, Streaming: true, MaxTokensParameter: true,
		},
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	found := false
	for _, p := range s.cfg.Providers {
		if p.ID == providerID {
			found = true
			break
		}
	}
	if !found {
		return Model{}, fmt.Errorf("provider %q not found", providerID)
	}
	s.cfg.Models = append(s.cfg.Models, m)
	if s.cfg.ActiveModelID == "" {
		s.cfg.ActiveModelID = m.ID
	}
	if err := s.save(); err != nil {
		return Model{}, err
	}
	return m, nil
}

func (s *Store) DeleteModel(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	found := false
	out := s.cfg.Models[:0]
	for _, m := range s.cfg.Models {
		if m.ID == id {
			found = true
			if s.cfg.ActiveModelID == id {
				s.cfg.ActiveModelID = ""
			}
			continue
		}
		out = append(out, m)
	}
	if !found {
		return fmt.Errorf("model %q not found", id)
	}
	s.cfg.Models = out
	return s.save()
}

func (s *Store) UpdateModel(id string, displayName, modelID *string, contextWindow *int, caps *Capabilities) (Model, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, m := range s.cfg.Models {
		if m.ID != id {
			continue
		}
		if displayName != nil && strings.TrimSpace(*displayName) != "" {
			m.DisplayName = strings.TrimSpace(*displayName)
		}
		if modelID != nil && strings.TrimSpace(*modelID) != "" {
			m.ModelID = strings.TrimSpace(*modelID)
		}
		if contextWindow != nil && *contextWindow > 0 {
			m.ContextWindow = *contextWindow
		}
		if caps != nil {
			m.Capabilities = *caps
		}
		s.cfg.Models[i] = m
		if err := s.save(); err != nil {
			return Model{}, err
		}
		return m, nil
	}
	return Model{}, fmt.Errorf("model %q not found", id)
}

func (s *Store) SetActiveModel(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	found := false
	for _, m := range s.cfg.Models {
		if m.ID == id {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("model %q not found", id)
	}
	s.cfg.ActiveModelID = id
	return s.save()
}

func (s *Store) ActiveModelID() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.ActiveModelID
}

// SetImageGenModel sets the fallback image-generation model (by model UUID).
// Pass empty string to clear. The model should prefer Capabilities.ImageGeneration.
func (s *Store) SetImageGenModel(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	id = strings.TrimSpace(id)
	if id != "" {
		found := false
		for _, m := range s.cfg.Models {
			if m.ID == id {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("model %q not found", id)
		}
	}
	s.cfg.ImageGenModelID = id
	return s.save()
}

func (s *Store) ImageGenModelID() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.ImageGenModelID
}

// ResolveImageGen returns the model+provider to use for text-to-image.
// Preference: explicit ImageGenModelID → any model with ImageGeneration → error.
func (s *Store) ResolveImageGen() (Model, Provider, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	pick := func(id string) (Model, Provider, bool) {
		for _, m := range s.cfg.Models {
			if m.ID != id {
				continue
			}
			for _, p := range s.cfg.Providers {
				if p.ID == m.ProviderID {
					return m, p, true
				}
			}
		}
		return Model{}, Provider{}, false
	}
	if s.cfg.ImageGenModelID != "" {
		if m, p, ok := pick(s.cfg.ImageGenModelID); ok {
			return m, p, nil
		}
	}
	for _, m := range s.cfg.Models {
		if !m.Capabilities.ImageGeneration {
			continue
		}
		for _, p := range s.cfg.Providers {
			if p.ID == m.ProviderID {
				return m, p, nil
			}
		}
	}
	return Model{}, Provider{}, fmt.Errorf("no image-generation model configured — mark a model with Image Generation capability or set a fallback via Settings")
}

// ActivePair returns the active model and its provider.
func (s *Store) ActivePair() (Model, Provider, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg.ActiveModelID == "" {
		return Model{}, Provider{}, fmt.Errorf("no active model — use /providers to add one and /models to select")
	}
	var m Model
	found := false
	for _, x := range s.cfg.Models {
		if x.ID == s.cfg.ActiveModelID {
			m = x
			found = true
			break
		}
	}
	if !found {
		return Model{}, Provider{}, fmt.Errorf("active model %q missing", s.cfg.ActiveModelID)
	}
	for _, p := range s.cfg.Providers {
		if p.ID == m.ProviderID {
			return m, p, nil
		}
	}
	return Model{}, Provider{}, fmt.Errorf("provider %q for active model not found", m.ProviderID)
}

// ActivePairFor resolves the model for a specific account: the account's own
// selection when set (and still present), otherwise the global default.
// Used when multi-account mode passes a user context into agent runs.
func (s *Store) ActivePairFor(selectedModelID string) (Model, Provider, error) {
	if selectedModelID != "" {
		s.mu.RLock()
		var m Model
		found := false
		for _, x := range s.cfg.Models {
			if x.ID == selectedModelID {
				m = x
				found = true
				break
			}
		}
		if found {
			for _, p := range s.cfg.Providers {
				if p.ID == m.ProviderID {
					return m, p, nil
				}
			}
		}
		s.mu.RUnlock()
		// fall through to global default if the pick vanished
	} else {
		s.mu.RLock()
	}
	defer s.mu.RUnlock()
	if s.cfg.ActiveModelID == "" {
		return Model{}, Provider{}, fmt.Errorf("no active model — use /providers to add one and /models to select")
	}
	var m Model
	found := false
	for _, x := range s.cfg.Models {
		if x.ID == s.cfg.ActiveModelID {
			m = x
			found = true
			break
		}
	}
	if !found {
		return Model{}, Provider{}, fmt.Errorf("active model %q missing", s.cfg.ActiveModelID)
	}
	for _, p := range s.cfg.Providers {
		if p.ID == m.ProviderID {
			return m, p, nil
		}
	}
	return Model{}, Provider{}, fmt.Errorf("provider %q for active model not found", m.ProviderID)
}

// SetRateLimit stores a provider's request limit ("" or "off" clears it).
func (s *Store) SetRateLimit(id, spec string) error {
	if _, err := llm.ParseRates(spec); err != nil {
		return err
	}
	spec = strings.ToLower(strings.TrimSpace(spec))
	if spec == "off" {
		spec = ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.cfg.Providers {
		if s.cfg.Providers[i].ID == id {
			s.cfg.Providers[i].RateLimit = spec
			return s.save()
		}
	}
	return fmt.Errorf("provider not found")
}
