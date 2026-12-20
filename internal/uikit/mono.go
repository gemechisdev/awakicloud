// Package uikit holds presentation helpers shared by every Telegram screen:
// the monospace glyph mapper and the wrap-around pager maths.
package uikit

import (
	"os"
	"regexp"
	"strings"
	"sync/atomic"
)

// Protected spans (private-use sentinels) mark user/provider data that must
// stay plain: chat titles, model names, ids. Apply strips them either way.
const (
	keepOpen  = '\uE000'
	keepClose = '\uE001'
)

var monoOff atomic.Bool

func init() {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("AWAKI_UI_MONO"))) {
	case "0", "off", "false", "no":
		monoOff.Store(true)
	}
}

// SetMono turns the monospace conversion on or off (tests, UI_MONO flag).
func SetMono(on bool) { monoOff.Store(!on) }

// MonoEnabled reports whether Apply converts letters and digits.
func MonoEnabled() bool { return !monoOff.Load() }

// Keep marks s as data: Apply leaves it untouched.
func Keep(s string) string {
	if s == "" {
		return s
	}
	s = strings.NewReplacer(string(keepOpen), "", string(keepClose), "").Replace(s)
	return string(keepOpen) + s + string(keepClose)
}

// Mono maps A-Z, a-z and 0-9 to the Unicode Mathematical Monospace block
// (U+1D670.., U+1D68A.. and U+1D7F6..). Everything else passes through.
func Mono(s string) string {
	var b strings.Builder
	b.Grow(len(s) * 2)
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z':
			b.WriteRune(0x1D670 + (r - 'A'))
		case r >= 'a' && r <= 'z':
			b.WriteRune(0x1D68A + (r - 'a'))
		case r >= '0' && r <= '9':
			b.WriteRune(0x1D7F6 + (r - '0'))
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// skipRE matches spans that must never be converted: code, URLs, markdown
// link targets, HTML tags/entities, slash commands, @mentions, {placeholders}.
var skipRE = regexp.MustCompile("(?s)```.*?```|`[^`\n]*`|https?://[^\\s)\\]>]+|\\]\\([^)\\s]*\\)|</?[a-zA-Z][^>]{0,200}>|&#?[A-Za-z0-9]+;|(?:^|[\\s(])/[A-Za-z_][A-Za-z0-9_]*|@[A-Za-z0-9_]{3,}|\\{[^}\\s]*\\}")

// Apply converts UI chrome to monospace glyphs. Protected (Keep) spans and
// the skip spans above stay as they are. Sentinels are always removed.
func Apply(s string) string {
	if s == "" {
		return s
	}
	if !strings.ContainsRune(s, keepOpen) && !strings.ContainsRune(s, keepClose) && monoOff.Load() {
		return s
	}
	var out strings.Builder
	out.Grow(len(s) * 2)
	rs := []rune(s)
	start := 0
	flush := func(seg string) {
		if monoOff.Load() {
			out.WriteString(seg)
			return
		}
		last := 0
		for _, loc := range skipRE.FindAllStringIndex(seg, -1) {
			out.WriteString(Mono(seg[last:loc[0]]))
			out.WriteString(seg[loc[0]:loc[1]])
			last = loc[1]
		}
		out.WriteString(Mono(seg[last:]))
	}
	for i := 0; i < len(rs); i++ {
		if rs[i] != keepOpen {
			continue
		}
		flush(string(rs[start:i]))
		j := i + 1
		for j < len(rs) && rs[j] != keepClose {
			j++
		}
		out.WriteString(string(rs[i+1 : j]))
		if j < len(rs) {
			j++
		}
		start, i = j, j-1
	}
	flush(strings.NewReplacer(string(keepOpen), "", string(keepClose), "").Replace(string(rs[min(start, len(rs)):])))
	return out.String()
}
