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
		// Single-owner mode: whoever reaches the engine is the owner (the
		// channel layer already filtered to the owner).
		return accounts.Account{UserID: e.ownerID, Role: accounts.RoleOwner}, true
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

// ownsRun reports whether the sender started the active run (or the run has
// no recorded owner, e.g. a scheduled task).
func (e *Engine) ownsRun(msg channel.Message, run *activeRun) bool {
	return run == nil || run.userID == 0 || wizKey(msg) == run.userID
}

// mayControlRun reports whether the sender may stop the active run: its
// owner, or an admin/owner account.
func (e *Engine) mayControlRun(msg channel.Message, run *activeRun) bool {
	if e.ownsRun(msg, run) {
		return true
	}
	a, ok := e.accountOf(msg)
	return ok && e.canAdmin(a)
}

// mayActOnOffer reports whether the sender may act on a pending steer offer.
func (e *Engine) mayActOnOffer(msg channel.Message, offer channel.Message) bool {
	if offer.From == nil || wizKey(msg) == offer.From.ID {
		return true
	}
	a, ok := e.accountOf(msg)
	return ok && e.canAdmin(a)
}
