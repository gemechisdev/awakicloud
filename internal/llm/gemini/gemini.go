package gemini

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
)

// Adapter talks to Google Generative Language API (Gemini).
// Format: POST {base}/{model}:generateContent?key=API_KEY
type Adapter struct {
	baseURL string
	apiKey  string
	client  *http.Client
}

func NewAdapter(baseURL, apiKey string) *Adapter {
	if baseURL == "" {
		baseURL = "https://generativelanguage.googleapis.com/v1beta"
	}
	baseURL = strings.TrimRight(baseURL, "/")
	return &Adapter{
		baseURL: baseURL,
		apiKey:  apiKey,
		client:  &http.Client{Timeout: 5 * time.Minute},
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
	// Repair dangling functionCall / orphaned functionResponse pairing.
	messages = types.NormalizeToolHistory(messages)
	model = strings.TrimPrefix(model, "models/")
	reqBody := buildRequest(systemPrompt, messages, tools, maxTokens)

	// Gemini rejects empty or omitted contents — always send a non-null array
	// with at least one user turn.
	if reqBody.Contents == nil {
		reqBody.Contents = []genContent{}
	}
	if len(reqBody.Contents) == 0 {
		reqBody.Contents = []genContent{{
			Role:  "user",
			Parts: []genPart{{Text: "Hello"}},
		}}
	}

	url := fmt.Sprintf("%s/models/%s:generateContent?key=%s", a.baseURL, model, a.apiKey)
	raw, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("gemini: marshal request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")

	start := time.Now()
	resp, err := a.client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("gemini call (%s, elapsed %s) POST %s: http: %w", model, time.Since(start), url, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("gemini call (%s, elapsed %s): read body: %w", model, time.Since(start), err)
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("gemini call (%s, elapsed %s) POST %s: status %d: %s; sent_body=%s",
			model, time.Since(start), url, resp.StatusCode, truncate(string(body), 400), truncate(string(raw), 400))
	}

	return parseResponse(body)
}

// --- request types ---

type genRequest struct {
	SystemInstruction *contentPart `json:"systemInstruction,omitempty"`
	Contents          []genContent `json:"contents"`
	Tools             []genTool    `json:"tools,omitempty"`
	GenerationConfig  *genConfig   `json:"generationConfig,omitempty"`
}

type genContent struct {
	Role  string    `json:"role"` // "user" | "model"
	Parts []genPart `json:"parts"`
}

type genPart struct {
	Text             string           `json:"text,omitempty"`
	FunctionCall     *genFunctionCall `json:"functionCall,omitempty"`
	FunctionResponse *genFunctionResp `json:"functionResponse,omitempty"`
	InlineData       *genInlineData   `json:"inlineData,omitempty"`
	// ThoughtSignature is required by Gemini 3+ when replaying functionCall
	// parts. See https://ai.google.dev/gemini-api/docs/thought-signatures
	ThoughtSignature string `json:"thoughtSignature,omitempty"`
}

type genFunctionCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type genFunctionResp struct {
	Name     string `json:"name"`
	Response any    `json:"response"`
}

type genInlineData struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"` // base64
}

type genTool struct {
	FunctionDeclarations []genFnDecl `json:"functionDeclarations"`
}

type genFnDecl struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

type genConfig struct {
	MaxOutputTokens int `json:"maxOutputTokens,omitempty"`
}

type contentPart struct {
	Parts []genPart `json:"parts"`
}

func buildRequest(system string, messages []types.Message, tools []types.ToolDef, maxTokens int) genRequest {
	req := genRequest{}
	if system != "" {
		req.SystemInstruction = &contentPart{Parts: []genPart{{Text: system}}}
	}
	if maxTokens > 0 {
		req.GenerationConfig = &genConfig{MaxOutputTokens: maxTokens}
	}
	if len(tools) > 0 {
		decls := make([]genFnDecl, 0, len(tools))
		for _, t := range tools {
			params := cleanGeminiSchema(t.Parameters)
			if params == nil {
				params = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			// Ensure JSON-schema style type / properties
			if _, ok := params["type"]; !ok {
				params = map[string]any{
					"type":       "object",
					"properties": params,
				}
			}
			// Prefer ToolDef.Required when schema has none
			if _, ok := params["required"]; !ok && len(t.Required) > 0 {
				req := make([]any, len(t.Required))
				for i, r := range t.Required {
					req[i] = r
				}
				params["required"] = req
			}
			// Re-clean after any structural wrap so no banned keys leak back in
			params = cleanGeminiSchema(params)
			decls = append(decls, genFnDecl{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  params,
			})
		}
		req.Tools = []genTool{{FunctionDeclarations: decls}}
	}

	// Gemini expects alternating user/model. Tool results are user-role functionResponse parts.
	for _, m := range messages {
		role := "user"
		if strings.ToLower(string(m.Role)) == "assistant" {
			role = "model"
		}
		var parts []genPart
		for _, b := range m.Content {
			typ := b.Type
			if typ == "" {
				typ = "text"
			}
			switch typ {
			case "text":
				if b.Text != "" {
					parts = append(parts, genPart{Text: b.Text})
				}
			case "image":
				if b.ImageData == "" {
					continue
				}
				parts = append(parts, genPart{InlineData: &genInlineData{
					MimeType: b.MimeType,
					Data:     b.ImageData,
				}})
			case "tool_use":
				if b.ToolName == "" && b.ToolUseID == "" {
					continue
				}
				args := b.ToolInput
				if len(args) == 0 {
					args = json.RawMessage(`{}`)
				}
				parts = append(parts, genPart{
					FunctionCall: &genFunctionCall{
						Name: b.ToolName,
						Args: args,
					},
					// Echo thoughtSignature exactly as received; Gemini 3+
					// validates it on the current turn's functionCall parts.
					ThoughtSignature: b.ThoughtSignature,
				})
				role = "model"
			case "tool_result":
				if b.ToolUseID == "" && b.ToolName == "" {
					continue
				}
				// Gemini wants functionResponse under user role
				role = "user"
				name := b.ToolName
				if name == "" {
					name = "tool"
				}
				resp := functionResponse(b)
				parts = append(parts, genPart{FunctionResponse: &genFunctionResp{
					Name:     name,
					Response: resp,
				}})
			}
		}
		if len(parts) == 0 {
			continue
		}
		req.Contents = append(req.Contents, genContent{Role: role, Parts: parts})
	}
	return req
}

// functionResponse builds the response object. Gemini requires a JSON object,
// so arrays, numbers and plain text are wrapped.
func functionResponse(b types.ContentBlock) map[string]any {
	out := types.EnsureNonEmptyToolOutput(b.ToolOutput)
	var obj map[string]any
	if json.Unmarshal([]byte(out), &obj) == nil && obj != nil {
		return obj
	}
	if b.ToolIsErr {
		return map[string]any{"error": out}
	}
	return map[string]any{"result": out}
}

// --- response types ---

type genResponse struct {
	Candidates []struct {
		Content struct {
			Parts []genPart `json:"parts"`
			Role  string    `json:"role"`
		} `json:"content"`
		FinishReason string `json:"finishReason"`
	} `json:"candidates"`
	UsageMetadata struct {
		PromptTokenCount     int `json:"promptTokenCount"`
		CandidatesTokenCount int `json:"candidatesTokenCount"`
		TotalTokenCount      int `json:"totalTokenCount"`
	} `json:"usageMetadata"`
}

func parseResponse(body []byte) (*types.Response, error) {
	var gr genResponse
	if err := json.Unmarshal(body, &gr); err != nil {
		return nil, fmt.Errorf("gemini: unmarshal: %w", err)
	}
	if len(gr.Candidates) == 0 {
		return nil, fmt.Errorf("gemini: empty candidates: %s", truncate(string(body), 300))
	}
	cand := gr.Candidates[0]
	out := &types.Response{
		InputTokens:  gr.UsageMetadata.PromptTokenCount,
		OutputTokens: gr.UsageMetadata.CandidatesTokenCount,
	}

	hasTool := false
	for i, p := range cand.Content.Parts {
		if p.Text != "" {
			out.Content = append(out.Content, types.TextBlock(p.Text))
		}
		if p.FunctionCall != nil {
			hasTool = true
			id := fmt.Sprintf("call_%d", i)
			args := p.FunctionCall.Args
			if len(args) == 0 {
				args = json.RawMessage(`{}`)
			}
			// Preserve thoughtSignature so the next request can echo it.
			if p.ThoughtSignature != "" {
				out.Content = append(out.Content, types.ToolUseBlockWithSignature(id, p.FunctionCall.Name, args, p.ThoughtSignature))
			} else {
				out.Content = append(out.Content, types.ToolUseBlock(id, p.FunctionCall.Name, args))
			}
		}
	}

	switch strings.ToUpper(cand.FinishReason) {
	case "STOP", "":
		if hasTool {
			out.StopReason = "tool_use"
		} else {
			out.StopReason = "end_turn"
		}
	case "MAX_TOKENS":
		out.StopReason = "max_tokens"
	case "SAFETY", "RECITATION", "OTHER":
		out.StopReason = "end_turn"
	default:
		if hasTool {
			out.StopReason = "tool_use"
		} else {
			out.StopReason = "end_turn"
		}
	}
	return out, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// geminiSchemaKeys is the Schema subset Gemini accepts on
// function_declarations[].parameters (OpenAPI 3.0 / Google Schema proto).
//
// Officially supported: type, nullable, required, format, description,
// properties, items, enum, anyOf.
//
// NOT supported (cause HTTP 400): title, $schema, additionalProperties,
// exclusiveMinimum, propertyNames, minimum, maximum, minLength, maxItems,
// default, oneOf, pattern, const, etc.
//
// type must be a single string ("object","string",…), never an array — JSON
// Schema union types like ["string","null"] become type+"nullable".
var geminiSchemaKeys = map[string]bool{
	"type":        true,
	"description": true,
	"properties":  true,
	"required":    true,
	"items":       true,
	"enum":        true,
	"nullable":    true,
	"format":      true,
	"anyOf":       true,
}

// cleanGeminiSchema recursively rewrites a JSON-schema object to the Gemini
// allowlist with correct scalar types so protobuf JSON does not see
// "Starting an object on a scalar field".
func cleanGeminiSchema(schema map[string]any) map[string]any {
	if schema == nil {
		return nil
	}
	cleaned := make(map[string]any, len(schema))

	for k, v := range schema {
		if !geminiSchemaKeys[k] {
			continue
		}
		switch k {
		case "properties":
			props, ok := v.(map[string]any)
			if !ok {
				continue
			}
			out := make(map[string]any, len(props))
			for pk, pv := range props {
				if m, ok := pv.(map[string]any); ok {
					out[pk] = cleanGeminiSchema(m)
				}
			}
			cleaned["properties"] = out

		case "items":
			if m, ok := v.(map[string]any); ok {
				cleaned["items"] = cleanGeminiSchema(m)
			} else if arr, ok := v.([]any); ok && len(arr) > 0 {
				// Tuple schemas unsupported — use first object schema if any
				if m, ok := arr[0].(map[string]any); ok {
					cleaned["items"] = cleanGeminiSchema(m)
				}
			}

		case "anyOf":
			if arr, ok := v.([]any); ok {
				cleaned["anyOf"] = cleanGeminiSchemaArray(arr)
			}

		case "required":
			if req := scalarStringSlice(v); len(req) > 0 {
				cleaned["required"] = req
			}

		case "enum":
			if en := scalarEnumSlice(v); len(en) > 0 {
				cleaned["enum"] = en
			}

		case "type":
			t, nullable := normalizeGeminiType(v)
			if t != "" {
				cleaned["type"] = t
			}
			if nullable {
				cleaned["nullable"] = true
			}

		case "nullable":
			if b, ok := v.(bool); ok {
				cleaned["nullable"] = b
			}

		case "description", "format":
			if s, ok := v.(string); ok && s != "" {
				cleaned[k] = s
			}
		}
	}

	if _, ok := cleaned["type"]; !ok {
		cleaned["type"] = "object"
	}
	if cleaned["type"] == "object" {
		if _, ok := cleaned["properties"]; !ok {
			cleaned["properties"] = map[string]any{}
		}
	}
	// Gemini rejects required[i] when that name is not in properties
	// ("property is not defined"). Drop orphan required entries.
	if req, ok := cleaned["required"].([]string); ok {
		props, _ := cleaned["properties"].(map[string]any)
		filtered := req[:0]
		for _, name := range req {
			if props != nil {
				if _, exists := props[name]; exists {
					filtered = append(filtered, name)
				}
			}
		}
		if len(filtered) > 0 {
			cleaned["required"] = filtered
		} else {
			delete(cleaned, "required")
		}
	}
	return cleaned
}

func cleanGeminiSchemaArray(arr []any) []any {
	out := make([]any, 0, len(arr))
	for _, v := range arr {
		if m, ok := v.(map[string]any); ok {
			out = append(out, cleanGeminiSchema(m))
		}
	}
	return out
}

// normalizeGeminiType maps JSON Schema type (string or ["string","null"]) to a
// single Gemini type string and optional nullable flag.
func normalizeGeminiType(v any) (typeStr string, nullable bool) {
	switch t := v.(type) {
	case string:
		return strings.ToLower(t), false
	case []any:
		var primary string
		for _, item := range t {
			s, ok := item.(string)
			if !ok {
				continue
			}
			s = strings.ToLower(s)
			if s == "null" {
				nullable = true
				continue
			}
			if primary == "" {
				primary = s
			}
		}
		return primary, nullable
	default:
		return "", false
	}
}

func scalarStringSlice(v any) []string {
	switch t := v.(type) {
	case []string:
		return append([]string(nil), t...)
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

// scalarEnumSlice keeps only JSON scalars (string/number/bool); drops objects.
func scalarEnumSlice(v any) []any {
	arr, ok := v.([]any)
	if !ok {
		// []string from some schemas
		if ss, ok := v.([]string); ok {
			out := make([]any, len(ss))
			for i, s := range ss {
				out[i] = s
			}
			return out
		}
		return nil
	}
	out := make([]any, 0, len(arr))
	for _, item := range arr {
		switch item.(type) {
		case string, float64, int, int64, float32, bool, nil:
			out = append(out, item)
		}
	}
	return out
}
