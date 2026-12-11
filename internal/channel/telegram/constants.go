package telegram

const (
	maxMessageLen = 4000
	// Slightly lower when an inline keyboard is attached so HTML expansion
	// and the reply_markup payload stay under Telegram limits.
	maxKeyboardMessageLen = 3500

	maxTextFileSize    = 512 * 1024
	maxImageFileSize   = 10 * 1024 * 1024
	maxGenericFileSize = 20 * 1024 * 1024
	maxArchiveEntries  = 20
	// Bot API hard limits for bot→user uploads.
	botUploadLimit = 50 * 1024 * 1024
)

// largeFileLimit is the per-file cap applied when the MTProto bridge is
// active. Defaults to the Bot API limit; raised by SetLargeFileLimit at
// boot when AWAKI_TG_TRANSPORT=mtproto (default 100 MB, matching the
// storage caps).
var largeFileLimit = int64(maxGenericFileSize)

// SetLargeFileLimit raises the incoming-file cap for the channel. Only
// raises (never lowers). Call once at boot when MTProto is enabled.
func SetLargeFileLimit(maxBytes int64) {
	if maxBytes > largeFileLimit {
		largeFileLimit = maxBytes
	}
}

// LargeFileLimit returns the effective incoming-file cap.
func LargeFileLimit() int64 { return largeFileLimit }
