package llm

import (
	"context"
	"time"

	types "github.com/gemechischala/awaki/internal/domain"
	anthpkg "github.com/gemechischala/awaki/internal/llm/anthropic"
	geminipkg "github.com/gemechischala/awaki/internal/llm/gemini"
	oaipkg "github.com/gemechischala/awaki/internal/llm/openai"
)

type (
	Message      = types.Message
	Response     = types.Response
	ToolDef      = types.ToolDef
	ContentBlock = types.ContentBlock
)

type Adapter interface {
	Call(ctx context.Context, model string, systemPrompt string,
		messages []types.Message, tools []types.ToolDef, maxTokens int,
	) (*types.Response, error)
}

type LLM interface {
	Call(ctx context.Context, messages []Message, opts CallOptions) (*Response, error)
	ModelID() string
	ModelLabel() string
	ContextWindow() int
	InputPricePerM() float64
	OutputPricePerM() float64
	SupportsContinuation() bool
}

type CallOptions struct {
	System       string
	SystemAppend string
	Memory       string
	NoTools      bool
	ExtraTools   []ToolDef
	MaxTokens    int
	// PreviousID anchors server-side history (Gemini interaction / OpenAI response id).
	PreviousID string
	// Stateless forces full-history mode even when the adapter supports continuation.
	Stateless bool
	// Optional calls (titles, summaries) are skipped rather than rate-limit queued.
	Optional bool
}

type Client struct {
	adapter  Adapter
	model    string
	tools    []ToolDef
	provider Provider
	timeout  time.Duration
}

func NewClient(p Provider, toolDefs []ToolDef) *Client {
	var adapter Adapter
	switch p.Format {
	case "openai_responses":
		adapter = oaipkg.NewResponsesAdapter(p.BaseURL, p.APIKey)
	case "openai":
		adapter = oaipkg.NewAdapter(p.BaseURL, p.APIKey, p.SupportsVision)
	case "gemini":
		adapter = geminipkg.NewAdapter(p.BaseURL, p.APIKey)
	default: // anthropic — no server-side conversation id; full history each call
		adapter = anthpkg.NewAdapter(p.APIKey, p.BaseURL)
	}

	return &Client{
		adapter:  adapter,
		model:    p.Model,
		tools:    toolDefs,
		provider: p,
		timeout:  p.Timeout,
	}
}

// callCtx wraps the parent context with the per-call timeout when configured.
func (c *Client) callCtx(parent context.Context) (context.Context, context.CancelFunc) {
	if c.timeout > 0 {
		return context.WithTimeout(parent, c.timeout)
	}
	return parent, func() {}
}

func (c *Client) SetTools(defs []ToolDef) {
	c.tools = defs
}

func (c *Client) Tools() []ToolDef {
	return c.tools
}

func (c *Client) ModelID() string {
	return c.model
}

func (c *Client) ModelLabel() string {
	return c.provider.Label
}

func (c *Client) ContextWindow() int {
	return c.provider.ContextWindow
}

func (c *Client) InputPricePerM() float64 {
	return c.provider.InputPricePerM
}

func (c *Client) OutputPricePerM() float64 {
	return c.provider.OutputPricePerM
}

func (c *Client) Call(ctx context.Context, messages []Message, opts CallOptions) (*Response, error) {
	sys := opts.System
	if opts.SystemAppend != "" {
		sys += "\n\n" + opts.SystemAppend
	}
	if opts.Memory != "" {
		sys += "\n\n## Current Memory\n" + opts.Memory
	}

	var tools []ToolDef
	if !opts.NoTools {
		tools = c.tools
		if len(opts.ExtraTools) > 0 {
			tools = append(append([]ToolDef{}, c.tools...), opts.ExtraTools...)
		}
	}

	maxTokens := opts.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 8192
	}

	rates, _ := ParseRates(c.provider.RateLimit)
	send := func() (*Response, error) {
		// Wait on the parent context so pauses don't eat the call timeout.
		if err := waitSlot(ctx, c.provider.RateKey, rates, opts.Optional); err != nil {
			return nil, err
		}
		callCtx, cancel := c.callCtx(ctx)
		defer cancel()
		if ContinuationEnabled() && !opts.Stateless {
			if cont, ok := c.adapter.(Continuer); ok && cont.SupportsContinuation() {
				resp, err := cont.CallContinue(callCtx, c.model, sys, opts.PreviousID, messages, tools, maxTokens)
				// Fall back to full history, except on 429 (handled below).
				if err == nil || (len(rates) > 0 && isRateLimited(err)) {
					return resp, err
				}
			}
		}
		return c.adapter.Call(callCtx, c.model, sys, messages, tools, maxTokens)
	}

	resp, err := send()
	// The provider can still say 429 (usage elsewhere): wait a window and resend.
	for try := 0; try < 3 && len(rates) > 0 && !opts.Optional && isRateLimited(err) && ctx.Err() == nil; try++ {
		window := rates[0].Window
		for _, r := range rates {
			window = min(window, r.Window)
		}
		if perr := pause(ctx, window); perr != nil {
			return nil, perr
		}
		resp, err = send()
	}
	return resp, err
}

func (c *Client) SupportsContinuation() bool {
	if !ContinuationEnabled() {
		return false
	}
	cont, ok := c.adapter.(Continuer)
	return ok && cont.SupportsContinuation()
}
