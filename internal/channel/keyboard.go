package channel

// Button is one inline keyboard cell.
// Prefer CallbackData for in-chat actions, or URL to open a browser link
// (e.g. MCP OAuth authorize).
type Button struct {
	Text         string
	CallbackData string
	URL          string // if set, Telegram shows a URL button (opens browser)
	// CopyText, when set, is a tap-to-copy button on surfaces that support it
	// (rich messages). CallbackData must still be set as the fallback for
	// surfaces that do not.
	CopyText string
}

// KeyboardMessage is a text reply with optional inline buttons (Telegram).
type KeyboardMessage struct {
	Text string
	Rows [][]Button
	// RowTitles optionally names a group of rows: the title at index i is shown
	// above Rows[i] on rich screens (as a divider + bold label). Classic inline
	// keyboards have no room for headings and ignore it.
	RowTitles map[int]string
	// ReplyKeyboard is a persistent bottom reply keyboard (label rows).
	ReplyKeyboard [][]string
	// RemoveReplyKeyboard clears the persistent keyboard when true.
	RemoveReplyKeyboard bool
}
