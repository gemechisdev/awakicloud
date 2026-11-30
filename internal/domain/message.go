package domain

import "encoding/json"

type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

type Message struct {
	Role    Role
	Content []ContentBlock
}

type ContentBlock struct {
	Type       string          `json:"type"` // "text", "image", "tool_use", "tool_result"
	Text       string          `json:"text,omitempty"`
	ToolUseID  string          `json:"tool_use_id,omitempty"`
	ToolName   string          `json:"tool_name,omitempty"`
	ToolInput  json.RawMessage `json:"tool_input,omitempty"`
	ToolOutput string          `json:"tool_output,omitempty"`
	ToolIsErr  bool            `json:"tool_is_err,omitempty"`
	ImageData  string          `json:"image_data,omitempty"`
	MimeType   string          `json:"mime_type,omitempty"`
	// ThoughtSignature is an opaque token returned by Gemini 3+ models on
	// functionCall parts. It must be echoed verbatim on the next request or
	// the API returns 400 (missing thought_signature). Other providers ignore it.
	ThoughtSignature string `json:"thought_signature,omitempty"`
}

type ToolDef struct {
	Name        string
	Description string
	Parameters  map[string]any
	Required    []string
}

type Response struct {
	ID           string
	Content      []ContentBlock
	StopReason   string // "end_turn", "tool_use", "max_tokens"
	InputTokens  int
	OutputTokens int
	// ContinuationID is a provider server-side conversation/interaction id
	// (Gemini previous_interaction_id, OpenAI previous_response_id). Empty when
	// the provider is stateless or continuation is disabled.
	ContinuationID string
}

func TextBlock(text string) ContentBlock {
	return ContentBlock{Type: "text", Text: text}
}

func ImageBlock(mimeType, base64Data string) ContentBlock {
	return ContentBlock{Type: "image", MimeType: mimeType, ImageData: base64Data}
}

func ToolUseBlock(id, name string, input json.RawMessage) ContentBlock {
	return ContentBlock{Type: "tool_use", ToolUseID: id, ToolName: name, ToolInput: input}
}

// ToolUseBlockWithSignature is like ToolUseBlock but preserves a Gemini
// thoughtSignature so it can be replayed on the next generateContent call.
func ToolUseBlockWithSignature(id, name string, input json.RawMessage, thoughtSig string) ContentBlock {
	return ContentBlock{
		Type:             "tool_use",
		ToolUseID:        id,
		ToolName:         name,
		ToolInput:        input,
		ThoughtSignature: thoughtSig,
	}
}

func ToolResultBlock(id, output string, isErr bool) ContentBlock {
	return ContentBlock{Type: "tool_result", ToolUseID: id, ToolOutput: output, ToolIsErr: isErr}
}

// ToolResultBlockNamed is like ToolResultBlock but also sets ToolName so
// providers that require it on function responses (Gemini) can match the call.
func ToolResultBlockNamed(id, name, output string, isErr bool) ContentBlock {
	return ContentBlock{Type: "tool_result", ToolUseID: id, ToolName: name, ToolOutput: output, ToolIsErr: isErr}
}

func ExtractText(blocks []ContentBlock) string {
	var s string
	for _, b := range blocks {
		if b.Type == "text" {
			s += b.Text
		}
	}
	return s
}

func NewUserMessage(blocks ...ContentBlock) Message {
	return Message{Role: RoleUser, Content: blocks}
}
