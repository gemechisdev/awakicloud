package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gemechischala/awaki/internal/accounts"
	"github.com/gemechischala/awaki/internal/channel"
	"github.com/gemechischala/awaki/internal/core/agent"
	"github.com/gemechischala/awaki/internal/core/chat"
	"github.com/gemechischala/awaki/internal/core/prompt"
	types "github.com/gemechischala/awaki/internal/domain"
	"github.com/gemechischala/awaki/internal/filemgr"
	"github.com/gemechischala/awaki/internal/llm"
	"github.com/gemechischala/awaki/internal/mcp"
	"github.com/gemechischala/awaki/internal/permission"
	"github.com/gemechischala/awaki/internal/project"
	"github.com/gemechischala/awaki/internal/providers"
	"github.com/gemechischala/awaki/internal/scheduler"
	skillpkg "github.com/gemechischala/awaki/internal/skills"
	"github.com/gemechischala/awaki/internal/sshcreds"
	"github.com/gemechischala/awaki/internal/store"
	"github.com/gemechischala/awaki/internal/tasks"
	"github.com/gemechischala/awaki/internal/tools"
	systemtools "github.com/gemechischala/awaki/internal/tools/system"
	"github.com/gemechischala/awaki/internal/transport"
	"github.com/gemechischala/awaki/internal/uikit"

	"github.com/rs/zerolog/log"
)

type activeRun struct {
	cancel     context.CancelFunc
	replyInbox chan string   // unbuffered; used for ask_user responses
	done       chan struct{} // closed when the run actually finishes
	userID     int64         // Telegram user who started the run (0 = internal/unknown)
}

type Engine struct {
	ch        channel.Channel
	agent     *agent.Agent
	store     store.Store
	chats     *chat.Manager
	scheduler *scheduler.Scheduler
	registry  *tools.Registry
	providers *providers.Store
	projects  *project.Manager
	mcp       *mcp.Manager
	tasksMgr  *tasks.Manager
	permStore *permission.Store
	ssh       *sshcreds.Store
	accounts  *accounts.Manager
	ownerID   int64
	ui        uiState
	steer     steerState
	// rebuildAgent recreates the LLM client from the active provider/model pair.
	rebuildAgent func() error
	// rebuildAgentFor optionally rebuilds the LLM client resolving the model
	// for a specific account selection (per-user model support).
	rebuildAgentFor func(selectedModelID string) error
	// projectSyncInterval is the debounced auto-sync tick for active projects.
	projectSyncInterval time.Duration

	mu     sync.Mutex
	active *activeRun

	// llmMu guards the cache of which LLM client is currently built, so we
	// only rebuild it when the sender's model selection (or the provider
	// configuration) actually changed instead of on every message.
	llmMu     sync.Mutex
	llmLoaded bool
	llmKey    string // per-account selection the client was built for ("" = global)
	llmRev    uint64 // providers.Store revision at build time

	// navMu serialises chat/project navigation (new, resume, move, rename,
	// create) so double-taps and concurrent callbacks cannot interleave.
	navMu sync.Mutex
	// lists keeps per-user search/filter/page state of the paged screens.
	lists          listStates
	cloud          cloudCache
	healthSnapshot func() map[string]any

	// File manager (/files): lazily created, see ui_files.go.
	filesOnce sync.Once
	filesMgr  *filemgr.Manager
}

type Params struct {
	Channel   channel.Channel
	Store     store.Store
	Agent     *agent.Agent
	Chats     *chat.Manager
	Scheduler *scheduler.Scheduler
	Registry  *tools.Registry
	Providers *providers.Store
	Projects  *project.Manager
	MCP       *mcp.Manager
	Tasks     *tasks.Manager
	PermStore *permission.Store
	SSH       *sshcreds.Store
	// Accounts is nil in single-owner mode (legacy behavior: only the
	// channel-layer owner id is authorized).
	Accounts *accounts.Manager
	// OwnerID is the deployer's Telegram id, used as fallback authorization
	// when Accounts is nil and as the "owner" account identity.
	OwnerID             int64
	ProjectSyncInterval time.Duration
	RebuildAgent        func() error
	RebuildAgentFor     func(selectedModelID string) error
	HealthSnapshot      func() map[string]any
}

func New(p Params) *Engine {
	eng := &Engine{
		ch:                  p.Channel,
		store:               p.Store,
		agent:               p.Agent,
		chats:               p.Chats,
		scheduler:           p.Scheduler,
		registry:            p.Registry,
		providers:           p.Providers,
		projects:            p.Projects,
		mcp:                 p.MCP,
		ssh:                 p.SSH,
		accounts:            p.Accounts,
		ownerID:             p.OwnerID,
		tasksMgr:            p.Tasks,
		permStore:           p.PermStore,
		rebuildAgent:        p.RebuildAgent,
		rebuildAgentFor:     p.RebuildAgentFor,
		projectSyncInterval: p.ProjectSyncInterval,
		healthSnapshot:      p.HealthSnapshot,
	}

	// Remember which models answered, for the model lists.
	if eng.providers != nil {
		llm.SetObserver(func(p llm.Provider, err error) {
			eng.providers.RecordHealth(p.ID, p.Model, err)
		})
	}

	// Bundled skills get their description from the active model.
	if eng.chats != nil {
		skillpkg.SetDescriber(func(ctx context.Context, system, prompt string) (string, error) {
			return eng.chats.Complete(ctx, system, prompt, 600)
		})
	}

	// Wire dirty tracking: when file tools modify files inside an active
	// project workspace, mark the project dirty so auto-sync picks it up.
	if eng.projects != nil {
		systemtools.OnProjectDirty = func(slug string) {
			eng.projects.MarkDirty(slug)
		}
	}

	ownerReply := p.Channel.OwnerReplier()
	p.Scheduler.SetExecutor(func(ctx context.Context, taskID, command, skill string) (string, error) {
		reply := ownerReply
		// Deliver to the chat that created the schedule, not always the owner.
		if t, ok := eng.scheduler.Get(taskID); ok && t.ChatID != 0 {
			if rf, ok := eng.ch.(interface {
				ReplierFor(chatID int64) transport.Replier
			}); ok {
				reply = rf.ReplierFor(t.ChatID)
			}
		}
		return eng.runScheduledByMode(ctx, reply, taskID, command, skill)
	})

	return eng
}

func (e *Engine) Run(ctx context.Context) error {
	if err := e.scheduler.Start(); err != nil {
		return fmt.Errorf("start scheduler: %w", err)
	}
	defer e.scheduler.Stop()

	// Auto-sync active project zip on a ticker (matches 30s DB snapshot cadence).
	e.startProjectAutoSync(ctx)

	return e.ch.Run(ctx, e.handleMessage)
}

func (e *Engine) Channel() channel.Channel {
	return e.ch
}

// Busy reports whether an agent run is in progress (for health status).
func (e *Engine) Busy() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.active != nil
}

func (e *Engine) handleMessage(ctx context.Context, msg channel.Message) {
	// Route UI screens (keyboards / rich screens) and every reply made
	// further down this call chain to the chat the request came from, not
	// always the owner's private chat. Carried on the context so concurrent
	// chats cannot overwrite each other's target.
	ctx = transport.WithChatTarget(ctx, msg.ChatID)
	// UI callbacks, reply-keyboard labels, and provider wizards
	if msg.Command == nil && e.handleUICallback(ctx, msg) {
		return
	}
	if msg.Command != nil {
		e.handleCommand(ctx, msg)
		return
	}
	// A slash command nobody handled (unregistered, or a wizard word with no
	// wizard open) is ignored — it must never become an agent request or an
	// answer to the agent's question.
	if len(msg.Attachments) == 0 && isUnknownSlashCommand(msg.Text) {
		log.Debug().Str("text", truncRunes(msg.Text, 40)).Msg("ignoring unknown slash command")
		return
	}

	e.mu.Lock()
	run := e.active
	e.mu.Unlock()

	if run != nil {
		// Prefer delivering to ask_user if the agent is waiting for input —
		// but only from the person the agent is asking. Another account's
		// text must never answer someone else's question.
		if e.ownsRun(msg, run) {
			select {
			case run.replyInbox <- msg.Text:
				return
			default:
			}
		}
		// Otherwise offer Stop-now vs Queue (steer). Only the run's owner
		// (or an admin) may be offered "Stop".
		e.offerSteerWhenBusy(ctx, msg, e.mayControlRun(msg, run))
		return
	}

	if msg.Text == "" && len(msg.Attachments) == 0 {
		return
	}

	// Data import package while the import wizard is waiting for a file.
	// Must run before skill-package detection so export ZIPs are not misrouted.
	if e.tryImportAttachment(ctx, msg) {
		return
	}

	// Agent Skill package upload (zip with SKILL.md)
	if e.trySkillPackageMessage(ctx, msg) {
		return
	}

	log.Info().
		Int("text_len", len(msg.Text)).
		Int("attachments", len(msg.Attachments)).
		Msg("engine: incoming message")

	go e.runAgent(ctx, msg)
}

func (e *Engine) handleCommand(ctx context.Context, msg channel.Message) {
	cmd := msg.Command
	switch cmd.Name {
	case channel.CmdAsk:
		cmd.Result.Handled = true
		e.cmdAsk(ctx, msg, cmdRaw(cmd))
	case channel.CmdNewChat:
		cmd.Result.Handled = true
		e.cmdNewChat(ctx, msg, cmdRaw(cmd))
	case channel.CmdStop:
		e.stopAgent(ctx, msg, cmd)
	case channel.CmdHistory, channel.CmdChatsByProject:
		cmd.Result.Handled = true
		e.cmdChats(ctx, msg, cmdRaw(cmd))
	case channel.CmdChat:
		cmd.Result.Handled = true
		e.uiCurrentChat(ctx, msg)
	case channel.CmdMove, channel.CmdChatLink:
		cmd.Result.Handled = true
		e.cmdMove(ctx, msg, cmdRaw(cmd))
	case channel.CmdRename:
		cmd.Result.Handled = true
		e.cmdRename(ctx, msg, cmdRaw(cmd))
	case channel.CmdMemory:
		cmd.Result.Handled = true
		e.cmdMemory(ctx, msg)
		return
	case channel.CmdSoul:
		if soul := e.store.ReadSoul(); soul != "" {
			cmd.Result.Data = map[string]string{"text": "🧬 **Soul:**\n\n" + soul}
		}
	case channel.CmdUser:
		if user := e.store.ReadUser(); user != "" {
			cmd.Result.Data = map[string]string{"text": "👤 **User:**\n\n" + user}
		}
	case channel.CmdStart:
		e.uiHome(ctx, msg)
	case channel.CmdProjects:
		cmd.Result.Handled = true
		e.uiProjects(ctx, msg, 0)
	case channel.CmdProject:
		cmd.Result.Handled = true
		if name := cmdRaw(cmd); name == "" {
			e.uiProjects(ctx, msg, 0)
		} else {
			e.cmdOpenOrCreateProject(ctx, msg, name)
		}
	case channel.CmdProjectUpgrade:
		name := ""
		if cmd.Args != nil {
			name = cmd.Args["raw"]
		}
		e.cmdUpgradeProject(ctx, msg, name)
	case channel.CmdProjectSync:
		e.cmdSyncProject(ctx, msg)
	case channel.CmdFiles:
		cmd.Result.Handled = true
		e.uiFiles(ctx, msg, cmdRaw(cmd))
	case channel.CmdMCP:
		e.cmdMCPList(ctx, msg)
	case channel.CmdMCPAdd:
		e.uiStartAddMCP(ctx, msg)
	case channel.CmdSkills:
		e.cmdSkills(ctx, msg)
	case channel.CmdSkillAdd:
		e.uiStartAddSkill(ctx, msg)
	case channel.CmdPlugin:
		e.cmdPlugin(ctx, msg)
	case channel.CmdHelp:
		cmd.Result.Data = map[string]string{"text": helpCommandText()}
	case channel.CmdHealth:
		cmd.Result.Data = map[string]string{"text": e.healthCommandText()}
	case channel.CmdTasks:
		e.uiTasksBoard(ctx, msg)
		return
	case channel.CmdTaskAdd:
		raw := ""
		if cmd.Args != nil {
			raw = strings.TrimSpace(cmd.Args["raw"])
		}
		e.cmdAddBackgroundTask(ctx, msg, raw)
		return
	case channel.CmdSchedules:
		e.uiSchedulesBoard(ctx, msg)
		return
	case channel.CmdSSH:
		if e.requireOwner(ctx, msg) {
			return
		}
		e.uiSSHBoard(ctx, msg)
		return
	case channel.CmdMode:
		raw := ""
		if cmd.Args != nil {
			raw = strings.TrimSpace(cmd.Args["raw"])
		}
		if raw == "" {
			e.uiModeMenu(ctx, msg)
			return
		}
		e.setPermissionMode(ctx, msg, raw)
		return
	case channel.CmdExport:
		if e.requireOwner(ctx, msg) {
			return
		}
		e.uiExportStart(ctx, msg)
		return
	case channel.CmdExportChat:
		cmd.Result.Handled = true // delivers its own file / keyboard
		e.cmdExportChat(ctx, msg, cmdRaw(cmd))
		return
	case channel.CmdImport:
		if e.requireOwner(ctx, msg) {
			return
		}
		e.uiImportStart(ctx, msg)
		return
	case channel.CmdPlan:
		raw := ""
		if cmd.Args != nil {
			raw = strings.TrimSpace(cmd.Args["raw"])
		}
		if raw == "" {
			cmd.Result.Data = map[string]string{"text": "Usage: /plan <task description>\n\nRuns this turn in read-only plan mode (no file writes / mutating shell).\nExample: /plan How should we structure the payment module?"}
			return
		}
		// Hand off to agent with /plan prefix so runAgent enables PlanMode.
		// Keep sender/chat so per-account model, prompt and reply routing
		// still apply to the hand-off.
		planMsg := msg
		planMsg.Text = "/plan " + raw
		planMsg.Command = nil
		planMsg.EditMessageID = 0
		go e.runAgent(ctx, planMsg)
		return
	case channel.CmdProviders:
		e.uiProvidersList(ctx, msg, 0)
	case channel.CmdModels:
		e.uiAllModels(ctx, msg, 0)
	case channel.CmdProviderAdd, channel.CmdModelAdd:
		e.handleProvidersCommand(ctx, cmd)
	case channel.CmdAccounts:
		e.cmdAccounts(ctx, msg)
		return
	case channel.CmdAccountAdd:
		e.cmdAddAccount(ctx, msg, cmdRaw(cmd))
		return
	case channel.CmdAccountRemove:
		e.cmdAccountRemove(ctx, msg, cmdRaw(cmd))
		return
	}
}

func (e *Engine) providersRev() uint64 {
	if e.providers == nil {
		return 0
	}
	return e.providers.Revision()
}

// reloadLLM always rebuilds the LLM client from the global active pair. Use it
// after a configuration change.
func (e *Engine) reloadLLM() error {
	if e.rebuildAgent == nil {
		return nil
	}
	e.llmMu.Lock()
	defer e.llmMu.Unlock()
	e.llmLoaded = false
	if e.Busy() {
		// Never swap the client under a running turn; the next run notices
		// the cache is invalid and rebuilds before it starts.
		return nil
	}
	if err := e.rebuildAgent(); err != nil {
		return err
	}
	e.llmLoaded, e.llmKey, e.llmRev = true, "", e.providersRev()
	return nil
}

// reloadLLMFor rebuilds the LLM client resolving the model for the given
// per-account selection (falls back to the global default when empty).
// In single-process mode the shared agent picks up the account's model; when
// another account runs concurrently the shared client follows the last
// selection — acceptable on the shared single-session model.
//
// It is a cheap no-op when the client already matches the selection and the
// provider configuration has not changed since it was built, so ordinary
// messages no longer rebuild the client every time.
func (e *Engine) reloadLLMFor(selectedModelID string) error {
	if e.rebuildAgent == nil {
		return nil
	}
	e.llmMu.Lock()
	defer e.llmMu.Unlock()
	if e.llmLoaded && e.llmKey == selectedModelID && e.llmRev == e.providersRev() {
		return nil
	}
	e.llmLoaded = false
	var err error
	if selectedModelID != "" && e.rebuildAgentFor != nil {
		err = e.rebuildAgentFor(selectedModelID)
	} else {
		err = e.rebuildAgent()
	}
	if err != nil {
		return err
	}
	e.llmLoaded, e.llmKey, e.llmRev = true, selectedModelID, e.providersRev()
	return nil
}

// ensureLLMFor makes the shared client match the sender's model selection
// and reports whether a usable model exists for them. A per-account choice
// that no longer exists falls back to the global default.
func (e *Engine) ensureLLMFor(msg channel.Message) error {
	sel := ""
	if a, ok := e.accountOf(msg); ok && e.accounts != nil && a.Role != accounts.RoleOwner {
		sel = e.accounts.SelectedModel(a.UserID)
	}
	if sel != "" && e.providers != nil {
		if _, _, err := e.providers.ActivePairFor(sel); err != nil {
			sel = "" // stale selection (model/provider deleted)
		}
	}
	if err := e.reloadLLMFor(sel); err != nil {
		return err
	}
	if e.providers != nil {
		var err error
		if sel != "" {
			_, _, err = e.providers.ActivePairFor(sel)
		} else {
			_, _, err = e.providers.ActivePair()
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// setActive marks the engine as busy and returns a release function.
// Caller must defer the release.
func (e *Engine) setActive(run *activeRun) func() {
	e.mu.Lock()
	e.active = run
	e.mu.Unlock()
	return func() {
		e.mu.Lock()
		e.active = nil
		e.mu.Unlock()
	}
}

func (e *Engine) runAgent(ctx context.Context, msg channel.Message) {
	reply := msg.Reply

	// Per-account model: make the shared client match the sender's selection
	// (cheap no-op when nothing changed) and make sure a model exists.
	// No model selected yet — guide the user instead of failing mid-run.
	if e.providers != nil {
		if err := e.ensureLLMFor(msg); err != nil {
			_ = reply.SendText(ctx, "No LLM configured yet.\n\n"+
				"1) /provider_add name|protocol|base_url|api_key\n"+
				"2) /model_add provider|model_id|Display Name\n"+
				"3) /models to select\n\n"+
				"Example:\n"+
				"/provider_add OpenRouter|openai_chat_completions|https://openrouter.ai/api/v1|sk-or-v1-...\n"+
				"/model_add OpenRouter|anthropic/claude-sonnet-4.6|Claude\n\n("+err.Error()+")")
			return
		}
	}

	agentCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	run := &activeRun{
		cancel:     cancel,
		replyInbox: make(chan string),
		done:       make(chan struct{}),
		userID:     wizKey(msg),
	}
	releaseActive := e.setActive(run)
	defer func() {
		close(run.done)
		releaseActive()
		e.drainSteerAfterRun(context.WithoutCancel(ctx))
	}()

	bus, recv := transport.NewBus(64)

	ch, err := e.chats.Resolve()
	if err != nil {
		bus.Close()
		log.Error().Err(err).Msg("engine: failed to resolve chat")
		_ = reply.SendText(ctx, "Error: "+err.Error())
		return
	}
	if err := e.bindWorkspaceForChat(ctx, ch.ID, ch.Mode, ch.ProjectSlug); err != nil {
		bus.Close()
		_ = reply.SendText(ctx, "Could not load this chat's project, so nothing was run: "+err.Error())
		return
	}
	e.setPromptForSender(msg)

	agentCtx = transport.WithReplier(agentCtx, reply)

	blocks, cleanup := transport.ProcessAttachments(ch.ID, msg.Text, msg.Attachments)
	defer cleanup()

	planMode := false
	// /plan or "plan:" prefix enables read-only plan mode for this turn.
	if strings.HasPrefix(strings.TrimSpace(msg.Text), "/plan") || strings.HasPrefix(strings.ToLower(strings.TrimSpace(msg.Text)), "plan:") {
		planMode = true
		// Strip the trigger from the first text block so the model sees the real task.
		for i := range blocks {
			if blocks[i].Type == "text" {
				txt := strings.TrimSpace(blocks[i].Text)
				txt = strings.TrimSpace(strings.TrimPrefix(txt, "/plan"))
				if strings.HasPrefix(strings.ToLower(txt), "plan:") {
					txt = strings.TrimSpace(txt[5:])
				}
				blocks[i].Text = strings.TrimSpace(txt)
				break
			}
		}
	}

	permMode := permission.ModeAuto
	if e.permStore != nil {
		permMode = e.permStore.Get(ch.ID)
	}
	// One-shot /plan still wins for this turn.
	effective := permMode
	if planMode {
		effective = permission.ModePlan
	}

	// Generate an AI title for brand-new chats from the first user message,
	// so they never show as "Untitled". Only runs when the chat has no title
	// and hasn't been manually renamed (TitleLocked == false).
	if ch.UserTurns == 0 && ch.Title == "" && !ch.TitleLocked {
		firstMsg := ""
		for _, b := range blocks {
			if b.Type == "text" {
				firstMsg = b.Text
				break
			}
		}
		if firstMsg != "" {
			e.chats.GenerateFirstTitle(agentCtx, ch, firstMsg)
		}
	}

	input := agent.RunInput{
		Messages:       ch.Messages(),
		UserBlocks:     blocks,
		PlanMode:       planMode,
		PermissionMode: effective.String(),
	}
	sink := newAgentSink(agentCtx, ch, bus)

	go func() {
		defer bus.Close()
		if err := e.agent.Run(agentCtx, input, sink); err != nil {
			log.Error().Err(err).Msg("engine: agent run failed")
		}
	}()

	finalText := reply.ConsumeEvents(agentCtx, recv, run.replyInbox)
	if finalText != "" {
		_ = reply.SendText(ctx, finalText)
	}

	e.chats.SummarizeIfNeeded(context.WithoutCancel(ctx), ch)
	e.syncActiveProjectIfDirty(context.WithoutCancel(ctx))
}

// setPromptForSender installs a per-sender instruction override so the agent
// knows who it is serving (multi-account mode). No-op in single-owner mode
// or when the sender is the owner (the base prompt already describes them).
func (e *Engine) setPromptForSender(msg channel.Message) {
	if e.agent == nil {
		return
	}
	if e.accounts == nil || msg.From == nil {
		e.agent.SetInstructionOverride(nil)
		return
	}
	a, ok := e.accounts.Authorize(msg.From.ID)
	if !ok || a.Role == accounts.RoleOwner {
		// The override is installed on the shared agent, so it must be
		// cleared when the owner (or an unknown sender) runs — otherwise the
		// previous account's identity note would leak into this run.
		e.agent.SetInstructionOverride(nil)
		return
	}
	name := a.DisplayName
	if name == "" && a.Username != "" {
		name = "@" + a.Username
	}
	if name == "" {
		name = "user"
	}
	note := "\n\n<current-user>\n" +
		"You are currently serving " + name + " (Telegram user " +
		strconv.FormatInt(a.UserID, 10) + ", role: " + a.RoleLabel() + "), " +
		"not the owner. Address them as " + name + ". The owner's identity, " +
		"preferences and memory files describe the OWNER; this person has " +
		"their own account sharing the same agent, projects and workspace.\n" +
		"</current-user>"
	// Append to whatever the base instructions provider returns.
	e.agent.SetInstructionOverride(func() string { return e.agent.BaseInstructions() + note })
}

// runAgentContinue resumes the active chat from persisted history using the
// currently selected model/provider. Intended for the Continue button shown
// after errors (rate limits) or completed replies when the owner switches
// models mid-task. Protocol-agnostic: the agent injects a normal user turn.
func (e *Engine) runAgentContinue(ctx context.Context, msg channel.Message) {
	reply := msg.Reply
	if reply == nil {
		return
	}

	e.mu.Lock()
	busy := e.active != nil
	e.mu.Unlock()
	if busy {
		_ = reply.SendText(ctx, "Agent is still running. Wait for it to finish or /stop first.")
		return
	}

	// Pick up any model/provider change made after the last error, honoring
	// this sender's own model selection.
	if err := e.ensureLLMFor(msg); err != nil {
		_ = reply.SendText(ctx, "No usable model: "+err.Error()+"\n\nSelect a model with /models, then try Continue again.")
		return
	}

	agentCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	run := &activeRun{
		cancel:     cancel,
		replyInbox: make(chan string),
		done:       make(chan struct{}),
		userID:     wizKey(msg),
	}
	releaseActive := e.setActive(run)
	defer func() {
		close(run.done)
		releaseActive()
		e.drainSteerAfterRun(context.WithoutCancel(ctx))
	}()

	bus, recv := transport.NewBus(64)

	ch, err := e.chats.Resolve()
	if err != nil {
		bus.Close()
		_ = reply.SendText(ctx, "Error: "+err.Error())
		return
	}
	e.setPromptForSender(msg)
	agentCtx = transport.WithReplier(agentCtx, reply)

	permMode := permission.ModeAuto
	if e.permStore != nil {
		permMode = e.permStore.Get(ch.ID)
	}

	if !agent.Resumable(ch.Messages()) {
		bus.Close()
		// Not a protocol-level resume (history ends on a finished assistant
		// reply) — instead of refusing, hand the agent a plain "Continue"
		// user turn so it picks up its own last report and carries on with
		// the logical next step.
		input := agent.RunInput{
			Messages:       ch.Messages(),
			UserBlocks:     []types.ContentBlock{types.TextBlock("Continue")},
			PermissionMode: permMode.String(),
		}
		sink := newAgentSink(agentCtx, ch, bus)
		_ = reply.SendText(ctx, "▶️ Continuing…")
		go func() {
			defer bus.Close()
			if err := e.agent.Run(agentCtx, input, sink); err != nil {
				log.Error().Err(err).Msg("engine: continue run failed")
			}
		}()
		finalText := reply.ConsumeEvents(agentCtx, recv, run.replyInbox)
		if finalText != "" {
			_ = reply.SendText(ctx, finalText)
		}
		e.chats.SummarizeIfNeeded(context.WithoutCancel(ctx), ch)
		e.syncActiveProjectIfDirty(context.WithoutCancel(ctx))
		return
	}
	if err := e.bindWorkspaceForChat(ctx, ch.ID, ch.Mode, ch.ProjectSlug); err != nil {
		bus.Close()
		_ = reply.SendText(ctx, "Could not load this chat's project, so nothing was run: "+err.Error())
		return
	}

	input := agent.RunInput{
		Messages:       ch.Messages(),
		UserBlocks:     nil, // resume the pending request as-is
		Continue:       true,
		PermissionMode: permMode.String(),
	}
	sink := newAgentSink(agentCtx, ch, bus)

	_ = reply.SendText(ctx, "▶️ Resuming…")

	go func() {
		defer bus.Close()
		if err := e.agent.Run(agentCtx, input, sink); err != nil {
			log.Error().Err(err).Msg("engine: continue run failed")
		}
	}()

	finalText := reply.ConsumeEvents(agentCtx, recv, run.replyInbox)
	if finalText != "" {
		_ = reply.SendText(ctx, finalText)
	}

	e.chats.SummarizeIfNeeded(context.WithoutCancel(ctx), ch)
	e.syncActiveProjectIfDirty(context.WithoutCancel(ctx))
}

func (e *Engine) stopAgent(ctx context.Context, msg channel.Message, cmd *channel.Command) {
	e.mu.Lock()
	run := e.active
	e.mu.Unlock()

	if run == nil {
		cmd.Result.Data = map[string]string{"text": "Nothing to cancel."}
		return
	}
	if !e.mayControlRun(msg, run) {
		cmd.Result.Data = map[string]string{"text": "🔒 The agent is working on another account's request. Only that person or an admin can stop it."}
		return
	}

	run.cancel()

	// Wait briefly for the run to actually finish cancelling so we can
	// report "stopped" instead of just "stopping...".
	select {
	case <-run.done:
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
	}
	cmd.Result.Data = map[string]string{"text": "✅ Stopped."}
}

// cmdMemory shows memory files with inline buttons to select/read each one.
func (e *Engine) cmdMemory(ctx context.Context, msg channel.Message) {
	files, err := e.store.ListMemory()
	text := "🧠 Memory\n\n"
	if err != nil || len(files) == 0 {
		text += "Memory is empty."
	} else {
		text += "Select a file to read:\n\n"
		var rows [][]channel.Button
		for _, f := range files {
			text += "• " + f.Name + "\n"
			rows = append(rows, []channel.Button{
				{Text: "📄 " + uikit.Keep(truncateUI(f.Name, 40)), CallbackData: "ui:mem:" + f.Name},
			})
		}
		rows = append(rows, []channel.Button{{Text: "⬅ Home", CallbackData: "ui:home"}})
		e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{Text: text, Rows: rows})
		return
	}
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
		Text: text,
		Rows: [][]channel.Button{{{Text: "⬅ Home", CallbackData: "ui:home"}}},
	})
}

// RunScheduledTask executes a scheduled task in the active chat.
// It runs synchronously and returns the agent's text output.
// If the agent is already busy, it returns an error so the scheduler can
// apply backoff and retry later.
func (e *Engine) RunScheduledTask(ctx context.Context, reply transport.Replier, taskID, command, skill string) (string, error) {
	e.mu.Lock()
	busy := e.active != nil
	e.mu.Unlock()
	if busy {
		return "", scheduler.ErrBusy
	}

	// Scheduled work runs with the global model and no per-sender identity
	// note, whatever account used the agent last.
	_ = e.reloadLLMFor("")
	if e.agent != nil {
		e.agent.SetInstructionOverride(nil)
	}

	agentCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	agentCtx = transport.WithReplier(agentCtx, reply)

	run := &activeRun{cancel: cancel, replyInbox: make(chan string)}
	defer e.setActive(run)()

	bus, recv := transport.NewBus(64)

	ch, err := e.chats.Resolve()
	if err != nil {
		bus.Close()
		return "", fmt.Errorf("resolve chat: %w", err)
	}

	promptText := prompt.ScheduledTaskPrompt(taskID, command, skill)
	blocks := []types.ContentBlock{types.TextBlock(promptText)}

	permMode := permission.ModeAuto
	if e.permStore != nil {
		permMode = e.permStore.Get(ch.ID)
	}

	input := agent.RunInput{
		Messages:       ch.Messages(),
		UserBlocks:     blocks,
		PermissionMode: permMode.String(),
		ExtraSystem:    prompt.ScheduledTaskSystem(),
	}
	sink := newAgentSink(agentCtx, ch, bus)

	var runErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer bus.Close()
		runErr = e.agent.Run(agentCtx, input, sink)
	}()

	// Drain events until the run finishes; the final text is carried explicitly
	// by DoneEvent (not reconstructed from the streaming events).
	var finalText string
	for ev := range recv {
		if d, ok := ev.(transport.DoneEvent); ok {
			finalText = d.Text
		}
	}
	<-done

	if runErr != nil {
		return "", runErr
	}

	if finalText != "" {
		if prompt.LooksLikeReminder(taskID, command) {
			finalText = prompt.FormatReminderMessage(finalText)
		}
		_ = reply.SendText(ctx, finalText)
	} else if prompt.LooksLikeReminder(taskID, command) {
		// Model returned empty — still deliver a card from the stored command.
		finalText = prompt.FormatReminderMessage(command)
		_ = reply.SendText(ctx, finalText)
	}

	return finalText, nil
}

func helpCommandText() string {
	return channel.HelpText()
}

// SetHealthSnapshot wires the HTTP health server snapshot into /health command replies.
func (e *Engine) SetHealthSnapshot(fn func() map[string]any) {
	e.healthSnapshot = fn
}

func (e *Engine) healthCommandText() string {
	var st map[string]any
	if e.healthSnapshot != nil {
		st = e.healthSnapshot()
	} else {
		st = map[string]any{"status": "ok", "service": "awaki", "note": "health snapshot not wired"}
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return "```\n" + err.Error() + "\n```"
	}
	// Fenced JSON so Telegram renders a monospace / copyable block.
	return "```json\n" + string(b) + "\n```"
}

// cmdRaw returns the trimmed free-text argument of a command.
func cmdRaw(cmd *channel.Command) string {
	if cmd == nil || cmd.Args == nil {
		return ""
	}
	return strings.TrimSpace(cmd.Args["raw"])
}
