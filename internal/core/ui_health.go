package core

import (
	"context"
	"time"

	"github.com/gemechischala/awaki/internal/channel"
	"github.com/gemechischala/awaki/internal/domain"
	"github.com/gemechischala/awaki/internal/llm"
	"github.com/gemechischala/awaki/internal/providers"
)

const (
	healthLegend = "🟢 working · 🟡 limited · 🔴 failing · ⚪ not tried"
	testTimeout  = 45 * time.Second
)

func healthIcon(s providers.HealthState) string {
	switch s {
	case providers.HealthOK:
		return "🟢"
	case providers.HealthLimited:
		return "🟡"
	case providers.HealthFailed:
		return "🔴"
	}
	return "⚪"
}

// healthLine is the status row under a model in a list.
func (e *Engine) healthLine(m providers.Model) string {
	h, ok := e.providers.ModelHealth(m)
	if !ok {
		return "\n   ⚪ not tried"
	}
	line := "\n   " + healthIcon(h.State) + " "
	if h.State == providers.HealthOK {
		line += "working"
	} else {
		line += keep(truncRunes(h.Reason, 50))
	}
	return line + " · " + ago(h.At, nowFn())
}

func (e *Engine) healthDetail(m providers.Model) string {
	h, ok := e.providers.ModelHealth(m)
	if !ok {
		return "Status: ⚪ not tried yet"
	}
	if h.State == providers.HealthOK {
		return "Status: 🟢 working · " + ago(h.At, nowFn())
	}
	out := "Status: " + healthIcon(h.State) + " " + keep(h.Reason) + " · " + ago(h.At, nowFn())
	if h.Fails > 1 {
		out += " · " + plural(h.Fails, "failure", "failures") + " in a row"
	}
	if !h.LastOK.IsZero() {
		out += "\nLast success: " + ago(h.LastOK, nowFn())
	}
	return out
}

func (e *Engine) isWorking(m providers.Model) bool {
	h, ok := e.providers.ModelHealth(m)
	return ok && h.State == providers.HealthOK
}

// uiTestModel sends one tiny request so a model can be checked without
// switching to it. It runs in the background to keep the bot responsive.
func (e *Engine) uiTestModel(ctx context.Context, msg channel.Message, id string) {
	m, ok := e.providers.GetModel(id)
	if !ok {
		_ = msg.Reply.SendText(ctx, "Model not found.")
		return
	}
	p, _ := e.providers.GetProvider(m.ProviderID)
	lp, err := providers.ToLLMProvider(p, m, testTimeout)
	if err != nil {
		_ = msg.Reply.SendText(ctx, "Cannot test: "+err.Error())
		return
	}
	_ = msg.Reply.SendText(ctx, "🧪 Testing "+m.DisplayName+"…")
	bg := context.WithoutCancel(ctx)
	go func() {
		start := time.Now()
		_, err := llm.NewClient(*lp, nil).Call(bg,
			[]llm.Message{userText("Reply with OK.")},
			llm.CallOptions{NoTools: true, Stateless: true, MaxTokens: 64})
		e.providers.RecordHealth(m.ID, m.ModelID, err)
		result := "🟢 " + m.DisplayName + " answered in " + time.Since(start).Round(100*time.Millisecond).String()
		if h, ok := e.providers.ModelHealth(m); ok && err != nil {
			result = healthIcon(h.State) + " " + m.DisplayName + ": " + h.Reason
		}
		_ = msg.Reply.SendText(bg, result)
		e.uiModelDetail(bg, msg, id)
	}()
}

func userText(s string) llm.Message {
	return domain.NewUserMessage(domain.TextBlock(s))
}
