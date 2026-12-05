package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	types "github.com/gemechischala/awaki/internal/domain"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

type Adapter struct {
	client     *anthropic.Client
	httpClient *http.Client
	apiKey     string
	baseURL    string
}

func NewAdapter(apiKey, baseURL string) *Adapter {
	httpClient := &http.Client{Timeout: 5 * time.Minute}
	opts := []option.RequestOption{
		option.WithHTTPClient(httpClient),
	}
	if apiKey != "" {
		opts = append(opts, option.WithAPIKey(apiKey))
	}
	base := normalizeAnthropicBaseURL(baseURL)
	if base != "" && base != "https://api.anthropic.com" {
		opts = append(opts, option.WithBaseURL(base))
	}
	api := anthropic.NewClient(opts...)
	return &Adapter{
		client:     &api,
		httpClient: httpClient,
		apiKey:     apiKey,
		baseURL:    base,
	}
}

func normalizeAnthropicBaseURL(baseURL string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return "https://api.anthropic.com"
	}
	for _, suffix := range []string{"/v1/messages", "/messages", "/v1"} {
		if strings.HasSuffix(base, suffix) {
			base = strings.TrimSuffix(base, suffix)
			base = strings.TrimRight(base, "/")
			break
		}
	}
	return base
}

func (a *Adapter) preferRawHTTP() bool {
	u := strings.ToLower(a.baseURL)
	return !strings.Contains(u, "api.anthropic.com")
}

func (a *Adapter) Call(
	ctx context.Context,
	model string,
	systemPrompt string,
	messages []types.Message,
	tools []types.ToolDef,
	maxTokens int,
) (*types.Response, error) {
	start := time.Now()

	// Custom / proxy endpoints: raw JSON first.
	if a.preferRawHTTP() {
		rawResp, rawErr := a.callRawMessages(ctx, model, systemPrompt, messages, tools, maxTokens)
		if rawErr == nil {
			return rawResp, nil
		}
		if isBadRequestError(rawErr) {
			return nil, fmt.Errorf("anthropic call (%s, elapsed %s): %w", model, time.Since(start), rawErr)
		}
		// Last resort: SDK
		sdkResp, sdkErr := a.callSDK(ctx, model, systemPrompt, messages, tools, maxTokens)
		if sdkErr == nil {
			return sdkResp, nil
		}
		return nil, fmt.Errorf("anthropic call (%s, elapsed %s): raw: %v; sdk: %w", model, time.Since(start), rawErr, sdkErr)
	}

	sdkResp, err := a.callSDK(ctx, model, systemPrompt, messages, tools, maxTokens)
	if err == nil {
		return sdkResp, nil
	}
	if isBadRequestError(err) {
		rawResp, rawErr := a.callRawMessages(ctx, model, systemPrompt, messages, tools, maxTokens)
		if rawErr == nil {
			return rawResp, nil
		}
		return nil, fmt.Errorf("anthropic call (%s, elapsed %s): sdk: %w; raw fallback: %v", model, time.Since(start), err, rawErr)
	}
	return nil, fmt.Errorf("anthropic call (%s, elapsed %s): %w", model, time.Since(start), err)
}

func (a *Adapter) callSDK(
	ctx context.Context,
	model, systemPrompt string,
	messages []types.Message,
	tools []types.ToolDef,
	maxTokens int,
) (*types.Response, error) {
	anthMsgs := messagesToAnthropic(messages)
	anthTools := toolDefsToAnthropic(tools)

	params := anthropic.MessageNewParams{
		Model:     anthropic.Model(model),
		MaxTokens: int64(maxTokens),
		Messages:  anthMsgs,
	}
	if systemPrompt != "" {
		params.System = []anthropic.TextBlockParam{{Text: systemPrompt}}
	}
	if len(anthTools) > 0 {
		params.Tools = anthTools
	}
	if len(params.Messages) == 0 {
		return nil, fmt.Errorf("anthropic sdk (%s): no messages to send after filtering empty content", model)
	}

	msg, err := a.client.Messages.New(ctx, params)
	if err != nil {
		return nil, err
	}
	return anthropicToResponse(msg), nil
}

func isBadRequestError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "400") ||
		strings.Contains(s, "bad request") ||
		strings.Contains(s, "invalid_request") ||
		strings.Contains(s, "messages") && (strings.Contains(s, "required") || strings.Contains(s, "empty") || strings.Contains(s, "content"))
}

// callRawMessages posts a classic Anthropic Messages API JSON body.
// Always sends "messages" as a non-null array with at least one user turn.
func (a *Adapter) callRawMessages(
	ctx context.Context,
	model, systemPrompt string,
	messages []types.Message,
	tools []types.ToolDef,
	maxTokens int,
) (*types.Response, error) {
	msgs := messagesToRawMaps(messages)
	// Anthropic requires non-empty messages and prefers a user turn first.
	if len(msgs) == 0 {
		msgs = []map[string]any{
			{"role": "user", "content": []map[string]any{{"type": "text", "text": "Hello"}}},
		}
	}

	if maxTokens <= 0 {
		maxTokens = 8192
	}
	body := map[string]any{
		"model":      model,
		"max_tokens": maxTokens,
		"messages":   msgs,
	}
	if systemPrompt != "" {
		body["system"] = systemPrompt
	}
	if len(tools) > 0 {
		var rawTools []map[string]any
		for _, d := range tools {
			props := map[string]any{}
			if p, ok := d.Parameters["properties"].(map[string]any); ok {
				props = sanitizeAnthropicProps(p)
			} else if d.Parameters != nil {
				if _, hasType := d.Parameters["type"]; !hasType {
					props = sanitizeAnthropicProps(d.Parameters)
				}
			}
			schema := map[string]any{
				"type":       "object",
				"properties": props,
			}
			if req := collectRequired(d); len(req) > 0 {
				schema["required"] = req
			}
			rawTools = append(rawTools, map[string]any{
				"name":         sanitizeAnthropicToolName(d.Name),
				"description":  d.Description,
				"input_schema": schema,
			})
		}
		body["tools"] = rawTools
	}

	raw, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("marshal anthropic body: %w", err)
	}
	if !bytes.Contains(raw, []byte(`"messages":[`)) && !bytes.Contains(raw, []byte(`"messages": [`)) {
		return nil, fmt.Errorf("anthropic raw: internal error: messages not a list; body=%s", truncateStr(string(raw), 300))
	}

	url := a.baseURL + "/v1/messages"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if a.apiKey != "" {
		req.Header.Set("x-api-key", a.apiKey)
		// Some OpenAI-compatible Anthropic proxies also accept Bearer.
		req.Header.Set("Authorization", "Bearer "+a.apiKey)
	}
	req.Header.Set("anthropic-version", "2023-06-01")

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("anthropic raw POST %s: %w", url, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("anthropic raw POST %s: status %d: %s; sent_body=%s",
			url, resp.StatusCode, truncateStr(string(data), 400), truncateStr(string(raw), 400))
	}
	return parseAnthropicJSON(data)
}

func messagesToRawMaps(msgs []types.Message) []map[string]any {
	out := make([]map[string]any, 0, len(msgs))
	hasUser := false
	for _, m := range msgs {
		var blocks []map[string]any
		for _, b := range m.Content {
			typ := b.Type
			if typ == "" {
				typ = "text"
			}
			switch typ {
			case "text":
				if b.Text == "" {
					continue
				}
				blocks = append(blocks, map[string]any{
					"type": "text",
					"text": b.Text,
				})
			case "image":
				if b.ImageData == "" {
					continue
				}
				blocks = append(blocks, map[string]any{
					"type": "image",
					"source": map[string]any{
						"type":       "base64",
						"media_type": b.MimeType,
						"data":       b.ImageData,
					},
				})
			case "tool_use":
				if b.ToolName == "" && b.ToolUseID == "" {
					continue
				}
				var input any = map[string]any{}
				if len(b.ToolInput) > 0 {
					var obj any
					if json.Unmarshal(b.ToolInput, &obj) == nil {
						input = obj
					} else {
						input = string(b.ToolInput)
					}
				}
				blocks = append(blocks, map[string]any{
					"type":  "tool_use",
					"id":    b.ToolUseID,
					"name":  b.ToolName,
					"input": input,
				})
			case "tool_result":
				if b.ToolUseID == "" {
					continue
				}
				outText := b.ToolOutput
				if outText == "" {
					if b.ToolIsErr {
						outText = "(tool error with empty output)"
					} else {
						outText = "(empty tool result)"
					}
				}
				blocks = append(blocks, map[string]any{
					"type":        "tool_result",
					"tool_use_id": b.ToolUseID,
					"is_error":    b.ToolIsErr,
					"content":     outText,
				})
			}
		}
		if len(blocks) == 0 {
			continue
		}
		role := "user"
		if strings.ToLower(string(m.Role)) == "assistant" {
			role = "assistant"
		} else {
			hasUser = true
		}
		// Merge consecutive same-role messages (Anthropic requires alternation).
		if len(out) > 0 {
			prev := out[len(out)-1]
			if prevRole, _ := prev["role"].(string); prevRole == role {
				if prevContent, ok := prev["content"].([]map[string]any); ok {
					prev["content"] = append(prevContent, blocks...)
					out[len(out)-1] = prev
					continue
				}
			}
		}
		out = append(out, map[string]any{
			"role":    role,
			"content": blocks,
		})
	}
	if !hasUser {
		out = append(out, map[string]any{
			"role":    "user",
			"content": []map[string]any{{"type": "text", "text": "Hello"}},
		})
	}
	return out
}

func parseAnthropicJSON(body []byte) (*types.Response, error) {
	var raw struct {
		ID         string `json:"id"`
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type  string          `json:"type"`
			Text  string          `json:"text,omitempty"`
			ID    string          `json:"id,omitempty"`
			Name  string          `json:"name,omitempty"`
			Input json.RawMessage `json:"input,omitempty"`
		} `json:"content"`
		Usage struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("parse anthropic: %w", err)
	}
	resp := &types.Response{
		ID:           raw.ID,
		StopReason:   raw.StopReason,
		InputTokens:  raw.Usage.InputTokens,
		OutputTokens: raw.Usage.OutputTokens,
	}
	// Normalize stop reasons to domain values used elsewhere.
	switch raw.StopReason {
	case "end_turn", "stop_sequence":
		resp.StopReason = "end_turn"
	case "tool_use":
		resp.StopReason = "tool_use"
	case "max_tokens":
		resp.StopReason = "max_tokens"
	default:
		if resp.StopReason == "" {
			resp.StopReason = "end_turn"
		}
	}
	for _, block := range raw.Content {
		switch block.Type {
		case "text":
			if block.Text != "" {
				resp.Content = append(resp.Content, types.TextBlock(block.Text))
			}
		case "tool_use":
			input := block.Input
			if len(input) == 0 {
				input = json.RawMessage(`{}`)
			}
			resp.Content = append(resp.Content, types.ToolUseBlock(block.ID, block.Name, input))
		}
	}
	return resp, nil
}

func truncateStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func messagesToAnthropic(msgs []types.Message) []anthropic.MessageParam {
	out := make([]anthropic.MessageParam, 0, len(msgs))
	for _, m := range msgs {
		var blocks []anthropic.ContentBlockParamUnion
		for _, b := range m.Content {
			switch b.Type {
			case "text":
				// Skip empty text blocks — Anthropic rejects empty content.
				if b.Text == "" {
					continue
				}
				blocks = append(blocks, anthropic.NewTextBlock(b.Text))
			case "image":
				if b.ImageData == "" {
					continue
				}
				blocks = append(blocks, anthropic.NewImageBlockBase64(b.MimeType, b.ImageData))
			case "tool_use":
				if b.ToolName == "" && b.ToolUseID == "" {
					continue
				}
				// Prefer a decoded object so the API sees a JSON object, not a string.
				var input any = map[string]any{}
				if len(b.ToolInput) > 0 {
					var obj any
					if json.Unmarshal(b.ToolInput, &obj) == nil {
						input = obj
					} else {
						input = b.ToolInput
					}
				}
				blocks = append(blocks, anthropic.NewToolUseBlock(b.ToolUseID, input, b.ToolName))
			case "tool_result":
				// Anthropic requires non-empty tool_result content.
				outText := b.ToolOutput
				if outText == "" {
					if b.ToolIsErr {
						outText = "(tool error with empty output)"
					} else {
						outText = "(empty tool result)"
					}
				}
				blocks = append(blocks, anthropic.ContentBlockParamUnion{
					OfToolResult: &anthropic.ToolResultBlockParam{
						ToolUseID: b.ToolUseID,
						IsError:   anthropic.Bool(b.ToolIsErr),
						Content: []anthropic.ToolResultBlockParamContentUnion{
							{OfText: &anthropic.TextBlockParam{Text: outText}},
						},
					},
				})
			}
		}

		// Anthropic requires every message to have non-empty content.
		// Drop empty turns instead of sending invalid payloads (400:
		// body.messages.N.content: Field required).
		if len(blocks) == 0 {
			continue
		}

		role := anthropic.MessageParamRoleUser
		if m.Role == types.RoleAssistant {
			role = anthropic.MessageParamRoleAssistant
		}

		// Merge consecutive same-role messages (Anthropic requires strict
		// user/assistant alternation). Prefer appending content blocks.
		if len(out) > 0 && out[len(out)-1].Role == role {
			prev := out[len(out)-1]
			prev.Content = append(prev.Content, blocks...)
			out[len(out)-1] = prev
			continue
		}

		out = append(out, anthropic.MessageParam{Role: role, Content: blocks})
	}
	return out
}

func toolDefsToAnthropic(defs []types.ToolDef) []anthropic.ToolUnionParam {
	out := make([]anthropic.ToolUnionParam, 0, len(defs))
	for _, d := range defs {
		// Official shape (https://platform.claude.com/docs/en/agents-and-tools/tool-use/define-tools):
		//
		//	input_schema: {
		//	  "type": "object",          // required; SDK defaults Type → "object"
		//	  "properties": { ... },
		//	  "required": [ ... ]
		//	}
		//
		// Do NOT pass the whole Parameters map as Properties — that was the
		// original 400-causing nesting bug. Anthropic accepts a broad JSON
		// Schema subset for non-strict tools; we still drop $schema and
		// normalize required from either the schema or ToolDef.Required.
		props := map[string]any{}
		if p, ok := d.Parameters["properties"].(map[string]any); ok {
			props = sanitizeAnthropicProps(p)
		}

		schema := anthropic.ToolInputSchemaParam{
			Properties: props,
		}
		schema.Required = collectRequired(d)

		name := sanitizeAnthropicToolName(d.Name)
		out = append(out, anthropic.ToolUnionParam{
			OfTool: &anthropic.ToolParam{
				Name:        name,
				Description: anthropic.String(d.Description),
				InputSchema: schema,
			},
		})
	}
	return out
}

// collectRequired prefers Parameters["required"], then ToolDef.Required.
func collectRequired(d types.ToolDef) []string {
	if req, ok := d.Parameters["required"].([]any); ok {
		out := make([]string, 0, len(req))
		for _, r := range req {
			if s, ok := r.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	if req, ok := d.Parameters["required"].([]string); ok && len(req) > 0 {
		return append([]string(nil), req...)
	}
	if len(d.Required) > 0 {
		return append([]string(nil), d.Required...)
	}
	return nil
}

// sanitizeAnthropicProps shallow-copies property defs and strips $schema keys
// that some MCP/tool authors embed. Anthropic is more permissive than Gemini
// but $schema at any level is noise and occasionally confuses validators.
func sanitizeAnthropicProps(props map[string]any) map[string]any {
	out := make(map[string]any, len(props))
	for k, v := range props {
		if m, ok := v.(map[string]any); ok {
			cp := make(map[string]any, len(m))
			for pk, pv := range m {
				if pk == "$schema" {
					continue
				}
				if nested, ok := pv.(map[string]any); ok {
					cp[pk] = stripSchemaKey(nested)
				} else {
					cp[pk] = pv
				}
			}
			out[k] = cp
		} else {
			out[k] = v
		}
	}
	return out
}

func stripSchemaKey(m map[string]any) map[string]any {
	cp := make(map[string]any, len(m))
	for k, v := range m {
		if k == "$schema" {
			continue
		}
		if nested, ok := v.(map[string]any); ok {
			cp[k] = stripSchemaKey(nested)
		} else if arr, ok := v.([]any); ok {
			cp[k] = stripSchemaKeyInArray(arr)
		} else {
			cp[k] = v
		}
	}
	return cp
}

func stripSchemaKeyInArray(arr []any) []any {
	out := make([]any, 0, len(arr))
	for _, v := range arr {
		if m, ok := v.(map[string]any); ok {
			out = append(out, stripSchemaKey(m))
		} else {
			out = append(out, v)
		}
	}
	return out
}

// sanitizeAnthropicToolName enforces ^[a-zA-Z0-9_-]{1,64}$ from the official docs.
func sanitizeAnthropicToolName(name string) string {
	if name == "" {
		return "tool"
	}
	b := make([]byte, 0, len(name))
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-':
			b = append(b, c)
		default:
			b = append(b, '_')
		}
	}
	if len(b) == 0 {
		return "tool"
	}
	if len(b) > 64 {
		b = b[:64]
	}
	return string(b)
}

func anthropicToResponse(msg *anthropic.Message) *types.Response {
	resp := &types.Response{
		ID:           msg.ID,
		StopReason:   string(msg.StopReason),
		InputTokens:  int(msg.Usage.InputTokens),
		OutputTokens: int(msg.Usage.OutputTokens),
	}
	for _, block := range msg.Content {
		switch block.Type {
		case "text":
			resp.Content = append(resp.Content, types.TextBlock(block.AsText().Text))
		case "tool_use":
			tu := block.AsToolUse()
			raw, _ := json.Marshal(tu.Input)
			resp.Content = append(resp.Content, types.ToolUseBlock(tu.ID, tu.Name, raw))
		}
	}
	return resp
}
