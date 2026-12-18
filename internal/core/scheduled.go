package core

import (
	"context"
	"fmt"
	"strings"

	"github.com/gemechischala/awaki/internal/channel"
	"github.com/gemechischala/awaki/internal/scheduler"
	systemtools "github.com/gemechischala/awaki/internal/tools/system"
	"github.com/gemechischala/awaki/internal/transport"
	"github.com/google/uuid"
)

// runScheduledByMode dispatches a fired schedule. Only agent mode uses the AI.
func (e *Engine) runScheduledByMode(ctx context.Context, reply transport.Replier, id, command, skill string) (string, error) {
	t, ok := e.scheduler.Get(id)
	if !ok {
		return "", nil
	}
	agentMode := t.Mode == "" || t.Mode == scheduler.ModeAgent
	if agentMode {
		// Check before the shell step so a retry doesn't run it twice.
		e.mu.Lock()
		busy := e.active != nil
		e.mu.Unlock()
		if busy {
			return "", scheduler.ErrBusy
		}
	}

	var out string
	var runErr error
	if t.Shell != "" {
		// Same tool as the agent's bash, so the command guard still applies.
		res := systemtools.BashTool().Handler(ctx, map[string]any{"command": t.Shell, "timeout": "280"})
		out = res.Output
		if res.IsErr {
			runErr = fmt.Errorf("%s", truncRunes(out, 300))
		}
	}

	switch t.Mode {
	case scheduler.ModeSilent:
		return out, runErr
	case scheduler.ModeNotify:
		text := "🔔 " + command
		if t.Shell != "" && runErr == nil {
			text += "\n✅ Succeeded"
		} else if runErr != nil {
			first, _, _ := strings.Cut(out, "\n")
			text += "\n❌ Failed: " + truncRunes(first, 120)
		}
		if err := reply.SendText(ctx, text); err != nil {
			return out, err
		}
		return out, runErr
	}
	if t.Shell != "" {
		command += "\n\nThe scheduler already ran `" + t.Shell + "`. Result:\n" + truncRunes(out, 4000)
	}
	return e.RunScheduledTask(ctx, reply, id, command, skill)
}

func (e *Engine) uiNewSchedule(ctx context.Context, msg channel.Message, mode string) {
	e.ui.clear(wizKey(msg))
	back := []channel.Button{{Text: "❌ Cancel", CallbackData: "ui:schedules"}}
	help := map[string]string{
		scheduler.ModeAgent:  "line 1: when\nline 2: shell command, or -\nline 3+: instruction for the AI",
		scheduler.ModeNotify: "line 1: when\nline 2: shell command, or -\nline 3+: message to send you",
		scheduler.ModeSilent: "line 1: when\nline 2+: shell command",
	}[mode]
	if help == "" {
		e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
			Text: "➕ New schedule — what should happen when it fires?",
			Rows: [][]channel.Button{
				{{Text: "🤖 Wake AI agent", CallbackData: "ui:schednew:agent"}},
				{{Text: "🔔 Notify me (no AI)", CallbackData: "ui:schednew:notify"}},
				{{Text: "🔇 Run silently", CallbackData: "ui:schednew:silent"}},
				back,
			},
		})
		return
	}
	e.ui.set(wizKey(msg), &uiWizard{Kind: "add_schedule", Step: mode})
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
		Text: "Send in one message:\n" + help + "\n\nWhen: every 5m · in 2h · at 15:30 · 0 8 * * *",
		Rows: [][]channel.Button{back},
	})
}

func (e *Engine) wizardAddSchedule(ctx context.Context, msg channel.Message, mode, text string) bool {
	when, rest, _ := strings.Cut(text, "\n")
	t := scheduler.TaskData{ID: "s-" + uuid.NewString()[:8], Schedule: strings.TrimSpace(when), Mode: mode, ChatID: msg.ChatID}
	if mode == scheduler.ModeSilent {
		t.Shell = strings.TrimSpace(rest)
	} else {
		shell, body, _ := strings.Cut(rest, "\n")
		if shell = strings.TrimSpace(shell); shell != "-" {
			t.Shell = shell
		}
		t.Command = strings.TrimSpace(body)
	}
	t.Label = truncRunes(firstNonBlank(t.Command, t.Shell), 40)
	if err := e.scheduler.AddTask(t); err != nil {
		_ = msg.Reply.SendText(ctx, err.Error()+"\nSend it again, or tap Cancel.")
		return true
	}
	e.ui.clear(wizKey(msg))
	e.uiScheduleDetail(ctx, msg, t.ID)
	return true
}

func firstNonBlank(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
