package openai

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

	"github.com/openai/openai-go"
	oaioption "github.com/openai/openai-go/option"
	"github.com/openai/openai-go/shared"
)

type Adapter struct {
	client         *openai.Client
	httpClient     *http.Client
	baseURL        string
	apiKey         string
	supportsVision bool
}

func NewAdapter(baseURL, apiKey string, supportsVision bool) *Adapter {
	httpClient := &http.Client{Timeout: 5 * time.Minute}
	base := strings.TrimRight(baseURL, "/")
	if base == "" {
		base = "https://api.openai.com/v1"
	}
	c := openai.NewClient(
		oaioption.WithBaseURL(base),
		oaioption.WithAPIKey(apiKey),
		oaioption.WithHTTPClient(httpClient),
	)
	return &Adapter{
		client:         &c,
		httpClient:     httpClient,
		baseURL:        base,
		apiKey:         apiKey,
		supportsVision: supportsVision,
	}
}

func (a *Adapter) Call(
	ctx context.Context,
	model string,
	systemPrompt string,
	messages []types.Message,
	tools []types.ToolDef,
	maxTokens int,
) (*types.Response, error) {
	reasoning := isReasoningModel(model)
	oaiMsgs := messagesToOpenAI(a.supportsVision, reasoning, systemPrompt, messages)
	oaiTools := toolDefsToOpenAI(tools)

	params := openai.ChatCompletionNewParams{
		Model:    shared.ChatModel(model),
		Messages: oaiMsgs,
	}
	if reasoning {
		params.MaxCompletionTokens = openai.Int(int64(maxTokens))
	} else {
		params.MaxTokens = openai.Int(int64(maxTokens))
	}
	if len(oaiTools) > 0 {
		params.Tools = oaiTools
	}

	start := time.Now()
	resp, err := a.client.Chat.Completions.New(ctx, params)
	if err == nil {
		return openaiToResponse(resp), nil
	}

	// Fallback for strict / non-standard OpenAI-compatible gateways that reject
	// the SDK request shape (e.g. "'messages' is required and must be a list").
	if isMessagesRequiredError(err) || isBadRequestError(err) {
		rawResp, rawErr := a.callRawChatCompletions(ctx, model, systemPrompt, messages, tools, maxTokens, reasoning)
		if rawErr == nil {
			return rawResp, nil
		}
		return nil, fmt.Errorf("openai call (%s, elapsed %s): sdk: %w; raw fallback: %v", model, time.Since(start), err, rawErr)
	}

	return nil, fmt.Errorf("openai call (%s, elapsed %s): %w", model, time.Since(start), err)
}

func isMessagesRequiredError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "messages") &&
		(strings.Contains(s, "required") || strings.Contains(s, "must be a list") || strings.Contains(s, "must be an array"))
}

func isBadRequestError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "400") || strings.Contains(s, "bad request") || strings.Contains(s, "invalid_request_error")
}

// callRawChatCompletions builds a plain JSON body matching the classic
// OpenAI chat/completions curl example. Always sends "messages" as a JSON array.
func (a *Adapter) callRawChatCompletions(
	ctx context.Context,
	model, systemPrompt string,
	messages []types.Message,
	tools []types.ToolDef,
	maxTokens int,
	reasoning bool,
) (*types.Response, error) {
	msgs := messagesToRawMaps(a.supportsVision, reasoning, systemPrompt, messages)
	// Guarantee a non-null list even if conversion produced nothing.
	if msgs == nil {
		msgs = []map[string]any{}
	}

	body := map[string]any{
		"model":    model,
		"messages": msgs,
	}
	if maxTokens > 0 {
		if reasoning {
			body["max_completion_tokens"] = maxTokens
		} else {
			body["max_tokens"] = maxTokens
		}
	}
	if len(tools) > 0 {
		var rawTools []map[string]any
		for _, t := range tools {
			params := normalizeFunctionParameters(t.Parameters, t.Required)
			rawTools = append(rawTools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        t.Name,
					"description": t.Description,
					"parameters":  map[string]any(params),
				},
			})
		}
		body["tools"] = rawTools
	}

	raw, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("marshal chat completions body: %w", err)
	}

	url := a.baseURL + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+a.apiKey)

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("raw chat completions: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("raw chat completions: status %d: %s", resp.StatusCode, truncateStr(string(data), 500))
	}
	return parseChatCompletionJSON(data)
}

func messagesToRawMaps(supportsVision, reasoning bool, system string, msgs []types.Message) []map[string]any {
	out := make([]map[string]any, 0, len(msgs)+1)

	if system != "" {
		role := "system"
		if reasoning {
			role = "developer"
		}
		out = append(out, map[string]any{
			"role":    role,
			"content": system,
		})
	}

	for _, msg := range msgs {
		switch msg.Role {
		case types.RoleUser:
			var parts []map[string]any
			var toolResults []map[string]any
			hasImage := false
			var textOnly strings.Builder

			for _, b := range msg.Content {
				switch b.Type {
				case "text":
					parts = append(parts, map[string]any{
						"type": "text",
						"text": b.Text,
					})
					textOnly.WriteString(b.Text)
				case "image":
					if supportsVision {
						hasImage = true
						dataURL := fmt.Sprintf("data:%s;base64,%s", b.MimeType, b.ImageData)
						parts = append(parts, map[string]any{
							"type": "image_url",
							"image_url": map[string]any{
								"url": dataURL,
							},
						})
					} else {
						placeholder := "[Image omitted: model does not support vision]"
						parts = append(parts, map[string]any{
							"type": "text",
							"text": placeholder,
						})
						textOnly.WriteString(placeholder)
						textOnly.WriteByte('\n')
					}
				case "tool_result":
					toolResults = append(toolResults, map[string]any{
						"role":         "tool",
						"tool_call_id": b.ToolUseID,
						"content":      b.ToolOutput,
					})
				}
			}

			if len(parts) > 0 {
				if hasImage {
					out = append(out, map[string]any{
						"role":    "user",
						"content": parts,
					})
				} else {
					out = append(out, map[string]any{
						"role":    "user",
						"content": textOnly.String(),
					})
				}
			}
			out = append(out, toolResults...)

		case types.RoleAssistant:
			var text string
			var toolCalls []map[string]any

			for _, b := range msg.Content {
				switch b.Type {
				case "text":
					text += b.Text
				case "tool_use":
					toolCalls = append(toolCalls, map[string]any{
						"id":   b.ToolUseID,
						"type": "function",
						"function": map[string]any{
							"name":      b.ToolName,
							"arguments": string(b.ToolInput),
						},
					})
				}
			}

			// Skip empty assistant turns — many OpenAI-compatible proxies
			// reject messages with neither content nor tool_calls.
			if text == "" && len(toolCalls) == 0 {
				continue
			}

			asst := map[string]any{"role": "assistant"}
			if text != "" {
				asst["content"] = text
			} else {
				// Some gateways require content to be present (even empty string).
				asst["content"] = ""
			}
			if len(toolCalls) > 0 {
				asst["tool_calls"] = toolCalls
			}
			out = append(out, asst)
		}
	}

	return out
}

func parseChatCompletionJSON(body []byte) (*types.Response, error) {
	var raw struct {
		ID      string `json:"id"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content   string `json:"content"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("parse chat completion: %w", err)
	}

	r := &types.Response{
		ID:           raw.ID,
		InputTokens:  raw.Usage.PromptTokens,
		OutputTokens: raw.Usage.CompletionTokens,
	}

	if len(raw.Choices) == 0 {
		r.StopReason = "end_turn"
		return r, nil
	}

	choice := raw.Choices[0]
	switch choice.FinishReason {
	case "stop":
		r.StopReason = "end_turn"
	case "tool_calls":
		r.StopReason = "tool_use"
	case "length":
		r.StopReason = "max_tokens"
	default:
		r.StopReason = "end_turn"
	}

	if choice.Message.Content != "" {
		r.Content = append(r.Content, types.TextBlock(choice.Message.Content))
	}
	for _, tc := range choice.Message.ToolCalls {
		r.Content = append(r.Content, types.ToolUseBlock(
			tc.ID,
			tc.Function.Name,
			json.RawMessage(tc.Function.Arguments),
		))
	}
	return r, nil
}

func isReasoningModel(model string) bool {
	for _, prefix := range []string{"o1", "o3", "o4"} {
		if model == prefix || strings.HasPrefix(model, prefix+"-") {
			return true
		}
	}
	return false
}

func messagesToOpenAI(supportsVision, reasoning bool, system string, msgs []types.Message) []openai.ChatCompletionMessageParamUnion {
	var out []openai.ChatCompletionMessageParamUnion

	if system != "" {
		if reasoning {
			out = append(out, openai.DeveloperMessage(system))
		} else {
			out = append(out, openai.SystemMessage(system))
		}
	}

	for _, msg := range msgs {
		switch msg.Role {
		case types.RoleUser:
			var parts []openai.ChatCompletionContentPartUnionParam
			var toolResults []openai.ChatCompletionMessageParamUnion
			hasImage := false
			var textOnly string

			for _, b := range msg.Content {
				switch b.Type {
				case "text":
					parts = append(parts, openai.TextContentPart(b.Text))
					textOnly += b.Text
				case "image":
					if supportsVision {
						hasImage = true
						dataURL := fmt.Sprintf("data:%s;base64,%s", b.MimeType, b.ImageData)
						parts = append(parts, openai.ImageContentPart(openai.ChatCompletionContentPartImageImageURLParam{
							URL: dataURL,
						}))
					} else {
						placeholder := "[Image omitted: model does not support vision]"
						parts = append(parts, openai.TextContentPart(placeholder))
						textOnly += placeholder + "\n"
					}
				case "tool_result":
					toolResults = append(toolResults, openai.ToolMessage(b.ToolOutput, b.ToolUseID))
				}
			}

			if len(parts) > 0 {
				if hasImage {
					out = append(out, openai.UserMessage(parts))
				} else {
					out = append(out, openai.UserMessage(textOnly))
				}
			}
			out = append(out, toolResults...)

		case types.RoleAssistant:
			var text string
			var toolCalls []openai.ChatCompletionMessageToolCallParam

			for _, b := range msg.Content {
				switch b.Type {
				case "text":
					text += b.Text
				case "tool_use":
					toolCalls = append(toolCalls, openai.ChatCompletionMessageToolCallParam{
						ID: b.ToolUseID,
						Function: openai.ChatCompletionMessageToolCallFunctionParam{
							Name:      b.ToolName,
							Arguments: string(b.ToolInput),
						},
					})
				}
			}

			// Skip empty assistant turns — many OpenAI-compatible proxies
			// reject messages with neither content nor tool_calls.
			if text == "" && len(toolCalls) == 0 {
				continue
			}

			asst := openai.ChatCompletionAssistantMessageParam{}
			if text != "" {
				asst.Content.OfString = openai.String(text)
			}
			if len(toolCalls) > 0 {
				asst.ToolCalls = toolCalls
			}
			out = append(out, openai.ChatCompletionMessageParamUnion{OfAssistant: &asst})
		}
	}

	return out
}

func toolDefsToOpenAI(defs []types.ToolDef) []openai.ChatCompletionToolParam {
	var out []openai.ChatCompletionToolParam
	for _, d := range defs {
		fd := shared.FunctionDefinitionParam{
			Name:        d.Name,
			Description: openai.String(d.Description),
			Parameters:  normalizeFunctionParameters(d.Parameters, d.Required),
		}
		out = append(out, openai.ChatCompletionToolParam{Function: fd})
	}
	return out
}

// normalizeFunctionParameters accepts either:
//   - a full JSON Schema object: {"type":"object","properties":{...},"required":[...]}
//   - a properties-only map: {"name":{"type":"string"}, ...}  (Awaki tool convention)
//
// Strict OpenAI-compatible gateways reject the latter when wrongly nested under properties.
func normalizeFunctionParameters(params map[string]any, required []string) shared.FunctionParameters {
	out := shared.FunctionParameters{"type": "object"}
	if params == nil {
		out["properties"] = map[string]any{}
		if len(required) > 0 {
			out["required"] = required
		}
		return out
	}
	// Full schema already?
	if typ, ok := params["type"].(string); ok && typ == "object" {
		for k, v := range params {
			out[k] = v
		}
		if _, ok := out["properties"]; !ok {
			out["properties"] = map[string]any{}
		}
		// Sanitize property schemas (arrays need items for strict validators).
		if props, ok := out["properties"].(map[string]any); ok {
			out["properties"] = sanitizePropertySchemas(props)
		}
		if len(required) > 0 {
			if _, has := out["required"]; !has {
				out["required"] = required
			}
		}
		return out
	}
	out["properties"] = sanitizePropertySchemas(params)
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

func sanitizePropertySchemas(props map[string]any) map[string]any {
	clean := make(map[string]any, len(props))
	for name, raw := range props {
		schema, ok := raw.(map[string]any)
		if !ok {
			// Skip invalid entries (e.g. bare strings) that break strict gateways.
			continue
		}
		// Copy so we do not mutate tool definitions in place.
		cp := make(map[string]any, len(schema)+1)
		for k, v := range schema {
			cp[k] = v
		}
		if typ, _ := cp["type"].(string); typ == "array" {
			if _, hasItems := cp["items"]; !hasItems {
				cp["items"] = map[string]any{"type": "string"}
			}
		}
		clean[name] = cp
	}
	return clean
}

func openaiToResponse(resp *openai.ChatCompletion) *types.Response {
	r := &types.Response{
		ID:           resp.ID,
		InputTokens:  int(resp.Usage.PromptTokens),
		OutputTokens: int(resp.Usage.CompletionTokens),
	}

	if len(resp.Choices) == 0 {
		r.StopReason = "end_turn"
		return r
	}

	choice := resp.Choices[0]

	switch choice.FinishReason {
	case "stop":
		r.StopReason = "end_turn"
	case "tool_calls":
		r.StopReason = "tool_use"
	case "length":
		r.StopReason = "max_tokens"
	default:
		r.StopReason = "end_turn"
	}

	if choice.Message.Content != "" {
		r.Content = append(r.Content, types.TextBlock(choice.Message.Content))
	}

	for _, tc := range choice.Message.ToolCalls {
		r.Content = append(r.Content, types.ToolUseBlock(
			tc.ID,
			tc.Function.Name,
			json.RawMessage(tc.Function.Arguments),
		))
	}

	return r
}
