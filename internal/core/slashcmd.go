package core

import "regexp"

// slashCommandRE matches a message that is a single slash command, optionally
// addressed to a bot ("/name", "/name@bot", "/name args..."). A path such as
// "/home/me/file.go fix it" does not match, so it still reaches the agent.
var slashCommandRE = regexp.MustCompile(`^/[A-Za-z0-9_]{1,32}(@[A-Za-z0-9_]+)?(\s|$)`)

// isUnknownSlashCommand reports whether text looks like a slash command. It is
// called only after registered commands and active wizards have had their
// chance, so whatever matches here is a command nobody handles: it must be
// ignored, never forwarded to the AI agent as if it were a request.
func isUnknownSlashCommand(text string) bool {
	return slashCommandRE.MatchString(trimSpaceLeft(text))
}

func trimSpaceLeft(s string) string {
	for len(s) > 0 && (s[0] == ' ' || s[0] == '\t' || s[0] == '\n' || s[0] == '\r') {
		s = s[1:]
	}
	return s
}

// wizardSlashWord reports the slash words a running wizard may consume
// ("/cancel" is handled separately, earlier).
func wizardSlashWord(text string) bool { return text == "/skip" || text == "/clear" }
