package agent

import types "github.com/gemechischala/awaki/internal/domain"

// Resumable reports whether history has a pending next request: it ends on a
// user/tool-result turn, or on tool calls that never got their results.
func Resumable(turns []types.Turn) bool {
	if len(turns) == 0 {
		return false
	}
	last := turns[len(turns)-1]
	return last.Role != string(types.RoleAssistant) || len(parseResponseBlocks(last.Content).toolCalls) > 0
}

// interruptedResults answers dangling tool calls without re-running them,
// since a half-finished command may already have had side effects.
func interruptedResults(turns []types.Turn) []types.ContentBlock {
	if len(turns) == 0 || turns[len(turns)-1].Role != string(types.RoleAssistant) {
		return nil
	}
	var out []types.ContentBlock
	for _, c := range parseResponseBlocks(turns[len(turns)-1].Content).toolCalls {
		out = append(out, types.ToolResultBlockNamed(c.ToolUseID, c.ToolName,
			"Interrupted before a result was recorded. Check the current state before retrying.", true))
	}
	return out
}
