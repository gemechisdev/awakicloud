package exim

import (
	"bytes"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/gemechischala/awaki/internal/store"
)

// maxToolChars caps each tool input/output in a transcript.
const maxToolChars = 4000

// Transcript renders a chat (messages already loaded) as Markdown. Tool inputs
// and outputs are included only when withTools is set, since they are noisy and
// may contain secrets.
func Transcript(ch *store.Chat, loc *time.Location, withTools bool) []byte {
	if loc == nil {
		loc = time.UTC
	}
	stamp := func(t time.Time) string { return t.In(loc).Format("2006-01-02 15:04 MST") }

	var b bytes.Buffer
	title := strings.Join(strings.Fields(ch.Title), " ")
	if title == "" {
		title = "Untitled chat"
	}
	fmt.Fprintf(&b, "# %s\n\n", title)
	if !ch.StartedAt.IsZero() {
		fmt.Fprintf(&b, "- Started: %s\n", stamp(ch.StartedAt))
	}
	if ch.ProjectSlug != "" {
		fmt.Fprintf(&b, "- Project: %s\n", ch.ProjectSlug)
	}

	speaker := ""
	for _, turn := range ch.Messages() {
		var body bytes.Buffer
		for _, c := range turn.Content {
			switch c.Type {
			case "text":
				if text := strings.TrimSpace(c.Text); text != "" {
					fmt.Fprintf(&body, "%s\n\n", text)
				}
			case "image":
				body.WriteString("_[image]_\n\n")
			case "tool_use":
				fmt.Fprintf(&body, "> 🔧 `%s`\n\n", c.ToolName)
				if withTools && len(c.ToolInput) > 0 {
					writeFenced(&body, string(c.ToolInput))
				}
			case "tool_result":
				if !withTools {
					continue
				}
				label := "Result"
				if c.ToolIsErr {
					label = "Error"
				}
				fmt.Fprintf(&body, "**%s**\n\n", label)
				writeFenced(&body, c.ToolOutput)
			}
		}
		if body.Len() == 0 {
			continue
		}
		// Tool results travel in "user" turns but belong to the assistant.
		who := "Assistant"
		if turn.Role == "user" && !onlyToolResults(turn) {
			who = "You"
		}
		if who != speaker {
			speaker = who
			fmt.Fprintf(&b, "\n---\n\n## %s", who)
			if !turn.Timestamp.IsZero() {
				fmt.Fprintf(&b, " · %s", stamp(turn.Timestamp))
			}
			b.WriteString("\n\n")
		}
		b.Write(body.Bytes())
	}
	return b.Bytes()
}

func onlyToolResults(t store.Turn) bool {
	for _, c := range t.Content {
		if c.Type != "tool_result" {
			return false
		}
	}
	return len(t.Content) > 0
}

// writeFenced writes s in a code fence longer than any backtick run inside it.
func writeFenced(b *bytes.Buffer, s string) {
	if r := []rune(s); len(r) > maxToolChars {
		s = string(r[:maxToolChars]) + "\n… (truncated)"
	}
	fence := "```"
	for strings.Contains(s, fence) {
		fence += "`"
	}
	fmt.Fprintf(b, "%s\n%s\n%s\n\n", fence, s, fence)
}

// FileStem turns a chat title into a safe file name. Letters of any script
// (Ge'ez included) are kept.
func FileStem(title string) string {
	var out []rune
	dash := false
	for _, r := range strings.ToLower(title) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) {
			if dash && len(out) > 0 {
				out = append(out, '-')
			}
			out, dash = append(out, r), false
		} else {
			dash = true
		}
		if len(out) >= 40 {
			break
		}
	}
	if len(out) == 0 {
		return "chat"
	}
	return string(out)
}
