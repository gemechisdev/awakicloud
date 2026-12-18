package core

import (
	"sync"

	"github.com/gemechischala/awaki/internal/channel"
)

// uiWizard tracks multi-step Telegram input for provider/model forms and data export/import.
type uiWizard struct {
	Kind       string // add_provider | edit_provider | add_model | edit_model_field | export | import
	Step       string // name | base_url | protocol | api_key | model_id | display_name | context_window | field | cats | items | confirm
	ProviderID string
	ModelID    string
	Field      string // when editing a single field
	Draft      map[string]string
	Page       int
	// Selection state for export/import (category keys and optional item names).
	SelectedCats  map[string]bool
	SelectedItems map[string]map[string]bool // cat → name → selected
	Overwrite     bool
	PendingData   []byte // import archive held until confirm
	Fetch         *fetchSession
}

// uiState keeps one wizard per person (keyed by Telegram user id; see
// wizKey), so a setup flow started by one account can never be fed, answered
// or cancelled by another account's messages.
type uiState struct {
	mu      sync.Mutex
	wizards map[int64]*uiWizard
}

// wizKey identifies whose wizard a message belongs to. Messages without a
// sender (internal/synthetic) share key 0.
func wizKey(msg channel.Message) int64 {
	if msg.From != nil {
		return msg.From.ID
	}
	return 0
}

func (s *uiState) clear(k int64) {
	s.mu.Lock()
	delete(s.wizards, k)
	s.mu.Unlock()
}

func (s *uiState) get(k int64) *uiWizard {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.wizards[k]
	if w == nil {
		return nil
	}
	// return a copy so callers can mutate without racing the live wizard
	cp := *w
	if w.Draft != nil {
		cp.Draft = map[string]string{}
		for kk, v := range w.Draft {
			cp.Draft[kk] = v
		}
	}
	if w.SelectedCats != nil {
		cp.SelectedCats = map[string]bool{}
		for kk, v := range w.SelectedCats {
			cp.SelectedCats[kk] = v
		}
	}
	if w.SelectedItems != nil {
		cp.SelectedItems = map[string]map[string]bool{}
		for cat, m := range w.SelectedItems {
			cp.SelectedItems[cat] = map[string]bool{}
			for kk, v := range m {
				cp.SelectedItems[cat][kk] = v
			}
		}
	}
	if w.PendingData != nil {
		cp.PendingData = append([]byte(nil), w.PendingData...)
	}
	if w.Fetch != nil {
		cp.Fetch = w.Fetch.clone()
	}
	return &cp
}

func (s *uiState) set(k int64, w *uiWizard) {
	s.mu.Lock()
	if w == nil {
		delete(s.wizards, k)
	} else {
		if s.wizards == nil {
			s.wizards = map[int64]*uiWizard{}
		}
		s.wizards[k] = w
	}
	s.mu.Unlock()
}

func (s *uiState) setDraft(k int64, key, val string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.wizards[k]
	if w == nil {
		return
	}
	if w.Draft == nil {
		w.Draft = map[string]string{}
	}
	w.Draft[key] = val
}

func (s *uiState) setStep(k int64, step string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w := s.wizards[k]; w != nil {
		w.Step = step
	}
}

const (
	pageSizeProviders = 5
	pageSizeModels    = 6
	pageSizeSkills    = 6
)
