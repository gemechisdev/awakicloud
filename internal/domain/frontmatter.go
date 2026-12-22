package domain

import (
	"fmt"
	"strconv"
	"strings"
)

// SkillDoc is a parsed SKILL.md.
type SkillDoc struct {
	Name        string
	Description string
	Body        string // markdown without frontmatter
}

// ParseSkillMD reads the frontmatter subset used by Agent Skills: plain,
// quoted, block (> >- | |-) and multi-line values. The closing delimiter must
// be a line of its own, so "---" inside a value or the body is harmless.
func ParseSkillMD(content string) SkillDoc {
	text := strings.ReplaceAll(strings.TrimPrefix(content, "\ufeff"), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	whole := SkillDoc{Body: strings.TrimSpace(text)}
	if strings.TrimSpace(lines[0]) != "---" {
		return whole
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimRight(lines[i], " \t") == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return whole
	}
	doc := SkillDoc{Body: strings.TrimSpace(strings.Join(lines[end+1:], "\n"))}
	fm := lines[1:end]
	for i := 0; i < len(fm); i++ {
		line := fm[i]
		if line == "" || line[0] == ' ' || line[0] == '\t' {
			continue
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok || (key != "name" && key != "description") {
			continue
		}
		var cont []string
		for i+1 < len(fm) && (strings.TrimSpace(fm[i+1]) == "" || fm[i+1][0] == ' ' || fm[i+1][0] == '\t') {
			i++
			if t := strings.TrimSpace(fm[i]); t != "" {
				cont = append(cont, t)
			}
		}
		val = strings.TrimSpace(val)
		if strings.HasPrefix(val, ">") || strings.HasPrefix(val, "|") {
			val = strings.Join(cont, " ")
		} else {
			val = strings.TrimSpace(strings.Join(append([]string{val}, cont...), " "))
			val = unquote(val)
		}
		if key == "name" {
			doc.Name = val
		} else {
			doc.Description = val
		}
	}
	return doc
}

func unquote(v string) string {
	if len(v) < 2 {
		return v
	}
	if v[0] == '"' && v[len(v)-1] == '"' {
		if s, err := strconv.Unquote(v); err == nil {
			return s
		}
		return v[1 : len(v)-1]
	}
	if v[0] == '\'' && v[len(v)-1] == '\'' {
		return strings.ReplaceAll(v[1:len(v)-1], "''", "'")
	}
	return v
}

// BrokenDescription reports values left behind by the old line-based parser.
func BrokenDescription(d string) bool {
	switch strings.TrimSpace(d) {
	case "", ">", ">-", ">+", "|", "|-", "|+":
		return true
	}
	return false
}

// SkillDescription returns the best description for a stored skill: the
// frontmatter, then the stored value, then the first paragraph of the body.
func SkillDescription(content, stored string) string {
	doc := ParseSkillMD(content)
	if !BrokenDescription(doc.Description) {
		return doc.Description
	}
	if !BrokenDescription(stored) {
		return stored
	}
	for _, p := range strings.Split(doc.Body, "\n\n") {
		p = strings.Join(strings.Fields(p), " ")
		if p != "" && !strings.HasPrefix(p, "#") {
			return ClipText(p, 300)
		}
	}
	return ""
}

// ComposeSkillMD keeps content that already has a usable description and
// otherwise writes clean frontmatter above the body.
func ComposeSkillMD(name, description, content string) string {
	doc := ParseSkillMD(content)
	if !BrokenDescription(doc.Description) || BrokenDescription(description) {
		return content
	}
	return fmt.Sprintf("---\nname: %s\ndescription: %q\n---\n\n%s\n", name, description, doc.Body)
}

// ClipText shortens s to at most n runes.
func ClipText(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n-1])) + "…"
}
