package gemini

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	types "github.com/gemechischala/awaki/internal/domain"
)

// SupportsContinuation uses Gemini Interactions API (previous_interaction_id).
func (a *Adapter) SupportsContinuation() bool { return true }

// interactionsURL adds the API version only if the base URL lacks one (the
// default base already ends in /v1beta).
func interactionsURL(base string) string {
	base = strings.TrimRight(base, "/")
	if strings.HasSuffix(base, "/v1beta") || strings.HasSuffix(base, "/v1") {
		return base + "/interactions"
	}
	return base + "/v1beta/interactions"
}

// CallContinue creates an Interaction, optionally chained from previousID.
// When previousID is set, only newMessages are sent as input (not full history).
func (a *Adapter) CallContinue(
	ctx context.Context,
	model, systemPrompt, previousID string,
	newMessages []types.Message,
	tools []types.ToolDef,
	maxTokens int,
) (*types.Response, error) {
	url := interactionsURL(a.baseURL)
	if previousID == "" {
		newMessages = types.NormalizeToolHistory(newMessages)
	}
	input := interactionSteps(newMessages)
	if len(input) == 0 {
		input = []map[string]any{{"type": "user_input", "content": []map[string]any{textContent("Hello")}}}
	}
	body := map[string]any{
		"model": strings.TrimPrefix(model, "models/"),
		"input": input,
		"store": true,
	}
	if previousID != "" {
		body["previous_interaction_id"] = previousID
	}
	if systemPrompt != "" {
		body["system_instruction"] = systemPrompt
	}
	if maxTokens > 0 {
		body["generation_config"] = map[string]any{"max_output_tokens": maxTokens}
	}
	if len(tools) > 0 {
		decls := make([]map[string]any, 0, len(tools))
		for _, t := range tools {
			d := map[string]any{"type": "function", "name": t.Name, "description": t.Description}
			if params := cleanGeminiSchema(t.Parameters); params != nil {
				d["parameters"] = params
			}
			decls = append(decls, d)
		}
		body["tools"] = decls
	}

	raw, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("gemini interactions: marshal: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("x-goog-api-key", a.apiKey) // keeps the key out of URLs in errors
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("gemini interactions POST %s: http: %w", url, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("gemini interactions POST %s: status %d: %s; sent_body=%s",
			url, resp.StatusCode, truncate(string(data), 400), truncate(string(raw), 400))
	}
	return parseInteractionResponse(data)
}

func textContent(s string) map[string]any { return map[string]any{"type": "text", "text": s} }

// interactionSteps converts the transcript to Interactions "steps".
func interactionSteps(msgs []types.Message) []map[string]any {
	var steps []map[string]any
	for _, msg := range msgs {
		kind := "user_input"
		if msg.Role == types.RoleAssistant {
			kind = "model_output"
		}
		var content []map[string]any
		flush := func() {
			if len(content) > 0 {
				steps = append(steps, map[string]any{"type": kind, "content": content})
				content = nil
			}
		}
		for _, b := range msg.Content {
			switch b.Type {
			case "text", "":
				if b.Text != "" {
					content = append(content, textContent(b.Text))
				}
			case "image":
				if b.ImageData != "" {
					content = append(content, map[string]any{"type": "image", "mime_type": b.MimeType, "data": b.ImageData})
				}
			case "tool_use":
				flush()
				steps = append(steps, map[string]any{
					"type": "function_call", "id": b.ToolUseID, "name": b.ToolName,
					"arguments": json.RawMessage(types.SanitizeToolArguments(b.ToolInput)),
				})
			case "tool_result":
				flush()
				steps = append(steps, map[string]any{
					"type": "function_result", "call_id": b.ToolUseID, "name": b.ToolName,
					"result": []map[string]any{textContent(types.EnsureNonEmptyToolOutput(b.ToolOutput))},
				})
			}
		}
		flush()
	}
	return steps
}

type interactionResponse struct {
	ID    string `json:"id"`
	Steps []struct {
		Type    string `json:"type"`
		ID      string `json:"id"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"steps"`
	Usage struct {
		InputTokens  int `json:"total_input_tokens"`
		OutputTokens int `json:"total_output_tokens"`
	} `json:"usage"`
}

func parseInteractionResponse(body []byte) (*types.Response, error) {
	var ir interactionResponse
	if err := json.Unmarshal(body, &ir); err != nil {
		return nil, fmt.Errorf("gemini interactions unmarshal: %w", err)
	}
	out := &types.Response{
		ID:             ir.ID,
		ContinuationID: ir.ID,
		InputTokens:    ir.Usage.InputTokens,
		OutputTokens:   ir.Usage.OutputTokens,
		StopReason:     "end_turn",
	}
	// The timeline may echo earlier turns: only read what follows the last input.
	start := 0
	for i, s := range ir.Steps {
		if s.Type == "user_input" || s.Type == "function_result" {
			start = i + 1
		}
	}
	for i, s := range ir.Steps[start:] {
		switch s.Type {
		case "model_output":
			for _, c := range s.Content {
				if c.Text != "" {
					out.Content = append(out.Content, types.TextBlock(c.Text))
				}
			}
		case "function_call":
			id := s.ID
			if id == "" {
				id = fmt.Sprintf("call_%s_%d", ir.ID, i)
			}
			out.Content = append(out.Content, types.ToolUseBlock(id, s.Name,
				json.RawMessage(types.SanitizeToolArguments(s.Arguments))))
			out.StopReason = "tool_use"
		}
	}
	if len(out.Content) == 0 {
		// Treat as a failure so the caller falls back instead of ending silently.
		return nil, fmt.Errorf("gemini interactions: response has no output steps")
	}
	return out, nil
}
