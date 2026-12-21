package domain

import (
	"encoding/json"
	"fmt"
	"strings"
)

// EmptyToolResultPlaceholder answers a tool call that produced no output or
// never got a result (interrupted run, lost history).
const EmptyToolResultPlaceholder = "Empty Tool Call Response"

// NormalizeToolHistory makes a FULL transcript valid for every provider
// protocol: each assistant turn's tool calls are answered, in call order, by a
// user message directly after it. Missing results are filled with
// EmptyToolResultPlaceholder, and results with no matching call are kept as
// plain text. Pairing is by position, not only by ID, because some providers
// reuse IDs (call_0) across turns. The input is not modified.
//
// Do not use it on a continuation request (previous response ID set): there the
// calls live on the server and the results alone are correct.
func NormalizeToolHistory(msgs []Message) []Message {
	out := make([]Message, 0, len(msgs))
	for i := 0; i < len(msgs); i++ {
		m := msgs[i]
		if m.Role != RoleAssistant {
			out = appendWithoutResults(out, m, nil)
			continue
		}

		var calls []ContentBlock
		content := make([]ContentBlock, 0, len(m.Content))
		for _, b := range m.Content {
			if b.Type == "tool_use" {
				if b.ToolUseID == "" {
					b.ToolUseID = fmt.Sprintf("call_missing_%d_%d", i, len(calls))
				}
				b.ToolInput = json.RawMessage(SanitizeToolArguments(b.ToolInput))
				calls = append(calls, b)
			}
			content = append(content, b)
		}
		if len(content) == 0 {
			continue
		}
		m.Content = content
		out = append(out, m)
		if len(calls) == 0 {
			continue
		}

		// Look for this turn's results up to the next assistant turn.
		end := i + 1
		for end < len(msgs) && msgs[end].Role != RoleAssistant {
			end++
		}
		used := map[[2]int]bool{} // {message, block} positions taken as results
		results := make([]ContentBlock, 0, len(calls))
		for _, c := range calls {
			res := ToolResultBlockNamed(c.ToolUseID, c.ToolName, EmptyToolResultPlaceholder, false)
		search:
			for j := i + 1; j < end; j++ {
				for k, b := range msgs[j].Content {
					if b.Type == "tool_result" && b.ToolUseID == c.ToolUseID && !used[[2]int{j, k}] {
						used[[2]int{j, k}] = true
						res = b
						res.ToolOutput = EnsureNonEmptyToolOutput(b.ToolOutput)
						break search
					}
				}
			}
			results = append(results, res)
		}
		out = append(out, Message{Role: RoleUser, Content: results})
		for j := i + 1; j < end; j++ {
			out = appendWithoutResults(out, msgs[j], func(k int) bool { return used[[2]int{j, k}] })
		}
		i = end - 1
	}
	return out
}

// appendWithoutResults appends a non-assistant message, skipping blocks already
// used as results and turning any other tool_result into a text note.
func appendWithoutResults(out []Message, m Message, used func(int) bool) []Message {
	content := make([]ContentBlock, 0, len(m.Content))
	for k, b := range m.Content {
		if used != nil && used(k) {
			continue
		}
		if b.Type == "tool_result" {
			b = TextBlock("[tool result without a matching call] " + EnsureNonEmptyToolOutput(b.ToolOutput))
		}
		content = append(content, b)
	}
	if len(content) == 0 {
		return out
	}
	m.Content = content
	return append(out, m)
}

// SanitizeToolArguments returns raw if it is a JSON object, otherwise "{}".
func SanitizeToolArguments(raw json.RawMessage) string {
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return "{}"
	}
	return string(raw)
}

// EnsureNonEmptyToolOutput substitutes EmptyToolResultPlaceholder for "".
func EnsureNonEmptyToolOutput(out string) string {
	if out == "" {
		return EmptyToolResultPlaceholder
	}
	return out
}

// IsRequestTooLarge reports a provider's "request body too large" rejection.
// Resending the same body cannot succeed.
func IsRequestTooLarge(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	for _, m := range []string{"request_too_large", "status 413", "413 request entity", "413 payload", "request body too large"} {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}
