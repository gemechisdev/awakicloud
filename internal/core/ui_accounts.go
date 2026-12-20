package core

// Accounts management UI: /accounts board, /addaccount wizard, per-account
// detail with role toggle / disable / remove. Every mutation re-renders the
// originating screen (edit-in-place) so the list is never stale.

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/gemechischala/awaki/internal/accounts"
	"github.com/gemechischala/awaki/internal/channel"
	"github.com/gemechischala/awaki/internal/uikit"
)

const acctCallbackMax = 60 // Telegram callback_data limit is 64 bytes

func acctEmoji(a accounts.Account) string {
	if a.Disabled {
		return "🚫"
	}
	switch a.Role {
	case accounts.RoleOwner:
		return "👑"
	case accounts.RoleAdmin:
		return "🛡"
	default:
		return "👤"
	}
}

func acctTitle(a accounts.Account) string {
	name := a.DisplayName
	if name == "" && a.Username != "" {
		name = "@" + a.Username
	}
	if name == "" {
		name = strconv.FormatInt(a.UserID, 10)
	}
	return name
}

// accountsBoard renders the account list. addable gates the "Add" button and
// is true for admins/owners.
func (e *Engine) accountsBoard(ctx context.Context, msg channel.Message) {
	if e.accounts == nil {
		_ = msg.Reply.SendText(ctx, "Multi-account mode is not enabled (requires SQLite storage).")
		return
	}
	me, _ := e.accountOf(msg)
	isAdmin := e.canAdmin(me)
	list := e.accounts.List()
	if !isAdmin {
		// Regular users only see their own entry, not who else has access.
		own := list[:0:0]
		for _, a := range list {
			if a.UserID == me.UserID {
				own = append(own, a)
			}
		}
		list = own
	}
	var b strings.Builder
	if isAdmin {
		b.WriteString("👥 **Accounts**\n\nAuthorized users and their roles.\n\n")
	} else {
		b.WriteString("👥 **Your account**\n\n")
	}
	for _, a := range list {
		status := ""
		if a.Disabled {
			status = " · disabled"
		}
		claim := ""
		if a.UserID == me.UserID {
			claim = " · you"
		}
		fmt.Fprintf(&b, "%s **%s** — %s (`%d`%s%s)\n",
			acctEmoji(a), mdSafe(acctTitle(a)), a.RoleLabel(), a.UserID, status, claim)
	}
	if isAdmin {
		for _, p := range e.accounts.PendingList() {
			fmt.Fprintf(&b, "⏳ **@%s** — pending (role %s, claims on first message)\n",
				mdSafe(p.Username), p.Role)
		}
	}

	rows := make([][]channel.Button, 0, len(list)+2)
	for _, a := range list {
		id := strconv.FormatInt(a.UserID, 10)
		data := "ui:acct:" + id
		if len(data) > acctCallbackMax {
			continue
		}
		rows = append(rows, []channel.Button{{
			Text:         acctEmoji(a) + " " + uikit.Keep(truncRunes(acctTitle(a), 28)),
			CallbackData: data,
		}})
	}
	if isAdmin {
		rows = append(rows, []channel.Button{{Text: "➕ Add account", CallbackData: "ui:acctadd"}})
	}
	rows = append(rows, []channel.Button{{Text: "⬅ Settings", CallbackData: "ui:settings"}})
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
		Text:      b.String(),
		Rows:      rows,
		RowTitles: map[int]string{len(rows) - 1: "Navigation"},
	})
}

// uiAccountDetail shows one account with management actions.
func (e *Engine) uiAccountDetail(ctx context.Context, msg channel.Message, userID int64) {
	if e.accounts == nil {
		return
	}
	sender, _ := e.accountOf(msg)
	senderAdmin := e.canAdmin(sender)
	if !senderAdmin && userID != sender.UserID {
		// Regular users may only open their own account.
		e.accountsBoard(ctx, msg)
		return
	}
	a, ok := e.accounts.Authorize(userID)
	if !ok {
		// may exist but disabled — fetch raw info via List
		for _, cand := range e.accounts.List() {
			if cand.UserID == userID {
				a = cand
				ok = true
				break
			}
		}
	}
	if !ok {
		e.accountsBoard(ctx, msg)
		return
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s **%s**\n\n", acctEmoji(a), mdSafe(acctTitle(a)))
	fmt.Fprintf(&b, "Role: **%s**\n", a.RoleLabel())
	fmt.Fprintf(&b, "ID: `%d`\n", a.UserID)
	if a.Username != "" {
		fmt.Fprintf(&b, "Handle: @%s\n", mdSafe(a.Username))
	}
	if a.SelectedModelID != "" {
		fmt.Fprintf(&b, "Model: `%s`\n", mdSafe(a.SelectedModelID))
	} else {
		b.WriteString("Model: default (global selection)\n")
	}
	if a.Disabled {
		b.WriteString("\n🚫 **Disabled** — messages are ignored.")
	}

	rows := make([][]channel.Button, 0, 4)
	if senderAdmin && a.Role != accounts.RoleOwner {
		nextRole := accounts.RoleAdmin
		nextLabel := "🛡 Make admin"
		if a.Role == accounts.RoleAdmin {
			nextRole = accounts.RoleUser
			nextLabel = "👤 Make user"
		}
		rows = append(rows, []channel.Button{
			{Text: nextLabel, CallbackData: "ui:acctrole:" + strconv.FormatInt(userID, 10) + ":" + string(nextRole)},
			{Text: "🚫 Disable", CallbackData: "ui:acctdis:" + strconv.FormatInt(userID, 10)},
		})
		rows = append(rows, []channel.Button{
			{Text: "🗑 Remove", CallbackData: "ui:acctrmc:" + strconv.FormatInt(userID, 10)},
		})
	}
	if sender.UserID == a.UserID && a.SelectedModelID != "" {
		rows = append(rows, []channel.Button{
			{Text: "↩ Use default model", CallbackData: "ui:acctmdlclr"},
		})
	}
	rows = append(rows, []channel.Button{
		{Text: "◀ Accounts", CallbackData: "ui:accounts"},
		{Text: "⬅ Settings", CallbackData: "ui:settings"},
	})
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
		Text:      b.String(),
		Rows:      rows,
		RowTitles: map[int]string{len(rows) - 1: "Navigation"},
	})
}

// routeAccounts handles "ui:acct*" callbacks. Returns true when consumed.
func (e *Engine) routeAccounts(ctx context.Context, msg channel.Message, data string) bool {
	if e.accounts == nil {
		return false
	}
	parts := strings.Split(data, ":") // ui:acct...
	if len(parts) < 2 {
		return true
	}
	// Admin-gated management routes
	switch parts[1] {
	case "accounts":
		e.accountsBoard(ctx, msg)
		return true
	case "acct":
		if len(parts) >= 3 {
			if id, err := strconv.ParseInt(parts[2], 10, 64); err == nil {
				e.uiAccountDetail(ctx, msg, id)
			}
		}
		return true
	case "acctadd":
		if e.requireAdmin(ctx, msg) {
			return true
		}
		e.uiStartAddAccount(ctx, msg)
		return true
	case "acctrole":
		if e.requireAdmin(ctx, msg) || len(parts) < 4 {
			return true
		}
		id, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil {
			return true
		}
		if err := e.accounts.SetRole(id, accounts.Role(parts[3])); err != nil {
			_ = msg.Reply.SendText(ctx, "Failed: "+err.Error())
		} else {
			_ = msg.Reply.SendText(ctx, "Role updated.")
		}
		e.uiAccountDetail(ctx, msg, id)
		return true
	case "acctdis":
		if e.requireAdmin(ctx, msg) || len(parts) < 3 {
			return true
		}
		id, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil {
			return true
		}
		// toggle
		list := e.accounts.List()
		disabled := true
		for _, a := range list {
			if a.UserID == id {
				disabled = !a.Disabled
			}
		}
		if err := e.accounts.SetDisabled(id, disabled); err != nil {
			_ = msg.Reply.SendText(ctx, "Failed: "+err.Error())
		} else if disabled {
			_ = msg.Reply.SendText(ctx, "Account disabled.")
		} else {
			_ = msg.Reply.SendText(ctx, "Account enabled.")
		}
		e.uiAccountDetail(ctx, msg, id)
		return true
	case "acctrmc":
		if e.requireAdmin(ctx, msg) || len(parts) < 3 {
			return true
		}
		id, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil {
			return true
		}
		e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
			Text: fmt.Sprintf("⚠️ Remove account `%d`?\n\nThey lose access immediately.", id),
			Rows: [][]channel.Button{
				{
					{Text: "🗑 Yes, remove", CallbackData: "ui:acctrm:" + strconv.FormatInt(id, 10)},
					{Text: "↩ Cancel", CallbackData: "ui:acct:" + strconv.FormatInt(id, 10)},
				},
			},
		})
		return true
	case "acctrm":
		if e.requireAdmin(ctx, msg) || len(parts) < 3 {
			return true
		}
		id, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil {
			return true
		}
		if err := e.accounts.Remove(id); err != nil {
			_ = msg.Reply.SendText(ctx, "Failed: "+err.Error())
		} else {
			_ = msg.Reply.SendText(ctx, "Account removed.")
		}
		e.accountsBoard(ctx, msg)
		return true
	case "acctmdlclr":
		a, ok := e.accountOf(msg)
		if ok && e.accounts != nil {
			if err := e.accounts.SetSelectedModel(a.UserID, ""); err == nil {
				_ = msg.Reply.SendText(ctx, "Model reset to global default.")
			}
		}
		return true
	case "acctpendrm":
		if e.requireAdmin(ctx, msg) || len(parts) < 3 {
			return true
		}
		e.accounts.RemovePending(strings.Join(parts[2:], ":"))
		e.accountsBoard(ctx, msg)
		return true
	}
	return false
}

// uiStartAddAccount opens the add-account wizard.
func (e *Engine) uiStartAddAccount(ctx context.Context, msg channel.Message) {
	e.ui.set(wizKey(msg), &uiWizard{Kind: "add_account", Step: "target"})
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
		Text: "➕ **Add account**\n\nSend the user's **Telegram ID** (e.g. `123456789`) or **@username**.\n\n" +
			"- ID → access starts immediately.\n" +
			"- @username → added as pending; their first message to the bot claims it.\n\n" +
			"You can also send `ID admin` or `@username admin` to grant the admin role.",
		Rows: [][]channel.Button{{{Text: "❌ Cancel", CallbackData: "ui:accounts"}}},
	})
}

// wizardAddAccount consumes free text in the add-account wizard.
func (e *Engine) wizardAddAccount(ctx context.Context, msg channel.Message, w *uiWizard, text string) bool {
	if e.requireAdmin(ctx, msg) {
		e.ui.clear(wizKey(msg))
		return true
	}
	fields := strings.Fields(text)
	target := ""
	role := accounts.RoleUser
	if len(fields) > 0 {
		target = fields[0]
	}
	if len(fields) > 1 {
		role = accounts.Role(strings.ToLower(fields[1]))
	}
	id, username, err := accounts.ParseTarget(target)
	if err != nil {
		_ = msg.Reply.SendText(ctx, err.Error()+"\n\nTry again, or Cancel.")
		return true
	}
	if e.accounts == nil {
		e.ui.clear(wizKey(msg))
		return true
	}
	if username != "" {
		p, err := e.accounts.AddByUsername(username, role)
		if err != nil {
			_ = msg.Reply.SendText(ctx, "Failed: "+err.Error())
			e.accountsBoard(ctx, msg)
			return true
		}
		_ = msg.Reply.SendText(ctx, fmt.Sprintf("⏳ @%s added as pending %s. They must send the bot any message to activate.", p.Username, p.Role))
	} else {
		a, err := e.accounts.Add(id, "", "", role)
		if err != nil {
			_ = msg.Reply.SendText(ctx, "Failed: "+err.Error())
			e.accountsBoard(ctx, msg)
			return true
		}
		_ = msg.Reply.SendText(ctx, fmt.Sprintf("✅ Account %d added as %s.", a.UserID, a.RoleLabel()))
	}
	e.ui.clear(wizKey(msg))
	e.accountsBoard(ctx, msg)
	return true
}

// claimPendingAccount is called from the channel first-contact hook path for
// authorized-name claims; also exposed for tests.
func (e *Engine) claimPendingAccount(userID int64, username, displayName string) bool {
	if e.accounts == nil || username == "" {
		return false
	}
	_, ok := e.accounts.ClaimByUsername(userID, username, displayName)
	return ok
}

// cmdAddAccount implements /addaccount [id|@username] [admin|user].
func (e *Engine) cmdAddAccount(ctx context.Context, msg channel.Message, raw string) {
	if e.requireAdmin(ctx, msg) {
		return
	}
	if strings.TrimSpace(raw) == "" {
		e.uiStartAddAccount(ctx, msg)
		return
	}
	w := &uiWizard{Kind: "add_account", Step: "target"}
	e.wizardAddAccount(ctx, msg, w, raw)
}

// cmdAccountRemove implements /delaccount <id|@username>.
func (e *Engine) cmdAccountRemove(ctx context.Context, msg channel.Message, raw string) {
	if e.requireAdmin(ctx, msg) {
		return
	}
	if e.accounts == nil {
		_ = msg.Reply.SendText(ctx, "Multi-account mode is not enabled.")
		return
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		e.accountsBoard(ctx, msg)
		return
	}
	id, username, err := accounts.ParseTarget(raw)
	if err != nil {
		_ = msg.Reply.SendText(ctx, err.Error())
		return
	}
	if username != "" {
		if e.accounts.RemovePending(username) {
			_ = msg.Reply.SendText(ctx, "Pending account removed.")
		} else {
			_ = msg.Reply.SendText(ctx, "No pending account for @"+username+".")
		}
		e.accountsBoard(ctx, msg)
		return
	}
	if err := e.accounts.Remove(id); err != nil {
		_ = msg.Reply.SendText(ctx, "Failed: "+err.Error())
		return
	}
	_ = msg.Reply.SendText(ctx, "Account removed.")
	e.accountsBoard(ctx, msg)
}

// cmdAccounts implements /accounts.
func (e *Engine) cmdAccounts(ctx context.Context, msg channel.Message) {
	e.accountsBoard(ctx, msg)
}
