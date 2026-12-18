package telegram

import (
	"testing"

	"github.com/go-telegram/bot/models"
)

func TestMentionsBotNeedsStandaloneHandle(t *testing.T) {
	names := []string{"awakibot"}
	yes := []string{"@awakibot hi", "hey @AwakiBot, do this", "do it @awakibot", "(@awakibot)", "x\n@awakibot"}
	no := []string{"@awakibot2 hi", "mail me@awakibot", "@awaki", "no mention", "@awakibot_x go", ""}
	for _, s := range yes {
		if !mentionsBot(names, s) {
			t.Errorf("%q should mention the bot", s)
		}
	}
	for _, s := range no {
		if mentionsBot(names, s) {
			t.Errorf("%q should not mention the bot", s)
		}
	}
}

func TestCommandForBot(t *testing.T) {
	names := []string{"awakibot"}
	cases := map[string]bool{
		"/new":               true,
		"/new some args":     true,
		"/new@awakibot":      true,
		"/new@AwakiBot args": true,
		"/new@otherbot":      false,
		"/new@awakibot2":     false,
		"  /stop":            true,
		"":                   false,
	}
	for in, want := range cases {
		if got := commandForBot(names, in); got != want {
			t.Errorf("commandForBot(%q) = %v, want %v", in, got, want)
		}
	}
	// no known username: be permissive
	if !commandForBot(nil, "/new@whoever") {
		t.Error("unknown bot name should not drop commands")
	}
}

func TestIsSlashCommand(t *testing.T) {
	if !isSlashCommand(" /new") || isSlashCommand("hello /new") || isSlashCommand("") {
		t.Error("isSlashCommand misclassified input")
	}
}

func TestIsNavigationReply(t *testing.T) {
	nav := &models.Message{Text: "💬 New Chat", ReplyToMessage: &models.Message{
		Text: "Navigation", From: &models.User{ID: 42, IsBot: true}}}
	if !isNavigationReply(nav, 42) {
		t.Error("reply-keyboard tap in a group not recognised")
	}
	if isNavigationReply(nav, 7) {
		t.Error("reply to another bot's Navigation message treated as a tap")
	}
	quote := &models.Message{Text: "why?", ReplyToMessage: &models.Message{
		Text: "Navigation", From: &models.User{ID: 99}}}
	if isNavigationReply(quote, 42) {
		t.Error("a human quoting the word Navigation was treated as a tap")
	}
	if isNavigationReply(&models.Message{Text: "hi"}, 42) {
		t.Error("plain message treated as a tap")
	}
}

func TestLooksLikeSlashCommand(t *testing.T) {
	yes := []string{"/foo", "/foo bar", "/foo@awakibot", " /foo", "/a_b1 x\ny"}
	no := []string{"hello", "/home/me/x.go fix it", "/", "//x", "see /foo", ""}
	for _, s := range yes {
		if !looksLikeSlashCommand(s) {
			t.Errorf("%q should look like a command", s)
		}
	}
	for _, s := range no {
		if looksLikeSlashCommand(s) {
			t.Errorf("%q should not look like a command", s)
		}
	}
	for _, w := range []string{"/cancel", "/skip", "/clear"} {
		if !isWizardWord(w) {
			t.Errorf("%s should be a wizard word", w)
		}
	}
	if isWizardWord("/new") {
		t.Error("/new is not a wizard word")
	}
}
