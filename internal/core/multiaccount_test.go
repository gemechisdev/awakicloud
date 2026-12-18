package core

import (
	"strings"
	"testing"

	"github.com/gemechischala/awaki/internal/accounts"
	"github.com/gemechischala/awaki/internal/channel"
)

type memPersist struct {
	list    []accounts.Account
	pending []accounts.PendingAccount
}

func (p *memPersist) LoadAccounts() ([]accounts.Account, []accounts.PendingAccount, error) {
	return p.list, p.pending, nil
}
func (p *memPersist) SaveAccounts(l []accounts.Account, pe []accounts.PendingAccount) error {
	p.list, p.pending = l, pe
	return nil
}

const (
	tOwner = int64(1)
	tUser  = int64(2)
	tAdmin = int64(3)
)

// accountHarness is the standard harness with multi-account mode on:
// owner 1, plain user 2, admin 3.
func accountHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	m, err := accounts.NewManager(&memPersist{})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SeedOwner(tOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Add(tUser, "", "", accounts.RoleUser); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Add(tAdmin, "", "", accounts.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	h.e.accounts = m
	h.e.ownerID = tOwner
	return h
}

func (h *harness) as(id int64, text string) channel.Message {
	m := h.msg()
	m.From = &channel.Sender{ID: id}
	m.ChatID = id
	m.Text = text
	return m
}

func (h *harness) tapAs(id int64, data string) {
	h.t.Helper()
	h.e.handleUICallback(h.ctx, h.as(id, data))
}

func (h *harness) lastText() string {
	h.rep.mu.Lock()
	defer h.rep.mu.Unlock()
	if len(h.rep.texts) == 0 {
		return ""
	}
	return h.rep.texts[len(h.rep.texts)-1]
}

func TestSecretsScreensAreOwnerOnly(t *testing.T) {
	for _, data := range []string{"ui:export", "ui:import", "ui:ssh", "ui:sshadd"} {
		for _, who := range []int64{tUser, tAdmin} {
			h := accountHarness(t)
			before := len(h.ch.all)
			h.tapAs(who, data)
			if len(h.ch.all) != before {
				t.Errorf("%s: account %d was shown a screen", data, who)
			}
			if !strings.Contains(h.lastText(), "owner") {
				t.Errorf("%s: account %d got %q, want owner-only refusal", data, who, h.lastText())
			}
		}
	}
}

func TestSettingsHidesSecretsFromNonOwner(t *testing.T) {
	owner := kbButtons(settingsKeyboard(true))
	other := kbButtons(settingsKeyboard(false))
	for _, want := range []string{"ui:export", "ui:import", "ui:ssh"} {
		if !strings.Contains(owner, want) {
			t.Errorf("owner settings missing %s", want)
		}
		if strings.Contains(other, want) {
			t.Errorf("non-owner settings expose %s", want)
		}
	}
	if !strings.Contains(other, "ui:accounts") || !strings.Contains(other, "ui:schedules") {
		t.Errorf("non-owner settings lost normal entries: %s", other)
	}
}

func TestDeletesAreAdminOnly(t *testing.T) {
	for _, data := range []string{"ui:prvdel:x", "ui:prvdelc:x", "ui:mdldel:x", "ui:mdldelc:x", "ui:mcprem:x", "ui:skillrem:x"} {
		h := accountHarness(t)
		h.tapAs(tUser, data) // must be refused without touching nil stores
		if !strings.Contains(h.lastText(), "restricted to admins") {
			t.Errorf("%s: user got %q, want admin-only refusal", data, h.lastText())
		}
	}
}

func TestWizardsArePerUser(t *testing.T) {
	h := accountHarness(t)
	h.e.ui.set(tAdmin, &uiWizard{Kind: "add_account"})

	// A different account's text must not be consumed by (or alter) the
	// admin's wizard.
	if h.e.handleUICallback(h.ctx, h.as(tUser, "555 admin")) {
		t.Fatal("user's text was swallowed by the admin's wizard")
	}
	if h.e.ui.get(tUser) != nil {
		t.Fatal("user unexpectedly has a wizard")
	}
	if w := h.e.ui.get(tAdmin); w == nil || w.Kind != "add_account" {
		t.Fatal("admin wizard was disturbed")
	}
	if _, ok := h.e.accounts.Authorize(555); ok {
		t.Fatal("account created through someone else's wizard")
	}
	// Cancel from another account must not clear it either.
	h.e.ui.clear(tUser)
	if h.e.ui.get(tAdmin) == nil {
		t.Fatal("admin wizard cleared by another account")
	}
}

func TestAddAccountWizardRequiresAdmin(t *testing.T) {
	h := accountHarness(t)
	w := &uiWizard{Kind: "add_account"}
	h.e.ui.set(tUser, w)
	h.e.wizardAddAccount(h.ctx, h.as(tUser, "555 admin"), w, "555 admin")
	if _, ok := h.e.accounts.Authorize(555); ok {
		t.Fatal("non-admin created an account")
	}
}

func TestAccountsBoardForRegularUser(t *testing.T) {
	h := accountHarness(t)
	h.tapAs(tUser, "ui:accounts")
	got := h.ch.last().Text
	if strings.Contains(got, "`3`") || strings.Contains(got, "`1`") {
		t.Errorf("regular user can see other accounts: %q", got)
	}
	if strings.Contains(kbButtons(h.ch.last()), "ui:acctadd") {
		t.Error("regular user got the Add button")
	}
	// opening someone else's detail falls back to the board
	h.tapAs(tUser, "ui:acct:3")
	if strings.Contains(h.ch.last().Text, "Role: **Admin**") {
		t.Error("regular user opened another account's detail")
	}
	// admins see everyone
	h.tapAs(tAdmin, "ui:accounts")
	if !strings.Contains(h.ch.last().Text, "`2`") {
		t.Error("admin cannot see accounts")
	}
}

func TestKeyboardsAreAddressedToOriginChat(t *testing.T) {
	h := accountHarness(t)
	m := h.as(tUser, "ui:settings")
	m.ChatID = -100500 // a group
	h.e.handleUICallback(h.ctx, m)
	if got := h.ch.last().ChatID; got != -100500 {
		t.Fatalf("screen addressed to chat %d, want the group", got)
	}
}

func TestRunControlIsLimitedToOwnerOrAdmin(t *testing.T) {
	h := accountHarness(t)
	run := &activeRun{userID: tUser}
	if !h.e.mayControlRun(h.as(tUser, ""), run) {
		t.Error("run owner cannot control their own run")
	}
	if !h.e.mayControlRun(h.as(tAdmin, ""), run) {
		t.Error("admin cannot stop a user's run")
	}
	other := &activeRun{userID: tAdmin}
	if h.e.mayControlRun(h.as(tUser, ""), other) {
		t.Error("user can stop an admin's run")
	}
	if h.e.ownsRun(h.as(tUser, ""), other) {
		t.Error("user treated as owner of an admin's run (ask_user hijack)")
	}
}

func TestSteerOfferBelongsToItsAuthor(t *testing.T) {
	h := accountHarness(t)
	offer := h.as(tUser, "hello")
	if !h.e.mayActOnOffer(h.as(tUser, ""), offer) || !h.e.mayActOnOffer(h.as(tAdmin, ""), offer) {
		t.Error("author/admin refused")
	}
	if h.e.mayActOnOffer(h.as(tAdmin+10, ""), offer) {
		t.Error("stranger may act on someone else's offer")
	}
}

func TestSingleOwnerModeStillBehavesAsOwner(t *testing.T) {
	h := newHarness(t) // no accounts manager
	h.tap("ui:settings")
	if !strings.Contains(kbButtons(h.ch.last()), "ui:export") {
		t.Error("legacy single-owner mode lost the owner-only screens")
	}
}
