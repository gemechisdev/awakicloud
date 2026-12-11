package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

// RemoteModel is one entry of a provider's upstream model list.
type RemoteModel struct {
	ID, Name        string
	Context, MaxOut int
}

// remoteEntry covers the OpenAI, Anthropic, Gemini and Cloudflare item shapes.
type remoteEntry struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	DisplayName   string `json:"display_name"`
	GeminiName    string `json:"displayName"`
	ContextLength int    `json:"context_length"`
	ContextWindow int    `json:"context_window"`
	InputLimit    int    `json:"inputTokenLimit"`
	MaxOutput     int    `json:"max_output_tokens"`
	OutputLimit   int    `json:"outputTokenLimit"`
}

type remotePage struct {
	Data          []remoteEntry `json:"data"`
	Models        []remoteEntry `json:"models"`
	Result        []remoteEntry `json:"result"`
	NextPageToken string        `json:"nextPageToken"`
	HasMore       bool          `json:"has_more"`
	LastID        string        `json:"last_id"`
	ResultInfo    struct {
		TotalCount int `json:"total_count"`
		PerPage    int `json:"per_page"`
	} `json:"result_info"`
}

const maxRemotePages = 20

// Redirects to another host are refused so API-key headers never leak.
var fetchClient = &http.Client{
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 5 || req.URL.Host != via[0].URL.Host {
			return fmt.Errorf("refusing redirect")
		}
		return nil
	},
}

// FetchModels lists the models a provider exposes, following upstream pagination.
func FetchModels(ctx context.Context, p Provider) ([]RemoteModel, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	base := strings.TrimRight(strings.TrimSpace(p.BaseURL), "/")
	for _, s := range []string{"/chat/completions", "/completions", "/responses", "/messages"} {
		base = strings.TrimSuffix(base, s)
	}
	if base == "" {
		return nil, fmt.Errorf("provider has an empty base URL")
	}

	var urls []string
	cloudflare := strings.Contains(base, "api.cloudflare.com/") && strings.Contains(base, "/ai")
	switch {
	case cloudflare:
		urls = []string{strings.TrimSuffix(base, "/v1") + "/models/search?per_page=100"}
	case p.Protocol == ProtocolGemini:
		urls = []string{base + "/models?pageSize=1000"}
	case p.Protocol == ProtocolAnthropic:
		root := strings.TrimSuffix(base, "/v1")
		urls = []string{root + "/v1/models?limit=1000", root + "/models"}
	default:
		urls = []string{base + "/models"}
		if !strings.HasSuffix(base, "/v1") {
			urls = append(urls, base+"/v1/models")
		}
	}

	var firstErr error
	for _, u := range urls {
		list, err := fetchAll(ctx, p, u, cloudflare)
		if err == nil && len(list) > 0 {
			return list, nil
		}
		if err == nil {
			err = fmt.Errorf("the endpoint returned no models")
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	return nil, firstErr
}

func fetchAll(ctx context.Context, p Provider, first string, cloudflare bool) ([]RemoteModel, error) {
	var out []RemoteModel
	seen := map[string]bool{}
	next := first
	for n := 1; next != "" && n <= maxRemotePages; n++ {
		page, err := fetchPage(ctx, p, next)
		if err != nil {
			return nil, err
		}
		items := append(append(page.Data, page.Models...), page.Result...)
		for _, e := range items {
			id := e.ID
			if cloudflare || id == "" { // Cloudflare's "id" is a UUID; "name" is the wire id
				id = e.Name
			}
			if p.Protocol == ProtocolGemini {
				id = strings.TrimPrefix(id, "models/")
			}
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, RemoteModel{
				ID:      id,
				Name:    firstNonEmpty(e.DisplayName, e.GeminiName, id),
				Context: firstPositive(e.ContextLength, e.ContextWindow, e.InputLimit),
				MaxOut:  firstPositive(e.MaxOutput, e.OutputLimit),
			})
		}
		next = ""
		switch {
		case page.NextPageToken != "":
			next = withQuery(first, "pageToken", page.NextPageToken)
		case page.HasMore && page.LastID != "":
			next = withQuery(first, "after_id", page.LastID)
		case cloudflare && len(items) > 0 && n*page.ResultInfo.PerPage < page.ResultInfo.TotalCount:
			next = withQuery(first, "page", fmt.Sprint(n+1))
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].ID) < strings.ToLower(out[j].ID) })
	return out, nil
}

func fetchPage(ctx context.Context, p Provider, u string) (remotePage, error) {
	var page remotePage
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return page, fmt.Errorf("invalid base URL")
	}
	req.Header.Set("Accept", "application/json")
	if key := strings.TrimSpace(p.APIKey); key != "" {
		switch {
		case p.Protocol == ProtocolGemini: // header, so the key never appears in URLs or errors
			req.Header.Set("x-goog-api-key", key)
		case p.Protocol == ProtocolAnthropic:
			req.Header.Set("x-api-key", key)
			req.Header.Set("anthropic-version", "2023-06-01")
			if req.URL.Hostname() != "api.anthropic.com" {
				req.Header.Set("Authorization", "Bearer "+key)
			}
		default:
			req.Header.Set("Authorization", "Bearer "+key)
		}
	}
	res, err := fetchClient.Do(req)
	if err != nil {
		return page, fmt.Errorf("request failed: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return page, fmt.Errorf("HTTP %d from %s", res.StatusCode, req.URL.Path)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&page); err != nil {
		return page, fmt.Errorf("unexpected response from %s", req.URL.Path)
	}
	return page, nil
}

func withQuery(raw, key, val string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	q := u.Query()
	q.Set(key, val)
	u.RawQuery = q.Encode()
	return u.String()
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func firstPositive(v ...int) int {
	for _, n := range v {
		if n > 0 {
			return n
		}
	}
	return 0
}

// SyncModels adds and removes a provider's models (by wire id) in a single save.
func (s *Store) SyncModels(providerID string, add []RemoteModel, remove map[string]bool) (added, removed int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	found := false
	for _, p := range s.cfg.Providers {
		found = found || p.ID == providerID
	}
	if !found {
		return 0, 0, fmt.Errorf("provider not found")
	}
	have := map[string]bool{}
	var out []Model
	for _, m := range s.cfg.Models {
		if m.ProviderID == providerID {
			if remove[m.ModelID] {
				removed++
				if s.cfg.ActiveModelID == m.ID {
					s.cfg.ActiveModelID = ""
				}
				if s.cfg.ImageGenModelID == m.ID {
					s.cfg.ImageGenModelID = ""
				}
				continue
			}
			have[m.ModelID] = true
		}
		out = append(out, m)
	}
	for _, r := range add {
		if have[r.ID] {
			continue
		}
		have[r.ID] = true
		m := Model{
			ID: uuid.NewString(), ProviderID: providerID, ModelID: r.ID,
			DisplayName: firstNonEmpty(r.Name, r.ID), ContextWindow: r.Context, MaxOutputTokens: r.MaxOut,
			Capabilities: Capabilities{Tools: true, Images: true, Streaming: true, MaxTokensParameter: true},
		}
		out = append(out, m)
		added++
		if s.cfg.ActiveModelID == "" {
			s.cfg.ActiveModelID = m.ID
		}
	}
	s.cfg.Models = out
	return added, removed, s.save()
}
