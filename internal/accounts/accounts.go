// Package accounts manages who may talk to the bot and with what role.
//
// Roles:
//   - owner: seeded from TELEGRAM_OWNER_ID. Everything, plus account
//     management and secrets-bearing commands (export/import, SSH creds).
//   - admin: everything the owner can do except owner-only commands.
//     Can manage other accounts and delete shared resources
//     (providers, models, skills, MCP servers).
//   - user: everyday agent use — chats, projects, adding providers/models.
//     Cannot delete shared resources or manage accounts.
package accounts

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Role string

const (
	RoleOwner Role = "owner"
	RoleAdmin Role = "admin"
	RoleUser  Role = "user"
)

// Account is one authorized Telegram user.
type Account struct {
	UserID          int64     `json:"user_id"`
	Username        string    `json:"username,omitempty"` // @handle hint; IDs are canonical
	DisplayName     string    `json:"display_name,omitempty"`
	Role            Role      `json:"role"`
	SelectedModelID string    `json:"selected_model_id,omitempty"` // per-user model choice
	Disabled        bool      `json:"disabled,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
}

// Persister abstracts the backing store (SQLite or local file).
type Persister interface {
	LoadAccounts() (list []Account, pending []PendingAccount, err error)
	SaveAccounts(list []Account, pending []PendingAccount) error
}

type Manager struct {
	mu      sync.RWMutex
	ownerID int64 // env-configured owner; re-asserted after Restore
	byID    map[int64]*Account
	pending map[string]PendingAccount // lower(username) → pending
	persist Persister
}

// PendingAccount is an @username added before that user messaged the bot;
// the numeric id is learned from their first update (ClaimByUsername).
type PendingAccount struct {
	Username string
	Role     Role
	AddedAt  time.Time
}

func NewManager(p Persister) (*Manager, error) {
	m := &Manager{persist: p, pending: map[string]PendingAccount{}}
	if err := m.reload(); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *Manager) reload() error {
	list, pending, err := m.persist.LoadAccounts()
	if err != nil {
		return err
	}
	m.byID = make(map[int64]*Account, len(list))
	for i := range list {
		m.byID[list[i].UserID] = &list[i]
	}
	m.pending = make(map[string]PendingAccount, len(pending))
	for _, p := range pending {
		m.pending[strings.ToLower(p.Username)] = p
	}
	return nil
}

// SeedOwner ensures the given Telegram user id exists as owner. Called at
// startup with TELEGRAM_OWNER_ID so the deployer is always authorized, even
// on a fresh database.
func (m *Manager) SeedOwner(userID int64) error {
	if userID == 0 {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ownerID = userID
	if m.ensureOwnerLocked() {
		return m.saveLocked()
	}
	return nil
}

// ensureOwnerLocked makes sure the env owner exists with the owner role,
// enabled. It reports whether anything changed. Caller holds m.mu.
func (m *Manager) ensureOwnerLocked() bool {
	if m.ownerID == 0 {
		return false
	}
	if a, ok := m.byID[m.ownerID]; ok {
		if a.Role == RoleOwner && !a.Disabled {
			return false
		}
		a.Role = RoleOwner // repair: env owner outranks stored role
		a.Disabled = false
		return true
	}
	m.byID[m.ownerID] = &Account{
		UserID:    m.ownerID,
		Role:      RoleOwner,
		CreatedAt: time.Now().UTC(),
	}
	return true
}

// Authorize resolves a sender. ok=false means the user is not authorized.
// A disabled account is treated as unauthorized.
func (m *Manager) Authorize(userID int64) (Account, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	a, ok := m.byID[userID]
	if !ok || a.Disabled {
		return Account{}, false
	}
	return *a, true
}

// IsKnown reports whether the id has an account row at all (authorized or
// disabled). Used to decide whether to show the "not authorized" notice.
func (m *Manager) IsKnown(userID int64) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.byID[userID]
	return ok
}

func (m *Manager) saveLocked() error {
	list := make([]Account, 0, len(m.byID))
	for _, a := range m.byID {
		list = append(list, *a)
	}
	pending := make([]PendingAccount, 0, len(m.pending))
	for _, p := range m.pending {
		pending = append(pending, p)
	}
	return m.persist.SaveAccounts(list, pending)
}

// AddByUsername registers a pending account for a user who has not yet
// messaged the bot. Their first message claims it (ClaimByUsername).
func (m *Manager) AddByUsername(username string, role Role) (PendingAccount, error) {
	username = strings.TrimPrefix(strings.TrimSpace(username), "@")
	if username == "" {
		return PendingAccount{}, fmt.Errorf("username required")
	}
	if role == "" {
		role = RoleUser
	}
	if role != RoleUser && role != RoleAdmin {
		return PendingAccount{}, fmt.Errorf("invalid role %q (use admin or user)", role)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p := PendingAccount{Username: username, Role: role, AddedAt: time.Now().UTC()}
	m.pending[strings.ToLower(username)] = p
	if err := m.saveLocked(); err != nil {
		return PendingAccount{}, err
	}
	return p, nil
}

// ClaimByUsername links a real sender to a pending @username account.
// Returns ok=false when nothing is pending for that handle.
func (m *Manager) ClaimByUsername(userID int64, username, displayName string) (Account, bool) {
	if userID == 0 || username == "" {
		return Account{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	key := strings.ToLower(username)
	p, ok := m.pending[key]
	if !ok {
		return Account{}, false
	}
	delete(m.pending, key)
	prev, existed := m.byID[userID]
	if existed {
		// Already has an account: never overwrite its role/created time
		// from a pending handle; just consume the pending entry and learn
		// the handle/display name.
		if prev.Username == "" {
			prev.Username = username
		}
		if prev.DisplayName == "" {
			prev.DisplayName = displayName
		}
		if err := m.saveLocked(); err != nil {
			m.pending[key] = p
			return Account{}, false
		}
		return *prev, true
	}
	a := Account{
		UserID:      userID,
		Username:    username,
		DisplayName: displayName,
		Role:        p.Role,
		CreatedAt:   time.Now().UTC(),
	}
	m.byID[userID] = &a
	if err := m.saveLocked(); err != nil {
		// Not persisted: roll back so memory and storage never disagree.
		delete(m.byID, userID)
		m.pending[key] = p
		return Account{}, false
	}
	return a, true
}

func (m *Manager) PendingList() []PendingAccount {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]PendingAccount, 0, len(m.pending))
	for _, p := range m.pending {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AddedAt.Before(out[j].AddedAt) })
	return out
}

func (m *Manager) RemovePending(username string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(username), "@"))
	p, ok := m.pending[key]
	if !ok {
		return false
	}
	delete(m.pending, key)
	if err := m.saveLocked(); err != nil {
		m.pending[key] = p
		return false
	}
	return true
}

func (m *Manager) List() []Account {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Account, 0, len(m.byID))
	for _, a := range m.byID {
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool {
		// owner first, then admins, then users; newest last within a role
		ri, rj := roleRank(out[i].Role), roleRank(out[j].Role)
		if ri != rj {
			return ri < rj
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out
}

func roleRank(r Role) int {
	switch r {
	case RoleOwner:
		return 0
	case RoleAdmin:
		return 1
	default:
		return 2
	}
}

// Add creates or updates an account. Role defaults to user.
func (m *Manager) Add(userID int64, username, displayName string, role Role) (Account, error) {
	if userID == 0 {
		return Account{}, fmt.Errorf("user id required")
	}
	if role == "" {
		role = RoleUser
	}
	if role != RoleUser && role != RoleAdmin {
		return Account{}, fmt.Errorf("invalid role %q (use admin or user)", role)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if a, ok := m.byID[userID]; ok {
		if a.Role == RoleOwner {
			return *a, nil // owner row is immutable
		}
		a.Role = role
		if username != "" {
			a.Username = username
		}
		if displayName != "" {
			a.DisplayName = displayName
		}
		a.Disabled = false // re-adding re-enables
		if err := m.saveLocked(); err != nil {
			return Account{}, err
		}
		return *a, nil
	}
	a := Account{
		UserID:      userID,
		Username:    username,
		DisplayName: displayName,
		Role:        role,
		CreatedAt:   time.Now().UTC(),
	}
	m.byID[userID] = &a
	if err := m.saveLocked(); err != nil {
		return Account{}, err
	}
	return a, nil
}

func (m *Manager) SetRole(userID int64, role Role) error {
	if role != RoleUser && role != RoleAdmin {
		return fmt.Errorf("invalid role %q", role)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.byID[userID]
	if !ok {
		return fmt.Errorf("no account for %d", userID)
	}
	if a.Role == RoleOwner {
		return fmt.Errorf("the owner role cannot be changed")
	}
	a.Role = role
	return m.saveLocked()
}

func (m *Manager) SetDisabled(userID int64, disabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.byID[userID]
	if !ok {
		return fmt.Errorf("no account for %d", userID)
	}
	if a.Role == RoleOwner {
		return fmt.Errorf("the owner account cannot be disabled")
	}
	a.Disabled = disabled
	return m.saveLocked()
}

// Remove deletes an account. The owner account can never be removed.
func (m *Manager) Remove(userID int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.byID[userID]
	if !ok {
		return nil // idempotent
	}
	if a.Role == RoleOwner {
		return fmt.Errorf("the owner account cannot be removed")
	}
	delete(m.byID, userID)
	return m.saveLocked()
}

// SetSelectedModel stores a per-account model choice (empty = follow global).
func (m *Manager) SetSelectedModel(userID int64, modelID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.byID[userID]
	if !ok {
		return fmt.Errorf("no account for %d", userID)
	}
	a.SelectedModelID = modelID
	return m.saveLocked()
}

func (m *Manager) SelectedModel(userID int64) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if a, ok := m.byID[userID]; ok {
		return a.SelectedModelID
	}
	return ""
}

// ParseTarget converts "/addaccount 12345|@handle|handle" input into either a
// numeric user id or a username. A username cannot be resolved to an id from
// text alone (Telegram only reveals ids in real updates), so username inputs
// become pending accounts claimed by their first message.
func ParseTarget(raw string) (userID int64, username string, err error) {
	raw = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
	if raw == "" {
		return 0, "", fmt.Errorf("specify a user id or @username")
	}
	if strings.HasPrefix(raw, "@") || !allDigits(raw) {
		if strings.ContainsAny(raw, " /|") {
			return 0, "", fmt.Errorf("invalid target %q", raw)
		}
		return 0, strings.TrimPrefix(raw, "@"), nil // username form
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, "", fmt.Errorf("invalid user id %q", raw)
	}
	return id, "", nil
}

func allDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return len(s) > 0
}

func (a Account) Label() string {
	name := a.DisplayName
	if name == "" && a.Username != "" {
		name = "@" + a.Username
	}
	if name == "" {
		name = strconv.FormatInt(a.UserID, 10)
	}
	return name
}

func (a Account) RoleLabel() string {
	switch a.Role {
	case RoleOwner:
		return "owner"
	case RoleAdmin:
		return "admin"
	default:
		return "user"
	}
}

// Snapshot serializes all accounts (excluding pending) for export.
func (m *Manager) Snapshot() ([]byte, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	list := make([]Account, 0, len(m.byID))
	for _, a := range m.byID {
		list = append(list, *a)
	}
	return json.Marshal(map[string]any{"accounts": list})
}

// Restore replaces accounts from an export payload. The env owner (see
// SeedOwner) is re-asserted as part of the restore, so it cannot be lost.
func (m *Manager) Restore(raw []byte) error {
	var payload struct {
		Accounts []Account `json:"accounts"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	prevByID := m.byID
	m.byID = make(map[int64]*Account, len(payload.Accounts))
	for i := range payload.Accounts {
		a := payload.Accounts[i]
		m.byID[a.UserID] = &a
	}
	// The env-configured owner must survive any restore (a backup from
	// another deployment may not contain it), otherwise the deployer would
	// be locked out until the next restart.
	m.ensureOwnerLocked()
	// Pending @username entries are deployment-local and not part of
	// exports; keep whatever is pending right now.
	if err := m.saveLocked(); err != nil {
		m.byID = prevByID
		return err
	}
	return nil
}
