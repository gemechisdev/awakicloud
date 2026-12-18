package accounts

import (
	"testing"
)

// fakePersister is an in-memory Persister for tests.
type fakePersister struct {
	list    []Account
	pending []PendingAccount
}

func (f *fakePersister) LoadAccounts() ([]Account, []PendingAccount, error) {
	return f.list, f.pending, nil
}

func (f *fakePersister) SaveAccounts(list []Account, pending []PendingAccount) error {
	f.list = list
	f.pending = pending
	return nil
}

func newTestManager(t *testing.T) *Manager {
	t.Helper()
	m, err := NewManager(&fakePersister{})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestOwnerInvariants(t *testing.T) {
	m := newTestManager(t)
	if err := m.SeedOwner(1); err != nil {
		t.Fatal(err)
	}
	if err := m.SeedOwner(1); err != nil {
		t.Fatalf("re-seed owner: %v", err)
	}
	// owner cannot be demoted, disabled, or removed
	if err := m.SetRole(1, RoleAdmin); err == nil {
		t.Error("owner role demotion must fail")
	}
	if err := m.SetDisabled(1, true); err == nil {
		t.Error("owner disable must fail")
	}
	if err := m.Remove(1); err == nil {
		t.Error("owner removal must fail")
	}
	a, ok := m.Authorize(1)
	if !ok || a.Role != RoleOwner {
		t.Error("owner must remain authorized as owner")
	}
}

func TestAddAuthorizeRoles(t *testing.T) {
	m := newTestManager(t)
	if _, err := m.Add(2, "", "", RoleUser); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Add(3, "hans", "", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Authorize(3); !ok {
		t.Error("admin must be authorized")
	}
	if err := m.SetRole(3, RoleUser); err != nil {
		t.Fatal(err)
	}
	if err := m.SetDisabled(2, true); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Authorize(2); ok {
		t.Error("disabled account must be unauthorized")
	}
	if _, ok := m.Authorize(999); ok {
		t.Error("unknown id must be unauthorized")
	}
	if err := m.Remove(3); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Authorize(3); ok {
		t.Error("removed account must be unauthorized")
	}
}

func TestSelectedModel(t *testing.T) {
	m := newTestManager(t)
	if err := m.SetSelectedModel(7, ""); err == nil {
		// unknown user: error expected
	}
	if _, err := m.Add(7, "", "", RoleUser); err != nil {
		t.Fatal(err)
	}
	if err := m.SetSelectedModel(7, "m-1"); err != nil {
		t.Fatal(err)
	}
	if got := m.SelectedModel(7); got != "m-1" {
		t.Fatalf("selected model = %q, want m-1", got)
	}
	if got := m.SelectedModel(404); got != "" {
		t.Fatalf("unknown user selection = %q, want empty", got)
	}
}

func TestParseTarget(t *testing.T) {
	cases := []struct {
		in       string
		wantID   int64
		wantUser string
		wantErr  bool
	}{
		{"12345", 12345, "", false},
		{"@handle", 0, "handle", false},
		{"handle", 0, "handle", false},
		{"abc", 0, "abc", false},
		{"", 0, "", true},
		{"12a", 0, "12a", false}, // non-numeric with letters → username
	}
	for _, c := range cases {
		id, user, err := ParseTarget(c.in)
		if c.wantErr {
			if err == nil {
				t.Errorf("ParseTarget(%q): expected error", c.in)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseTarget(%q): %v", c.in, err)
			continue
		}
		if id != c.wantID || user != c.wantUser {
			t.Errorf("ParseTarget(%q) = (%d, %q), want (%d, %q)", c.in, id, user, c.wantID, c.wantUser)
		}
	}
}

func TestClaimByUsername(t *testing.T) {
	m := newTestManager(t)
	if _, err := m.AddByUsername("someuser", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	// claim by the wrong handle: nothing pending
	if _, ok := m.ClaimByUsername(42, "otheruser", ""); ok {
		t.Error("unknown handle must not claim")
	}
	a, ok := m.ClaimByUsername(42, "someuser", "Some User")
	if !ok {
		t.Fatal("expected claim")
	}
	if a.UserID != 42 || a.Role != RoleAdmin || a.Username != "someuser" {
		t.Errorf("claimed account = %+v", a)
	}
	if _, ok := m.Authorize(42); !ok {
		t.Error("claimed account must be authorized")
	}
	if len(m.PendingList()) != 0 {
		t.Error("pending must be empty after claim")
	}
}

func TestSnapshotRestore(t *testing.T) {
	m1 := newTestManager(t)
	if _, err := m1.Add(5, "", "", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	raw, err := m1.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	m2 := newTestManager(t)
	if err := m2.Restore(raw); err != nil {
		t.Fatal(err)
	}
	a, ok := m2.Authorize(5)
	if !ok || a.Role != RoleAdmin {
		t.Fatalf("restored account = %+v", a)
	}
}

func TestPersistedRoundTrip(t *testing.T) {
	p := &fakePersister{}
	m, _ := NewManager(p)
	if _, err := m.Add(9, "n", "", RoleUser); err != nil {
		t.Fatal(err)
	}
	if len(p.list) != 1 {
		t.Fatalf("persisted list = %d entries, want 1", len(p.list))
	}
	m2, _ := NewManager(p)
	if _, ok := m2.Authorize(9); !ok {
		t.Error("account must survive reload from persister")
	}
}

func TestRestoreKeepsEnvOwner(t *testing.T) {
	// A backup taken on another deployment does not contain this owner.
	other := newTestManager(t)
	if err := other.SeedOwner(99); err != nil {
		t.Fatal(err)
	}
	snap, err := other.Snapshot()
	if err != nil {
		t.Fatal(err)
	}

	m := newTestManager(t)
	if err := m.SeedOwner(1); err != nil {
		t.Fatal(err)
	}
	if err := m.Restore(snap); err != nil {
		t.Fatal(err)
	}
	a, ok := m.Authorize(1)
	if !ok || a.Role != RoleOwner {
		t.Fatalf("env owner lost after restore: %+v ok=%v", a, ok)
	}
	if _, ok := m.Authorize(99); !ok {
		t.Fatal("restored account missing")
	}
}

func TestRestoreKeepsPending(t *testing.T) {
	m := newTestManager(t)
	_ = m.SeedOwner(1)
	if _, err := m.AddByUsername("alice", RoleUser); err != nil {
		t.Fatal(err)
	}
	snap, _ := m.Snapshot()
	if err := m.Restore(snap); err != nil {
		t.Fatal(err)
	}
	if len(m.PendingList()) != 1 {
		t.Fatalf("pending dropped by restore: %v", m.PendingList())
	}
}

func TestClaimDoesNotOverwriteExistingAccount(t *testing.T) {
	m := newTestManager(t)
	_ = m.SeedOwner(1)
	if _, err := m.Add(5, "", "", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if _, err := m.AddByUsername("bob", RoleUser); err != nil {
		t.Fatal(err)
	}
	a, ok := m.ClaimByUsername(5, "bob", "Bob")
	if !ok {
		t.Fatal("claim failed")
	}
	if a.Role != RoleAdmin {
		t.Fatalf("claim downgraded an existing admin to %s", a.Role)
	}
	if len(m.PendingList()) != 0 {
		t.Fatal("pending entry not consumed")
	}
}

type failingPersister struct{ fakePersister }

func (f *failingPersister) SaveAccounts([]Account, []PendingAccount) error {
	return errSave
}

var errSave = errString("save failed")

type errString string

func (e errString) Error() string { return string(e) }

func TestClaimRollsBackWhenSaveFails(t *testing.T) {
	fp := &failingPersister{}
	m, err := NewManager(fp)
	if err != nil {
		t.Fatal(err)
	}
	// seed pending directly (bypassing the failing persister)
	m.pending["carol"] = PendingAccount{Username: "carol", Role: RoleUser}
	if _, ok := m.ClaimByUsername(7, "carol", "Carol"); ok {
		t.Fatal("claim reported success although it could not be saved")
	}
	if m.IsKnown(7) {
		t.Fatal("unsaved account left active in memory")
	}
	if len(m.pending) != 1 {
		t.Fatal("pending entry lost on failed save")
	}
}
