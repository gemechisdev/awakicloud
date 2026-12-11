package core

import (
	"context"
	"strings"
	"time"

	"github.com/gemechischala/awaki/internal/channel"
	types "github.com/gemechischala/awaki/internal/domain"
	"github.com/gemechischala/awaki/internal/llm"
	oaipkg "github.com/gemechischala/awaki/internal/llm/openai"
	"github.com/gemechischala/awaki/internal/providers"
)

const askTimeout = 5 * time.Minute

// cmdAsk sends one stand-alone question to the active model: no system prompt,
// soul, memory, history or tools, and nothing is written to the chat. It uses
// its own client and goroutine so a running agent is not touched.
func (e *Engine) cmdAsk(ctx context.Context, msg channel.Message, question string) {
	reply := msg.Reply
	if question == "" {
		_ = reply.SendText(ctx, "Usage: /ask <question>\nOne-off answer. No memory, history or tools, and nothing is saved.")
		return
	}
	model, provider, err := e.providers.ActivePair()
	if err != nil {
		_ = reply.SendText(ctx, "No model selected. Use /models first.")
		return
	}
	cfg, err := providers.ToLLMProvider(provider, model, askTimeout)
	if err != nil {
		_ = reply.SendText(ctx, err.Error())
		return
	}
	client := llm.NewClient(*cfg, nil)

	go func() {
		askCtx := llm.WithWaitNotice(oaipkg.WithNoStore(ctx), func(d time.Duration) {
			_ = reply.SendText(ctx, "⏳ /ask is waiting for the rate limit: "+d.Round(time.Second).String())
		})
		resp, err := client.Call(askCtx,
			[]types.Message{types.NewUserMessage(types.TextBlock(question))},
			llm.CallOptions{NoTools: true, Stateless: true})
		if err != nil {
			_ = reply.SendText(ctx, "❌ /ask failed: "+truncRunes(err.Error(), 500))
			return
		}
		var b strings.Builder
		for _, c := range resp.Content {
			if c.Type == "text" {
				b.WriteString(c.Text)
			}
		}
		answer := strings.TrimSpace(b.String())
		if answer == "" {
			answer = "(the model returned no text)"
		}
		_ = reply.SendText(ctx, "💬 "+answer)
	}()
}
