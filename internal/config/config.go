package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

type TelegramConfig struct {
	Token   string
	OwnerID int64

	// Optional bot-mode storage channel (when not using user-account MTProto).
	StorageID int64

	// User-account storage (Telegrive-style MTProto).
	APIID        int
	APIHash      string
	Phone        string
	Password     string
	SessionPath  string
	CodeFile     string
	ChannelTitle string

	// MTProto bot transport (no user account; auth via bot token + app identity).
	MTProtoEnabled bool
}

type LLMConfig struct {
	Model     string // optional bootstrap; prefer Telegram /providers
	Provider  string
	BaseURL   string
	APIKey    string
	MaxTokens int
	Timeout   time.Duration
}

type SchedulerConfig struct {
	TaskTimeout   time.Duration
	MaxConcurrent int
}

type ProjectConfig struct {
	SyncInterval time.Duration
}

type Config struct {
	Transport string
	DataDir   string
	WorkDir   string
	LogLevel  string

	// StorageBackend is an explicit acknowledgement of a backend that cannot
	// offer durable state. Empty means "not acknowledged" — see buildStore.
	StorageBackend string

	// MTProtoCap is the per-file cap for the MTProto transport. The cloud Bot
	// API caps bot downloads at 20 MB; MTProto does not, so when enabled the
	// SQLite syncer and project archiver may use up to this size.
	MTProtoCap int64

	Telegram  TelegramConfig
	LLM       LLMConfig
	Scheduler SchedulerConfig
	Project   ProjectConfig
}

func env(key string) string {
	return os.Getenv(key)
}

func envDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func Load() (*Config, error) {
	loadDotEnv()

	cfg := &Config{
		Transport: envDefault("AWAKI_TRANSPORT", "telegram"),
		DataDir:   env("AWAKI_DATA_DIR"),
		WorkDir:   env("AWAKI_WORK_DIR"),
		LogLevel:  envDefault("LOG_LEVEL", "info"),

		StorageBackend: env("AWAKI_STORAGE_BACKEND"),

		Telegram: TelegramConfig{
			Token:        env("TELEGRAM_BOT_TOKEN"),
			APIHash:      env("AWAKI_TG_API_HASH"),
			Phone:        env("AWAKI_TG_PHONE"),
			Password:     env("AWAKI_TG_PASSWORD"),
			SessionPath:  env("AWAKI_TG_SESSION"),
			CodeFile:     env("AWAKI_TG_CODE_FILE"),
			ChannelTitle: envDefault("AWAKI_TG_CHANNEL", "Awaki"),
		},
		LLM: LLMConfig{
			Model:     env("AWAKI_MODEL"),
			Provider:  env("AWAKI_PROVIDER"),
			BaseURL:   env("AWAKI_BASE_URL"),
			APIKey:    env("AWAKI_API_KEY"),
			MaxTokens: 4096,
		},
		Scheduler: SchedulerConfig{
			TaskTimeout:   5 * time.Minute,
			MaxConcurrent: 2,
		},
		Project: ProjectConfig{
			SyncInterval: 30 * time.Second,
		},
	}

	if cfg.DataDir == "" {
		home, _ := os.UserHomeDir()
		cfg.DataDir = filepath.Join(home, ".awaki")
	}
	if cfg.WorkDir == "" {
		cfg.WorkDir = filepath.Join(cfg.DataDir, "work")
	}

	if s := env("TELEGRAM_OWNER_ID"); s != "" {
		id, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid TELEGRAM_OWNER_ID: %w", err)
		}
		cfg.Telegram.OwnerID = id
	}

	if s := env("AWAKI_STORAGE_CHAT_ID"); s != "" {
		id, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid AWAKI_STORAGE_CHAT_ID: %w", err)
		}
		cfg.Telegram.StorageID = id
	}

	if s := env("AWAKI_TG_API_ID"); s != "" {
		if id, err := strconv.Atoi(s); err == nil {
			cfg.Telegram.APIID = id
		}
	}

	// AWAKI_TG_TRANSPORT=mtproto enables the MTProto bot transport (no user
	// account). Requires AWAKI_TG_API_ID + AWAKI_TG_API_HASH + TELEGRAM_BOT_TOKEN.
	if env("AWAKI_TG_TRANSPORT") == "mtproto" {
		cfg.Telegram.MTProtoEnabled = true
	}

	if s := env("AWAKI_MAX_TOKENS"); s != "" {
		if v, err := strconv.Atoi(s); err == nil && v > 0 {
			cfg.LLM.MaxTokens = v
		}
	}

	if s := env("AWAKI_LLM_TIMEOUT"); s != "" {
		if d, err := time.ParseDuration(s); err == nil && d > 0 {
			cfg.LLM.Timeout = d
		}
	}
	if cfg.LLM.Timeout <= 0 {
		cfg.LLM.Timeout = 3 * time.Minute
	}

	// MTProto per-file cap. Default 200 MB: comfortable for a growing SQLite
	// database and project zip without risking the 2 GB MTProto limit or
	// exhausting disk on restore. Override with AWAKI_MT_PROTO_CAP_MB.
	cfg.MTProtoCap = 200 << 20
	if s := env("AWAKI_MT_PROTO_CAP_MB"); s != "" {
		if v, err := strconv.Atoi(s); err == nil && v > 0 {
			cfg.MTProtoCap = int64(v) << 20
		}
	}

	if s := env("AWAKI_SCHEDULER_TASK_TIMEOUT"); s != "" {
		if d, err := time.ParseDuration(s); err == nil && d > 0 {
			cfg.Scheduler.TaskTimeout = d
		}
	}

	if s := env("AWAKI_SCHEDULER_MAX_CONCURRENT"); s != "" {
		if v, err := strconv.Atoi(s); err == nil && v > 0 {
			cfg.Scheduler.MaxConcurrent = v
		}
	}

	if s := env("AWAKI_PROJECT_SYNC_INTERVAL"); s != "" {
		if d, err := time.ParseDuration(s); err == nil && d > 0 {
			cfg.Project.SyncInterval = d
		}
	}

	return cfg, nil
}
