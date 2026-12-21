package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/gemechischala/awaki/internal/accounts"
	"github.com/gemechischala/awaki/internal/channel"
	"github.com/gemechischala/awaki/internal/channel/telegram"
	"github.com/gemechischala/awaki/internal/config"
	"github.com/gemechischala/awaki/internal/core"
	"github.com/gemechischala/awaki/internal/core/agent"
	"github.com/gemechischala/awaki/internal/core/agent/hook"
	"github.com/gemechischala/awaki/internal/core/chat"
	"github.com/gemechischala/awaki/internal/core/prompt"
	"github.com/gemechischala/awaki/internal/health"
	"github.com/gemechischala/awaki/internal/llm"
	"github.com/gemechischala/awaki/internal/logger"
	"github.com/gemechischala/awaki/internal/mcp"
	"github.com/gemechischala/awaki/internal/permission"
	"github.com/gemechischala/awaki/internal/project"
	"github.com/gemechischala/awaki/internal/providers"
	"github.com/gemechischala/awaki/internal/scheduler"
	"github.com/gemechischala/awaki/internal/sshcreds"
	"github.com/gemechischala/awaki/internal/store"
	"github.com/gemechischala/awaki/internal/store/local"
	sqlstore "github.com/gemechischala/awaki/internal/store/sqlite"
	tgstore "github.com/gemechischala/awaki/internal/store/telegram"
	"github.com/gemechischala/awaki/internal/store/telegram/mtg"
	"github.com/gemechischala/awaki/internal/tasks"
	"github.com/gemechischala/awaki/internal/tools"
	"github.com/gemechischala/awaki/internal/tools/comm"
	"github.com/gemechischala/awaki/internal/tools/identity"
	"github.com/gemechischala/awaki/internal/tools/system"

	"github.com/rs/zerolog/log"
)

var dbSyncer *sqlstore.Syncer

// storageAPI is the Telegram storage transport used by the DB syncer and the
// project blob store. It is the plain HTTP Bot API client unless the MTProto
// transport is enabled, in which case it is an mtg.Hybrid (MTProto for files,
// HTTP for the rest). Set by buildStore, read by buildEngine.
var storageAPI sqlstore.TGAPI

// mtMgr is the process-lifetime MTProto connection manager. Created by
// buildStore when the transport is enabled; shared by storage and the
// channel's large-file bridges. Nil when MTProto is off.
var mtMgr *mtg.Manager

func main() {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	// So git tools can locate managed SSH config ({DataDir}/ssh/config).
	if os.Getenv("AWAKI_DATA_DIR") == "" {
		_ = os.Setenv("AWAKI_DATA_DIR", cfg.DataDir)
	}

	logger.Init(cfg.LogLevel)

	// Keep the agent's own environment (provider keys, bot token) unreadable to the
	// commands it spawns via /proc/<pid>/environ; see system.HardenProcess.
	if err := system.HardenProcess(); err != nil {
		log.Warn().Err(err).Msg("could not mark process non-dumpable; commands may be able to read the agent's environment")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	ch, err := buildChannel(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}

	eng, err := buildEngine(ctx, cfg, ch)
	if err != nil {
		notifyOwnerAndBlock(ch, err)
		return
	}

	// MTProto bridges: when enabled, user-sent files download over MTProto
	// (no 20 MB limit) and >50 MB uploads to the owner ride MTProto too.
	// mtMgr was created and started inside buildStore (shared connection).
	if mtMgr != nil {
		if tg, ok := ch.(interface {
			SetLargeDownload(func(ctx context.Context, fileID string) ([]byte, error))
			SetLargeSend(func(ctx context.Context, chatID int64, filename string, data []byte, caption string) error)
		}); ok {
			tg.SetLargeDownload(func(ctx context.Context, fileID string) ([]byte, error) {
				svc, err := mtMgr.API(ctx)
				if err != nil {
					return nil, err
				}
				return svc.DownloadBotFileID(ctx, fileID)
			})
			tg.SetLargeSend(func(ctx context.Context, chatID int64, filename string, data []byte, caption string) error {
				svc, err := mtMgr.API(ctx)
				if err != nil {
					return err
				}
				return svc.SendDocumentToChat(ctx, chatID, filename, data, caption)
			})
			log.Info().Msg("mtg: channel large-file bridges installed (download + send)")
		}
		// Raise the channel's incoming-file cap to match the storage caps.
		telegram.SetLargeFileLimit(cfg.MTProtoCap)
	}

	// Wire DB syncer's onSuccess callback to also trigger project zip sync,
	// so project and DB stay in step on every cloud snapshot.
	if dbSyncer != nil {
		dbSyncer.SetOnSync(func() {
			go func() {
				sCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				defer cancel()
				eng.SyncActiveProject(sCtx)
			}()
		})
	}

	// HTTP health endpoints for Koyeb / Render / Railway (PORT or AWAKI_HTTP_PORT, default 8000).
	hs := health.New(health.AddrFromEnv(), func() map[string]any {
		return map[string]any{
			"service":       "awaki",
			"transport":     ch.Name(),
			"busy":          eng.Busy(),
			"hooks_enabled": health.HookSecretFromEnv() != "",
		}
	})
	eng.SetHealthSnapshot(hs.Snapshot)
	hs.SetHooks(health.HookCallbacks{
		Secret: health.HookSecretFromEnv(),
		Agent: func(ctx context.Context, text string, plan bool, mode string) (map[string]any, error) {
			return eng.HookAgent(ctx, text, plan, mode)
		},
		Task: func(ctx context.Context, title, prompt string, autoStart bool) (map[string]any, error) {
			return eng.HookTask(ctx, title, prompt, autoStart)
		},
		Schedule: func(ctx context.Context, schedule, command, label string) (map[string]any, error) {
			return eng.HookSchedule(ctx, schedule, command, label)
		},
	})

	if err := hs.Start(ctx); err != nil {
		log.Error().Err(err).Msg("health server failed to bind — platform may kill the instance")
	} else {
		// /health stays 200 for TCP/liveness probes. /ready stays false until
		// Telegram polling is about to start so rolling deploys keep the old
		// instance until this one can take exclusive getUpdates ownership.
		if tg, ok := ch.(interface{ SetOnReady(func()) }); ok {
			tg.SetOnReady(func() {
				hs.SetReady(true)
				log.Info().Msg("health ready; telegram polling starting")
			})
		} else {
			hs.SetReady(true)
		}
		log.Info().Msg("health server up; /ready will flip after telegram poll grace")
	}

	fmt.Printf("Awaki is running [%s]. Health on %s. Configure LLM with /providers if needed. Press Ctrl+C to stop.\n", ch.Name(), health.AddrFromEnv())
	if err := eng.Run(ctx); err != nil && ctx.Err() == nil {
		log.Error().Err(err).Msg("engine run error")
	}
	// Flip ready off first so the platform can start routing to a replacement.
	hs.SetReady(false)
	if dbSyncer != nil {
		dbSyncer.Stop()
	}
	fmt.Println("Shutting down.")
}

func notifyOwnerAndBlock(ch channel.Channel, providerErr error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	reply := ch.OwnerReplier()
	msg := fmt.Sprintf("⚠️ Failed to start:\n\n%v\n\nFix environment variables and restart the container.", providerErr)
	_ = reply.SendText(ctx, msg)

	fmt.Fprintf(os.Stderr, "error: %v\nBlocking to prevent restart loop. Fix env vars and restart manually.\n", providerErr)

	// Keep HTTP health alive so the platform does not restart-loop on TCP checks.
	bg, bgStop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer bgStop()
	hs := health.New(health.AddrFromEnv(), func() map[string]any {
		return map[string]any{"service": "awaki", "error": providerErr.Error()}
	})
	_ = hs.Start(bg)
	hs.SetReady(true)

	<-bg.Done()
}

func buildEngine(ctx context.Context, cfg *config.Config, ch channel.Channel) (*core.Engine, error) {
	st, err := buildStore(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("init store: %w", err)
	}

	llm.SetRateStatePath(filepath.Join(cfg.DataDir, "ratelimits.json"))
	provStore, err := providers.NewStore(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("providers store: %w", err)
	}

	sched := scheduler.New(cfg.DataDir, nil, st.LoadTimezone(), scheduler.Options{
		TaskTimeout:   cfg.Scheduler.TaskTimeout,
		MaxConcurrent: cfg.Scheduler.MaxConcurrent,
	})

	// Providers/schedules live in SQLite (and thus in versioned TG db snapshots).
	if ss, ok := st.(*sqlstore.Store); ok {
		cloud := sqlstore.ConfigCloud{S: ss}
		provStore.SetCloud(cloud)
		sched.SetCloud(cloud)
		log.Info().Msg("providers + schedules backed by sqlite cloud")
	} else if ts, ok := st.(*tgstore.Store); ok {
		provStore.SetCloud(tgstore.ProvidersCloud{S: ts})
		sched.SetCloud(tgstore.SchedulesCloud{S: ts})
		log.Info().Msg("providers + schedules cloud sync enabled (telegram storage)")
	}

	sshStore := sshcreds.New(cfg.DataDir)
	if ss, ok := st.(*sqlstore.Store); ok {
		if err := sshStore.SetPersister(sshDBAdapter{ss}); err != nil {
			log.Warn().Err(err).Msg("ssh: hydrate from db failed")
		} else {
			log.Info().Msg("ssh identities backed by sqlite (survive redeploy)")
		}
	} else {
		_ = sshStore.RebuildConfig()
	}
	// Re-render so older deployments pick up the host-key policy, then trust the
	// hosts of the ssh configs up front (see internal/sshcreds/hostkeys.go).
	_ = sshStore.RebuildConfig()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		added, failed := sshStore.EnsureHostKeys(ctx)
		if len(added) > 0 {
			log.Info().Strs("hosts", added).Msg("ssh: host keys added to known_hosts")
		}
		if len(failed) > 0 {
			log.Warn().Strs("hosts", failed).Msg("ssh: could not pre-fetch host keys (offline or ssh-keyscan missing); they are trusted on first use instead")
		}
	}()

	// Background task board (todo-style, in-process, max 1 concurrent on free tier).
	taskMgr := tasks.NewManager(1)
	if ss, ok := st.(*sqlstore.Store); ok {
		taskMgr.SetPersister(sqlstore.TasksPersister{S: ss})
		taskMgr.Load()
	}
	taskMgr.SetNotify(func(t tasks.Task) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		msg := tasks.FormatBoard([]tasks.Task{t})
		if t.Status == tasks.StatusCompleted && t.Output != "" {
			msg = t.Status.Emoji() + " Task `" + t.ID + "` done: **" + t.Title + "**\n\n" + t.Output
			if len(msg) > 3500 {
				msg = msg[:3500] + "…"
			}
		} else if t.Status == tasks.StatusFailed {
			msg = t.Status.Emoji() + " Task `" + t.ID + "` failed: **" + t.Title + "**"
			if t.Error != "" {
				msg += "\n\n" + t.Error
			}
		}
		_ = ch.OwnerReplier().SendText(ctx, msg)
	})
	taskMgr.SetProgressNotify(func(t tasks.Task) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var msg string
		switch t.Status {
		case tasks.StatusRunning:
			msg = "🔄 Task `" + t.ID + "` **" + t.Title + "**"
			if t.Percent != nil {
				msg += fmt.Sprintf(" · %d%%", *t.Percent)
			}
			msg += "\n"
			if t.LastProgress != "" {
				msg += "→ " + t.LastProgress
			} else {
				msg += "→ started"
			}
		case tasks.StatusPending:
			msg = "⬜ Task `" + t.ID + "` queued: **" + t.Title + "**"
		default:
			msg = tasks.FormatBoard([]tasks.Task{t})
		}
		if len(msg) > 1500 {
			msg = msg[:1500] + "…"
		}
		_ = ch.OwnerReplier().SendText(ctx, msg)
	})

	extra := append(comm.ChannelTools(),
		system.ScheduleTools(sched)...,
	)
	extra = append(extra, system.SSHTools(sshStore)...)
	extra = append(extra, system.ImageGenTools(provStore)...)
	extra = append(extra, tasks.Tools(taskMgr)...)
	extra = append(extra, identity.IdentityTools(st, sched.SetLocation)...)

	// LLM is optional at startup — owner configures via Telegram /provider_add.
	var client llm.LLM = llm.Unconfigured{}
	labelRef := "not configured"
	if llmProv, err := resolveLLMProvider(cfg, provStore); err == nil {
		c := llm.NewClient(*llmProv, nil)
		client = c
		labelRef = llmProv.Label
		log.Info().Str("model", llmProv.Label).Msg("LLM ready")
	} else {
		log.Warn().Err(err).Msg("LLM not configured yet — bot will accept /providers commands")
	}

	chatMgr := chat.NewManager(st, client)

	reg := tools.NewRegistry(st, chatMgr.SearchRelevant, extra...)
	if c, ok := client.(*llm.Client); ok {
		c.SetTools(reg.Definitions())
	}

	transportName := ch.Name()
	instructions := func() string {
		skills, _ := st.LoadSkills()
		label := labelRef
		if m, p, err := provStore.ActivePair(); err == nil {
			label = p.Name + " / " + m.DisplayName
		}
		base := prompt.SystemPrompt(prompt.PromptContext{
			TransportName: transportName,
			ModelLabel:    label,
			Soul:          st.ReadSoul(),
			User:          st.ReadUser(),
			SkillsBlock:   store.FormatSkillsForPrompt(skills),
			Timezone:      st.LoadTimezone(),
		})
		if sshStore != nil {
			if block := sshStore.PromptBlock(); block != "" {
				base = base + "\n\n" + block
			}
		}
		return base
	}

	ag := agent.New(client, instructions, reg)
	ag.AddBeforeHook(hook.NewCompaction().BeforeHook())
	taskMgr.SetExecutor(func(ctx context.Context, task tasks.Task) (string, error) {
		return ag.RunBackground(ctx, task.Prompt)
	})

	rebuild := func() error {
		lp, err := resolveLLMProvider(cfg, provStore)
		if err != nil {
			return err
		}
		labelRef = lp.Label
		c := llm.NewClient(*lp, nil)
		c.SetTools(reg.Definitions())
		ag.SetClient(c)
		chatMgr.SetLLM(c)
		log.Info().Str("model", lp.Label).Msg("LLM reloaded")
		return nil
	}

	// rebuildFor resolves the LLM pair honoring a per-account model selection.
	rebuildFor := func(selectedModelID string) error {
		if selectedModelID == "" {
			return rebuild()
		}
		m, p, err := provStore.ActivePairFor(selectedModelID)
		if err != nil {
			return rebuild() // fall back to global default
		}
		lp, err := providers.ToLLMProvider(p, m, cfg.LLM.Timeout)
		if err != nil {
			return rebuild()
		}
		labelRef = lp.Label
		c := llm.NewClient(*lp, nil)
		c.SetTools(reg.Definitions())
		ag.SetClient(c)
		chatMgr.SetLLM(c)
		log.Info().Str("model", lp.Label).Msg("LLM reloaded for account selection")
		return nil
	}

	// Project workspaces: zip binaries on Telegram, pointers in SQLite.
	var blobs project.BlobStore = project.NewLocalBlobStore(filepath.Join(cfg.DataDir, "project-archives"))
	if ss, ok := st.(*sqlstore.Store); ok && cfg.Telegram.StorageID != 0 && cfg.Telegram.Token != "" && storageAPI != nil {
		blobs = &project.MultiBlobStore{
			Primary: project.NewLocalBlobStore(filepath.Join(cfg.DataDir, "project-archives")),
			Secondary: &sqlstore.ProjectBlobStore{
				Store:  ss,
				API:    storageAPI,
				ChatID: cfg.Telegram.StorageID,
			},
		}
	} else if ts, ok := st.(*tgstore.Store); ok {
		blobs = &project.MultiBlobStore{
			Primary:   project.NewLocalBlobStore(filepath.Join(cfg.DataDir, "project-archives")),
			Secondary: tgstore.NewProjectBlob(ts),
		}
	}
	projMgr := project.NewManager(cfg.DataDir, blobs)

	mcpMgr := mcp.NewManager(cfg.DataDir)
	if ss, ok := st.(*sqlstore.Store); ok {
		mcpMgr.Store().SetCloud(sqlstore.MCPCloud{S: ss})
		log.Info().Msg("mcp backed by sqlite cloud")
	} else if ts, ok := st.(*tgstore.Store); ok {
		mcpMgr.Store().SetCloud(tgstore.MCPCloud{S: ts})
		log.Info().Msg("mcp cloud sync enabled (telegram storage)")
	}
	reloadMCPTools := func() {
		reg.UnregisterPrefix("mcp__")
		for _, t := range mcp.BridgeToolsWithinBudget(mcpMgr) {
			reg.Register(t)
		}
		// Keep management tools registered
		for _, t := range mcp.AgentTools(mcpMgr) {
			reg.Register(t)
		}
		if c, ok := client.(*llm.Client); ok {
			c.SetTools(reg.Definitions())
		}
		log.Info().Int("tools", len(reg.Names())).Msg("mcp: tools hot-reloaded")
	}
	mcpMgr.SetOnToolsChanged(reloadMCPTools)
	for _, t := range mcp.AgentTools(mcpMgr) {
		reg.Register(t)
	}
	mcpMgr.ConnectAll(ctx) // triggers first hot-reload via callback

	// Agent can promote the current chat → durable project (same as /upgrade).
	for _, t := range system.ProjectTools(projMgr, chatMgr.Resolve) {
		reg.Register(t)
	}
	if c, ok := client.(*llm.Client); ok {
		c.SetTools(reg.Definitions())
	}

	permStore := permission.NewStore(cfg.DataDir)

	// Accounts: who may talk to the bot (owner/admin/user). Seeded from
	// TELEGRAM_OWNER_ID so the deployer is always authorized.
	var acctMgr *accounts.Manager
	if ss, ok := st.(*sqlstore.Store); ok {
		if m, err := accounts.NewManager(ss.AccountsPersister()); err == nil {
			acctMgr = m
		} else {
			log.Warn().Err(err).Msg("accounts manager init failed; single-owner mode")
		}
	}
	if acctMgr != nil {
		if err := acctMgr.SeedOwner(cfg.Telegram.OwnerID); err != nil {
			log.Warn().Err(err).Msg("accounts owner seed failed")
		}
		// Multi-account gate + unauthorized notice. Developer contact = owner.
		if tg, ok := ch.(*telegram.Channel); ok {
			tg.SetAuthorizer(
				func(userID int64) bool {
					_, ok := acctMgr.Authorize(userID)
					return ok
				},
				cfg.Telegram.OwnerID,
				func(userID int64, username, displayName string) {
					if _, claimed := acctMgr.ClaimByUsername(userID, username, displayName); claimed {
						log.Info().Int64("user", userID).Str("username", username).Msg("accounts: pending @username account claimed")
					}
				},
			)
		}
		log.Info().Int("accounts", len(acctMgr.List())).Msg("multi-account mode enabled")
	}
	return core.New(core.Params{
		Channel:             ch,
		Store:               st,
		Agent:               ag,
		Chats:               chatMgr,
		Scheduler:           sched,
		Registry:            reg,
		Providers:           provStore,
		Projects:            projMgr,
		MCP:                 mcpMgr,
		Tasks:               taskMgr,
		PermStore:           permStore,
		SSH:                 sshStore,
		Accounts:            acctMgr,
		OwnerID:             cfg.Telegram.OwnerID,
		ProjectSyncInterval: cfg.Project.SyncInterval,
		RebuildAgent:        rebuild,
		RebuildAgentFor:     rebuildFor,
	}), nil
}

// resolveLLMProvider uses the Awaki-style providers store when configured.
// Env-based resolve is only a bootstrap fallback when providers.json is empty.
func resolveLLMProvider(cfg *config.Config, ps *providers.Store) (*llm.Provider, error) {
	if m, p, err := ps.ActivePair(); err == nil {
		return providers.ToLLMProvider(p, m, cfg.LLM.Timeout)
	}
	// Bootstrap from env (optional) — still requires explicit base URL for custom
	if cfg.LLM.Provider != "" && cfg.LLM.Model != "" {
		lp, err := resolveProvider(cfg)
		if err != nil {
			return nil, fmt.Errorf("%v\n\nOr configure via Telegram: /providers", err)
		}
		lp.Timeout = cfg.LLM.Timeout
		return lp, nil
	}
	return nil, fmt.Errorf("no LLM configured. Add a provider in Telegram:\n/provider_add name|protocol|base_url|api_key\n/model_add provider|model_id|Display Name\n\nProtocols: openai_chat_completions, anthropic_messages, google_gemini, openai_responses")
}

func resolveProvider(cfg *config.Config) (*llm.Provider, error) {
	if cfg.LLM.Provider == "" {
		return nil, fmt.Errorf("AWAKI_PROVIDER is required — set to anthropic, openai, gemini, openrouter, or custom")
	}
	if cfg.LLM.Model == "" {
		return nil, fmt.Errorf("AWAKI_MODEL is required — e.g. claude-sonnet-4-6, gpt-4o, gemini-2.5-flash, or an OpenRouter slug")
	}
	return llm.ResolveProvider(cfg.LLM.Model, cfg.LLM.Provider)
}

// buildStore picks the storage backend.
//
// Two backends exist, and they are not interchangeable. *sqlstore.Store is
// backed by awaki.db and implements the Config/Blob/MCP cloud interfaces, so
// providers, schedules, project archives and MCP servers inherit the durability
// of the versioned Telegram snapshots. *tgstore.UserStore is a Telegrive-style
// MTProto cache: it satisfies store.Store for chats, memory and skills, but it
// implements none of those cloud interfaces and no syncer is wired to it.
//
// Because the selection used to be silent, that difference was invisible. Under
// MTProto every cloud branch below the call was skipped, which meant providers,
// schedules, project archives and MCP servers lived only on local disk — and
// /data is not a persistent volume, so each restart discarded all of them while
// the agent reported success at every step. The only evidence was four missing
// "backed by sqlite cloud" log lines.
//
// So: fail loudly rather than run in a configuration that silently drops durable
// state. The error names the way out.
func buildStore(ctx context.Context, cfg *config.Config) (store.Store, error) {
	// Telegrive-style user account (MTProto), kept for deployments that have no
	// bot token and accept that only chats/memory/skills persist to the channel.
	if cfg.Telegram.APIID != 0 && cfg.Telegram.APIHash != "" && cfg.Telegram.Phone != "" {
		if cfg.Telegram.Token == "" || cfg.Telegram.StorageID == 0 {
			return nil, fmt.Errorf(
				"refusing to start with Telegrive-style MTProto storage alone: it has no durable home for " +
					"providers, schedules, project archives or MCP servers, and /data is not persistent, so a " +
					"restart would discard them.\n" +
					"  To keep them: set AWAKI_TELEGRAM_TOKEN and AWAKI_TELEGRAM_STORAGE_ID as well, and the bot " +
					"path below takes over (recommended).\n" +
					"  To proceed anyway with local-only config, unset AWAKI_TELEGRAM_API_ID / AWAKI_TELEGRAM_API_HASH " +
					"/ AWAKI_TELEGRAM_PHONE and set AWAKI_STORAGE_BACKEND=local to acknowledge the loss.")
		}
		session := cfg.Telegram.SessionPath
		if session == "" {
			session = filepath.Join(cfg.DataDir, "telegram.session")
		}
		codeFile := cfg.Telegram.CodeFile
		if codeFile == "" {
			codeFile = filepath.Join(cfg.DataDir, "login_code.txt")
		}
		log.Info().Str("phone", cfg.Telegram.Phone).Msg("starting Telegrive-style user storage")
		return tgstore.StartUserStore(ctx, tgstore.UserConfig{
			APIID:        cfg.Telegram.APIID,
			APIHash:      cfg.Telegram.APIHash,
			Phone:        cfg.Telegram.Phone,
			Password:     cfg.Telegram.Password,
			SessionPath:  session,
			CodeFile:     codeFile,
			CacheDir:     cfg.DataDir,
			ChannelTitle: cfg.Telegram.ChannelTitle,
		})
	}

	if cfg.StorageBackend == "local" {
		log.Warn().Msg("AWAKI_STORAGE_BACKEND=local: providers, schedules, project archives and MCP servers are local-only and will be lost on restart")
	}
	dbPath := filepath.Join(cfg.DataDir, "awaki.db")

	// Bot storage chat: SQLite is source of truth; Telegram holds versioned DB snapshots.
	// Startup order:
	//   1) usable local awaki.db → open it
	//   2) else restore previous version from Telegram (pinned manifest / db)
	//   3) else create a fresh database (first install)
	if cfg.Telegram.StorageID != 0 && cfg.Telegram.Token != "" {
		var err error
		if cfg.Telegram.MTProtoEnabled {
			log.Info().Msg("mtg: MTProto bot transport enabled (AWAKI_TG_TRANSPORT=mtproto)")
			if cfg.Telegram.APIID == 0 || cfg.Telegram.APIHash == "" {
				return nil, fmt.Errorf("MTProto transport enabled but AWAKI_TG_API_ID and AWAKI_TG_API_HASH are not set (https://my.telegram.org — free, no login)")
			}
			// Raise the 19 MB Bot API caps to the MTProto cap (default 200 MB,
			// override with AWAKI_MT_PROTO_CAP_MB).
			sqlstore.SetSnapshotLimits(int(cfg.MTProtoCap))
			project.SetArchiveLimit(int(cfg.MTProtoCap))
			log.Info().Int64("cap_mb", cfg.MTProtoCap>>20).Msg("mtg: storage size caps raised for MTProto transport")

			// Start the process-lifetime MTProto connection now so it is warm
			// by the time the first download happens. Non-blocking. Shared
			// with the channel's large-file bridges (set as mtMgr).
			mtMgr = mtg.NewManager(cfg.Telegram.Token, cfg.Telegram.APIID, cfg.Telegram.APIHash,
				filepath.Join(cfg.DataDir, "mtg.session"))
			mtMgr.Start(ctx)
		}
		var api sqlstore.TGAPI
		api, err = tgstore.NewDBSyncAPI(cfg.Telegram.Token)
		if err != nil {
			return nil, fmt.Errorf("telegram db sync api: %w", err)
		}
		// Route file bytes through the hybrid: MTProto-minted tokens ride
		// MTProto (no 20 MB limit), legacy Bot API file_ids stay on HTTP.
		if mtMgr != nil {
			storageAPI = mtg.NewHybrid(api, mtMgr)
		} else {
			storageAPI = api
		}

		if sqlstore.LocalDBUsable(dbPath) {
			log.Info().Str("path", dbPath).Msg("sqlite: using existing local database")
		} else {
			if sqlstore.LocalDBUsable(dbPath) == false && fileExists(dbPath) {
				// Corrupt / empty local file — move aside before restore.
				_ = os.Rename(dbPath, dbPath+".broken-"+fmt.Sprint(time.Now().Unix()))
				log.Warn().Msg("sqlite: local db unusable; moved aside, will try telegram")
			}
			bctx, cancel := context.WithTimeout(ctx, 90*time.Second)
			ok, berr := sqlstore.BootstrapFromTelegram(bctx, storageAPI, cfg.Telegram.StorageID, dbPath)
			cancel()
			if ok {
				log.Info().Msg("sqlite: restored previous version from telegram cloud")
			} else {
				if berr != nil && !sqlstore.IsNoSnapshot(berr) {
					// A snapshot EXISTS but could not be restored (network error,
					// download limit, corruption...). Starting empty here would
					// upload a new database and re-pin the manifest over the real
					// backup, so refuse unless the operator explicitly accepts that.
					if os.Getenv("AWAKI_ALLOW_FRESH_DB") != "1" {
						return nil, fmt.Errorf("sqlite: a database snapshot exists in the storage chat but restoring it failed: %w — refusing to start with an empty database (it would overwrite the pinned backup). Fix the cause and restart, or set AWAKI_ALLOW_FRESH_DB=1 to start empty on purpose", berr)
					}
					log.Error().Err(berr).Msg("sqlite: telegram restore failed; AWAKI_ALLOW_FRESH_DB=1 set, starting with an EMPTY database")
				} else if berr != nil {
					log.Info().Err(berr).Msg("sqlite: no previous version on telegram; fresh database")
				} else {
					log.Info().Msg("sqlite: no previous version on telegram; fresh database")
				}
			}
		}

		st, err := sqlstore.Open(cfg.DataDir)
		if err != nil {
			return nil, err
		}
		// Import legacy files only when DB still has no identity/config content.
		st.MigrateFromDir(cfg.DataDir)
		dbSyncer = sqlstore.NewSyncer(st, storageAPI, cfg.Telegram.StorageID, 30*time.Second)
		// Continue the version history instead of restarting at v1.
		sctx, scancel := context.WithTimeout(ctx, 20*time.Second)
		dbSyncer.SeedFromTelegram(sctx)
		scancel()
		dbSyncer.Start()
		log.Info().Msg("sqlite + telegram versioned db sync enabled (debounce 30s)")
		return st, nil
	}

	// Local-only: still prefer existing sqlite, else create fresh, else fs fallback.
	if sqlstore.LocalDBUsable(dbPath) {
		log.Info().Str("path", dbPath).Msg("sqlite: using existing local database")
	} else {
		log.Info().Msg("sqlite: no local db; creating fresh")
	}
	st, err := sqlstore.Open(cfg.DataDir)
	if err != nil {
		log.Warn().Err(err).Msg("sqlite open failed; falling back to filesystem store")
		return local.New(cfg.DataDir)
	}
	st.MigrateFromDir(cfg.DataDir)
	return st, nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func buildChannel(cfg *config.Config) (channel.Channel, error) {
	switch cfg.Transport {
	case "telegram":
		if cfg.Telegram.Token == "" {
			return nil, fmt.Errorf("TELEGRAM_BOT_TOKEN is required for telegram transport")
		}
		if cfg.Telegram.OwnerID == 0 {
			return nil, fmt.Errorf("TELEGRAM_OWNER_ID is required for telegram transport")
		}
		return telegram.New(cfg.Telegram.Token, cfg.Telegram.OwnerID)
	default:
		return nil, fmt.Errorf("unknown transport: %s", cfg.Transport)
	}
}

// sshDBAdapter bridges sqlstore.Store to sshcreds.Persister.
type sshDBAdapter struct{ s *sqlstore.Store }

func (a sshDBAdapter) ListSSHIdentities() ([]sshcreds.DurableRow, error) {
	rows, err := a.s.ListSSHIdentities()
	if err != nil {
		return nil, err
	}
	out := make([]sshcreds.DurableRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, sshcreds.DurableRow{
			ID: r.ID, Host: r.Host, HostName: r.HostName, User: r.User,
			PrivateKey: r.PrivateKey, PublicKey: r.PublicKey,
			GitName: r.GitName, GitEmail: r.GitEmail, GitHubUser: r.GitHubUser,
			CreatedAt: r.CreatedAt,
		})
	}
	return out, nil
}

func (a sshDBAdapter) UpsertSSHIdentity(r sshcreds.DurableRow) error {
	return a.s.UpsertSSHIdentity(sqlstore.SSHIdentityRow{
		ID: r.ID, Host: r.Host, HostName: r.HostName, User: r.User,
		PrivateKey: r.PrivateKey, PublicKey: r.PublicKey,
		GitName: r.GitName, GitEmail: r.GitEmail, GitHubUser: r.GitHubUser,
		CreatedAt: r.CreatedAt,
	})
}

func (a sshDBAdapter) DeleteSSHIdentity(id string) error {
	return a.s.DeleteSSHIdentity(id)
}
