package core

import (
	"context"

	"github.com/gemechischala/awaki/internal/accounts"
	"github.com/gemechischala/awaki/internal/channel"
)

// auth context helpers. When Accounts is nil (single-owner mode) everything
// behaves as the owner, preserving legacy behavior.

// accountOf resolves the sender of a message to an Account. ok=false when
// multi-account mode is off or the sender is unknown.
func (e *Engine) accountOf(msg channel.Message) (accounts.Account, bool) {
	if e.accounts == nil {
		if e.ownerID != 0 {
			return accounts.Account{UserID: e.ownerID, Role: accounts.RoleOwner}, true
		}
		return accounts.Account{}, false
	}
	if msg.From == nil {
		return accounts.Account{}, false
	}
	return e.accounts.Authorize(msg.From.ID)
}

// canAdmin reports whether the sender may manage accounts and delete shared
// resources (providers, models, skills, MCP servers).
func (e *Engine) canAdmin(a accounts.Account) bool {
	return a.Role == accounts.RoleOwner || a.Role == accounts.RoleAdmin
}

// denyCommand is the standard rejection text for insufficient role.
const denyCommand = "🔒 This command is restricted to admins."

// requireAdmin checks the sender's role. When it fails, the reply is sent and
// true returned (caller should stop).
func (e *Engine) requireAdmin(ctx context.Context, msg channel.Message) bool {
	a, ok := e.accountOf(msg)
	if ok && e.canAdmin(a) {
		return false
	}
	_ = msg.Reply.SendText(ctx, denyCommand)
	return true
}

// requireOwner gates secrets-bearing commands (export/import, SSH creds).
func (e *Engine) requireOwner(ctx context.Context, msg channel.Message) bool {
	a, ok := e.accountOf(msg)
	if ok && a.Role == accounts.RoleOwner {
		return false
	}
	_ = msg.Reply.SendText(ctx, "🔒 This command is restricted to the owner.")
	return true
}
