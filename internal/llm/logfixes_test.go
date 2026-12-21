package llm

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	types "github.com/gemechischala/awaki/internal/domain"
)

func fakeProvider(t *testing.T, format, path string, reply func(body string) (int, string)) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		code, out := reply(string(b))
		if path != "" && r.URL.Path != path {
			t.Errorf("path = %s, want %s", r.URL.Path, path)
		}
		w.WriteHeader(code)
		_, _ = io.WriteString(w, out)
	}))
	t.Cleanup(srv.Close)
	base := srv.URL
	if format == "gemini" {
		base += "/v1beta"
	}
	return NewClient(Provider{Format: format, BaseURL: base, APIKey: "k", Model: "m"}, nil)
}

func TestBadRequestIsNotRetriedAsText(t *testing.T) {
	c := fakeProvider(t, "openai", "", func(body string) (int, string) {
		if strings.Contains(body, "[tool_call ") {
			t.Error("tool history was flattened into text")
		}
		return 400, "bad"
	})
	_, err := c.Call(context.Background(), []Message{
		types.NewUserMessage(types.TextBlock("go")), assistant(call("a")),
	}, CallOptions{})
	if err == nil {
		t.Fatal("want the 400 returned")
	}
}

func TestTooLargeTrimsAndRetries(t *testing.T) {
	big := strings.Repeat("x", 300<<10)
	var sizes []int
	c := fakeProvider(t, "openai", "", func(body string) (int, string) {
		sizes = append(sizes, len(body))
		if len(body) > 250<<10 {
			return 413, `{"code":"request_too_large"}`
		}
		return 200, `{"choices":[{"finish_reason":"stop","message":{"content":"ok"}}]}`
	})
	msgs := []Message{types.NewUserMessage(types.TextBlock(big)), assistant(types.TextBlock("a")),
		types.NewUserMessage(types.TextBlock("latest"))}
	if _, err := c.Call(context.Background(), msgs, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(sizes) != 2 {
		t.Errorf("requests = %v, want one 413 and one trimmed", sizes)
	}
	if msgs[0].Content[0].Text != big {
		t.Error("history was modified")
	}
}

func TestGeminiInteractions(t *testing.T) {
	t.Setenv("AWAKI_CONTINUATION", "1")
	c := fakeProvider(t, "gemini", "/v1beta/interactions", func(body string) (int, string) {
		if !strings.Contains(body, `"type":"function_result"`) || !strings.Contains(body, `"call_id":"a"`) {
			t.Errorf("body = %s", body)
		}
		return 200, `{"id":"i2","steps":[{"type":"user_input","content":[{"type":"text","text":"old"}]},
			{"type":"function_result"},{"type":"thought"},
			{"type":"function_call","id":"fc1","name":"search","arguments":{"q":"y"}}]}`
	})
	r, err := c.Call(context.Background(), []Message{
		types.NewUserMessage(types.ToolResultBlockNamed("a", "search", "done", false)),
	}, CallOptions{PreviousID: "i1"})
	if err != nil {
		t.Fatal(err)
	}
	if r.StopReason != "tool_use" || len(r.Content) != 1 || r.Content[0].ToolUseID != "fc1" || r.ContinuationID != "i2" {
		t.Errorf("response = %+v", r)
	}
}
