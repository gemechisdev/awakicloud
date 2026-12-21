package llm

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	types "github.com/gemechischala/awaki/internal/domain"
)

// keepBytes is how much of a trimmed text block survives (half head, half tail).
const keepBytes = 4 << 10

func blockSize(b types.ContentBlock) int {
	return len(b.Text) + len(b.ToolOutput) + len(b.ToolInput) + len(b.ImageData)
}

func messagesSize(msgs []Message) int {
	n := 0
	for _, m := range msgs {
		for _, b := range m.Content {
			n += blockSize(b)
		}
	}
	return n
}

// shrinkMessages returns a copy of msgs trimmed toward target bytes, largest
// block first. The last message is only touched when nothing else is left.
func shrinkMessages(msgs []Message, target int) []Message {
	out := slices.Clone(msgs)
	for i := range out {
		out[i].Content = slices.Clone(out[i].Content)
	}
	for size := messagesSize(out); size > target; {
		var best *types.ContentBlock
		pick := func(from, to int) {
			for i := from; i < to; i++ {
				for k := range out[i].Content {
					b := &out[i].Content[k]
					if blockSize(*b) > keepBytes+200 && (best == nil || blockSize(*b) > blockSize(*best)) {
						best = b
					}
				}
			}
		}
		pick(0, len(out)-1)
		if best == nil && len(out) > 0 {
			pick(len(out)-1, len(out))
		}
		if best == nil {
			break
		}
		before := blockSize(*best)
		switch {
		case best.ImageData != "":
			*best = types.TextBlock("[image omitted to fit the request size limit]")
		case len(best.ToolInput) > 0:
			best.ToolInput = json.RawMessage(fmt.Sprintf(`{"omitted":"%d bytes of arguments"}`, len(best.ToolInput)))
		default:
			best.Text = cutMiddle(best.Text)
			best.ToolOutput = cutMiddle(best.ToolOutput)
		}
		size -= before - blockSize(*best)
	}
	return out
}

func cutMiddle(s string) string {
	if len(s) <= keepBytes {
		return s
	}
	return strings.ToValidUTF8(s[:keepBytes/2], "") +
		fmt.Sprintf("\n…[%d bytes trimmed to fit the request size limit]…\n", len(s)-keepBytes) +
		strings.ToValidUTF8(s[len(s)-keepBytes/2:], "")
}
