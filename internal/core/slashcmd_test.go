package core

import (
	"testing"

	"github.com/gemechischala/awaki/internal/channel"
	"github.com/gemechischala/awaki/internal/transport"
)

func TestIsUnknownSlashCommand(t *testing.T) {
	yes := []string{"/foo", "/foo bar baz", "/foo@bot", "  /foo", "/skip", "/clear"}
	no := []string{"hi", "/home/me/main.go please fix", "/", "look at /foo", ""}
	for _, s := range yes {
		if !isUnknownSlashCommand(s) {
			t.Errorf("%q should be treated as a stray command", s)
		}
	}
	for _, s := range no {
		if isUnknownSlashCommand(s) {
			t.Errorf("%q must still reach the agent", s)
		}
	}
}

// An unhandled slash command must produce no reply and no agent run, even
// while the agent is waiting for an answer.
func TestUnknownCommandIsIgnored(t *testing.T) {
	h := accountHarness(t)
	run := &activeRun{userID: tOwner, replyInbox: make(chan string, 1)}
	h.e.active = run
	before := len(h.rep.texts)
	h.e.handleMessage(h.ctx, h.as(tOwner, "/doesnotexist now"))
	select {
	case got := <-run.replyInbox:
		t.Fatalf("stray command was delivered to the agent as an answer: %q", got)
	default:
	}
	if len(h.rep.texts) != before || len(h.ch.all) != 0 {
		t.Fatal("stray command produced output (steer card / reply)")
	}
	// A normal message still goes through the busy path.
	h.e.handleMessage(h.ctx, h.as(tOwner, "a real answer"))
	select {
	case <-run.replyInbox:
	default:
		t.Fatal("normal text no longer reaches the waiting agent")
	}
}

// With a wizard open, /skip and /clear are consumed by it.
func TestWizardSlashWordsReachWizard(t *testing.T) {
	h := accountHarness(t)
	h.e.ui.set(tOwner, &uiWizard{Kind: "add_account"})
	if !h.e.handleUICallback(h.ctx, h.as(tOwner, "/skip")) {
		t.Fatal("/skip was not consumed by the open wizard")
	}
	_ = channel.Message{}
	_ = transport.Attachment{}
}
