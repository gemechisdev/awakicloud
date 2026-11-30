package telegram

import (
	"context"
	"github.com/gemechischala/awaki/internal/channel/telegram/rich"
	"github.com/gemechischala/awaki/internal/transport"
	"time"

	"github.com/rs/zerolog/log"
)

const (
	minEditInterval = 800 * time.Millisecond
	thinkingDelay   = 10 * time.Second
)

func buildToolStatus(e transport.ToolStartEvent, plan []transport.PlanTask) transport.AgentStatus {
	label := e.Label
	if label == "" {
		label = e.Name
	}
	if e.Detail != "" {
		label = label + ": " + e.Detail
	}

	phase := transport.Phase(e.Phase)
	if phase == "" {
		phase = transport.PhaseTool
	}

	return transport.AgentStatus{Phase: phase, Tool: e.Name, Detail: label, Plan: plan}
}

func formatMessageWithLevel(text string, level transport.MessageLevel) string {
	switch level {
	case transport.LevelSuccess:
		return "✅ " + text
	case transport.LevelWarning:
		return "⚠️ " + text
	default:
		return "💡 " + text
	}
}

func (r *replier) ConsumeEvents(ctx context.Context, events <-chan transport.Event, replyInbox <-chan string) string {
	_ = r.SendTyping(ctx)
	statusID := r.sendStatus(ctx, transport.AgentStatus{Phase: transport.PhaseThinking})

	var (
		currentPlan []transport.PlanTask

		pending      *transport.AgentStatus
		lastText     string
		lastEditTime time.Time

		flushTimer *time.Timer
		flushCh    <-chan time.Time

		hadTool    bool
		thinkTimer *time.Timer
		thinkCh    <-chan time.Time

		draftID       int
		draftActive   bool
		draftLastText string
	)

	lastText = formatStatus(transport.AgentStatus{Phase: transport.PhaseThinking})
	lastEditTime = time.Now()

	defer func() {
		if flushTimer != nil {
			flushTimer.Stop()
		}
		if thinkTimer != nil {
			thinkTimer.Stop()
		}
		// Drafts auto-expire after 30s; no explicit delete needed.
	}()

	cancelThinking := func() {
		if thinkTimer != nil {
			thinkTimer.Stop()
			thinkTimer = nil
			thinkCh = nil
		}
	}

	flush := func() {
		if flushTimer != nil {
			flushTimer.Stop()
			flushTimer = nil
			flushCh = nil
		}
		if pending == nil || statusID == 0 {
			return
		}
		text := formatStatus(*pending)
		if text != lastText {
			_ = r.SendTyping(ctx)
			r.updateStatus(ctx, statusID, *pending)
			lastText = text
			lastEditTime = time.Now()
		}
		pending = nil
	}

	schedule := func(s transport.AgentStatus) {
		pending = &s
		elapsed := time.Since(lastEditTime)
		if elapsed >= minEditInterval {
			flush()
			return
		}
		if flushTimer == nil {
			flushTimer = time.NewTimer(minEditInterval - elapsed)
			flushCh = flushTimer.C
		}
	}

	restoreStatus := func() int {
		if statusID == 0 {
			return 0
		}
		return r.sendStatus(ctx, transport.AgentStatus{
			Phase: transport.PhaseWorking,
			Plan:  currentPlan,
		})
	}

	for {
		select {
		case ev, ok := <-events:
			if !ok {
				// Channel closed without a terminal Done/Error — the run was
				// cancelled. Clean up the dangling status message.
				if statusID != 0 {
					r.deleteStatus(context.Background(), statusID)
				}
				return ""
			}

			switch e := ev.(type) {
			case transport.LLMStartEvent:
				if hadTool {
					cancelThinking()
					thinkTimer = time.NewTimer(thinkingDelay)
					thinkCh = thinkTimer.C
				}
				// Start an ephemeral draft for live AI streaming
				draftID = r.nextDraftID()
				draftActive = true
				draftLastText = ""
				_ = r.ch.client.SendRichMessageDraft(ctx, r.chatID, draftID, "html",
					"<tg-thinking>Analyzing your request...</tg-thinking>", true, true)

			case transport.LLMStreamEvent:
				// Stream partial text into the ephemeral draft (deduplicated).
				// Prefer native markdown so tables/lists/code render correctly;
				// fall back to escaped HTML paragraph for short plain text.
				if !draftActive || e.Text == "" || e.Text == draftLastText {
					break
				}
				draftLastText = e.Text
				if rich.IsRichWorthy(e.Text) || len(e.Text) > 200 {
					_ = r.ch.client.SendRichMessageDraft(ctx, r.chatID, draftID, "markdown", e.Text, true, true)
				} else {
					_ = r.ch.client.SendRichMessageDraft(ctx, r.chatID, draftID, "html",
						"<p>"+rich.EscapeHTML(e.Text)+"</p>", true, true)
				}

			case transport.ToolStartEvent:
				hadTool = true
				cancelThinking()
				schedule(buildToolStatus(e, currentPlan))

			case transport.ProgressEvent:
				cancelThinking()
				if e.Tasks != nil {
					currentPlan = e.Tasks
				}
				schedule(transport.AgentStatus{
					Phase:   transport.PhaseWorking,
					Plan:    currentPlan,
					Detail:  e.Status,
					Percent: e.Percent,
				})

						case transport.MidMessageEvent:
				cancelThinking()
				flush()
				_ = r.SendText(ctx, formatMessageWithLevel(e.Text, e.Level))

			case transport.MediaEvent:
				cancelThinking()
				flush()
				if len(e.Data) > 0 {
					fid, err := r.SendPhotoBytesFileID(ctx, e.Filename, e.Data, e.Caption)
					if err != nil {
						log.Warn().Err(err).Msg("telegram: send media photo failed")
					}
					if e.FileIDCh != nil && fid != "" {
						select {
						case e.FileIDCh <- fid:
						default:
						}
					}
				}

			case transport.AskEvent:
				flush()
				if statusID != 0 {
					r.deleteStatus(ctx, statusID)
				}

				if e.Kind == transport.AskPoll {
					if err := r.ch.sendPollAsk(ctx, r.chatID, e); err != nil {
						if e.ReplyCh != nil {
							e.ReplyCh <- "poll error: " + err.Error()
						}
					}
					// Poll answers go directly to e.ReplyCh (agent waits there).
					// Do not block on replyInbox; restore status and keep consuming.
					statusID = restoreStatus()
					lastText = ""
					lastEditTime = time.Time{}
					break
				}

				_ = r.SendAsk(ctx, e.Prompt, e.Kind, e.Options)

				if replyInbox != nil {
					select {
					case resp := <-replyInbox:
						if e.ReplyCh != nil {
							e.ReplyCh <- resp
						}
					case <-ctx.Done():
						if e.ReplyCh != nil {
							close(e.ReplyCh)
						}
						return ""
					}
				} else {
					if e.ReplyCh != nil {
						e.ReplyCh <- "(no interactive input available)"
					}
				}
				statusID = restoreStatus()
				lastText = ""
				lastEditTime = time.Time{}

			case transport.ButtonsEvent:
				flush()
				_ = r.ch.sendAgentButtons(ctx, r.chatID, e.Prompt, e.Buttons)

			case transport.ErrorEvent:
				if ctx.Err() != nil {
					return ""
				}
				if statusID != 0 {
					r.deleteStatus(ctx, statusID)
				}
				// Show error with Continue so the owner can resume after
				// switching models (rate limit) or fixing config.
				_ = r.sendWithContinue(ctx, "Error: "+e.Error)
				return ""

			case transport.DoneEvent:
				if ctx.Err() != nil {
					r.deleteStatus(context.Background(), statusID)
					draftActive = false
					return ""
				}
				draftActive = false
				if e.Text != "" {
					r.editToFinal(context.Background(), statusID, e.Text)
				} else {
					r.deleteStatus(context.Background(), statusID)
				}
				// Offer Continue under the finished reply (new model / more work).
				_ = r.sendContinueHint(context.Background())
				return ""
			}

		case <-flushCh:
			flush()

		case <-thinkCh:
			thinkTimer = nil
			thinkCh = nil
			schedule(transport.AgentStatus{Phase: transport.PhasePlanning, Detail: "Planning next moves", Plan: currentPlan})
		}
	}
}
