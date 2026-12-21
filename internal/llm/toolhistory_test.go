package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	types "github.com/gemechischala/awaki/internal/domain"
)

func call(id string) types.ContentBlock {
	return types.ToolUseBlock(id, "search", json.RawMessage(`{"q":"x"}`))
}

func assistant(b ...types.ContentBlock) Message {
	return Message{Role: types.RoleAssistant, Content: b}
}

// capture runs one request against a fake provider and returns the sent bodies.
func capture(t *testing.T, format string, msgs []Message, opts CallOptions) []string {
	t.Helper()
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		w.WriteHeader(http.StatusBadRequest) // only the request matters
	}))
	defer srv.Close()
	c := NewClient(Provider{Format: format, BaseURL: srv.URL, APIKey: "k", Model: "m"}, nil)
	_, _ = c.Call(context.Background(), msgs, opts)
	if len(bodies) == 0 {
		t.Fatal("no request sent")
	}
	return bodies
}

func TestEveryProtocolAnswersEveryCall(t *testing.T) {
	// Call "b" was interrupted and never got a result.
	history := []Message{
		types.NewUserMessage(types.TextBlock("go")),
		assistant(types.TextBlock("looking"), call("a"), call("b")),
		types.NewUserMessage(types.ToolResultBlockNamed("a", "search", "found", false)),
		types.NewUserMessage(types.TextBlock("continue")),
	}
	answer := map[string]string{
		"openai":           `"tool_call_id":"b"`,
		"openai_responses": `"call_id":"b","output":"Empty Tool Call Response"`,
		"anthropic":        `"tool_use_id":"b"`,
		"gemini":           `"result":"Empty Tool Call Response"`,
	}
	for format, want := range answer {
		t.Run(format, func(t *testing.T) {
			body := capture(t, format, history, CallOptions{Stateless: true})[0]
			for _, s := range []string{want, "Empty Tool Call Response", "found"} {
				if !strings.Contains(body, s) {
					t.Errorf("missing %s in %s", s, body)
				}
			}
			if strings.Index(body, "Empty Tool Call Response") > strings.Index(body, "continue") {
				t.Errorf("result must precede the next user text: %s", body)
			}
		})
	}
}

func TestContinuationSendsResultsUntouched(t *testing.T) {
	t.Setenv("AWAKI_CONTINUATION", "1")
	tail := []Message{types.NewUserMessage(types.ToolResultBlockNamed("a", "search", "", false))}
	for _, format := range []string{"openai_responses", "gemini"} {
		bodies := capture(t, format, tail, CallOptions{PreviousID: "prev"})
		// One request only: a partial history must not be resent without the ID.
		if len(bodies) != 1 {
			t.Errorf("%s: %d requests, want 1", format, len(bodies))
		}
		b := bodies[0]
		if !strings.Contains(b, "Empty Tool Call Response") || strings.Contains(b, "Hello") ||
			strings.Contains(b, "without a matching call") {
			t.Errorf("%s: %s", format, b)
		}
	}
}

func TestNormalizeToolHistory(t *testing.T) {
	// Reused IDs: the first call_0 is answered, the second is not.
	in := []Message{
		assistant(call("call_0")),
		types.NewUserMessage(types.ToolResultBlock("call_0", "one", false)),
		assistant(call("call_0")),
		types.NewUserMessage(types.ToolResultBlock("zzz", "stray", false)),
	}
	out := types.NormalizeToolHistory(in)
	if len(out) != 5 {
		t.Fatalf("got %d messages: %+v", len(out), out)
	}
	if got := out[3].Content[0].ToolOutput; got != types.EmptyToolResultPlaceholder {
		t.Errorf("second call answered with %q", got)
	}
	if got := out[4].Content[0]; got.Type != "text" || !strings.Contains(got.Text, "stray") {
		t.Errorf("orphan = %+v", got)
	}
	if in[3].Content[0].Type != "tool_result" {
		t.Error("input was modified")
	}
}
