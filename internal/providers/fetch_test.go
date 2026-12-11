package providers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFetchModels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/g/models" && r.URL.Query().Get("pageToken") == "":
			w.Write([]byte(`{"models":[{"name":"models/b","inputTokenLimit":10}],"nextPageToken":"2"}`))
		case r.URL.Path == "/g/models":
			w.Write([]byte(`{"models":[{"name":"models/a"}]}`))
		case r.URL.Path == "/o/v1/models":
			w.Write([]byte(`{"data":[{"id":"x","context_length":5}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	g, err := FetchModels(context.Background(), Provider{BaseURL: srv.URL + "/g", Protocol: ProtocolGemini})
	if err != nil || len(g) != 2 || g[0].ID != "a" || g[1].Context != 10 {
		t.Fatalf("gemini: %v %v", g, err)
	}
	o, err := FetchModels(context.Background(), Provider{BaseURL: srv.URL + "/o", Protocol: ProtocolOpenAIChat})
	if err != nil || len(o) != 1 || o[0].Context != 5 {
		t.Fatalf("openai fallback: %v %v", o, err)
	}
}
