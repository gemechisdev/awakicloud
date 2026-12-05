package agent

import (
	"encoding/json"
	types "github.com/gemechischala/awaki/internal/domain"

	"github.com/rs/zerolog/log"
)

type parsedResponse struct {
	assistantBlocks []types.ContentBlock
	toolCalls       []types.ContentBlock
	textContent     string
}

// buildLLMMessages projects the agent's working set of turns into the message
// form the LLM client expects. Empty turns and empty text/image blocks are
// dropped so providers that require non-empty message content (Anthropic,
// many OpenAI proxies) do not reject the request.
func buildLLMMessages(turns []types.Turn) []types.Message {
	msgs := make([]types.Message, 0, len(turns))
	for _, t := range turns {
		if len(t.Content) == 0 {
			continue
		}
		cleaned := make([]types.ContentBlock, 0, len(t.Content))
		for _, b := range t.Content {
			switch b.Type {
			case "text", "":
				if b.Text == "" {
					continue
				}
				b.Type = "text"
				cleaned = append(cleaned, b)
			case "image":
				if b.ImageData == "" {
					continue
				}
				cleaned = append(cleaned, b)
			case "tool_use":
				if b.ToolName == "" && b.ToolUseID == "" {
					continue
				}
				cleaned = append(cleaned, b)
			case "tool_result":
				if b.ToolUseID == "" {
					continue
				}
				cleaned = append(cleaned, b)
			default:
				cleaned = append(cleaned, b)
			}
		}
		if len(cleaned) == 0 {
			continue
		}
		role := types.RoleUser
		if t.Role == string(types.RoleAssistant) {
			role = types.RoleAssistant
		}
		msgs = append(msgs, types.Message{Role: role, Content: cleaned})
	}
	return msgs
}

func parseResponseBlocks(content []types.ContentBlock) parsedResponse {
	var p parsedResponse
	for _, block := range content {
		switch block.Type {
		case "tool_use":
			p.toolCalls = append(p.toolCalls, block)
			p.assistantBlocks = append(p.assistantBlocks, block)
		case "text":
			p.textContent += block.Text
			p.assistantBlocks = append(p.assistantBlocks, block)
		}
	}
	return p
}

func unmarshalToolInput(raw json.RawMessage) map[string]any {
	var input map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &input); err != nil {
			log.Error().Err(err).Msg("failed to unmarshal tool input")
		}
	}
	return input
}
