package telegram

import "testing"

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
