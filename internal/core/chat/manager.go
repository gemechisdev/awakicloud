package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	types "github.com/gemechischala/awaki/internal/domain"
	"github.com/gemechischala/awaki/internal/llm"
	"github.com/gemechischala/awaki/internal/store"

	"github.com/rs/zerolog/log"
)

const (
	modeChat    = "chat"
	modeProject = "project"
)

// ErrNotFound is returned when a chat id does not exist.
var ErrNotFound = errors.New("chat not found")

type Manager struct {
	store store.Store
	llm   llm.LLM
	bgGuard
}

func NewManager(st store.Store, client llm.LLM) *Manager {
	return &Manager{
		store:   st,
		llm:     client,
		bgGuard: bgGuard{bgRunning: make(map[string]bool), deleted: make(map[string]bool)},
	}
}

func (m *Manager) SetLLM(client llm.LLM) { m.llm = client }

// Complete runs a one-off, tool-free prompt on the active model.
func (m *Manager) Complete(ctx context.Context, system, prompt string, maxTokens int) (string, error) {
	client := m.llm
	if client == nil {
		return "", fmt.Errorf("no model configured")
	}
	resp, err := client.Call(ctx, []types.Message{
		types.NewUserMessage(types.TextBlock(prompt)),
	}, llm.CallOptions{System: system, NoTools: true, Stateless: true, MaxTokens: maxTokens})
	if err != nil {
		return "", err
	}
	return types.ExtractText(resp.Content), nil
}

// Resolve returns the active chat, creating one if needed, with messages loaded.
func (m *Manager) Resolve() (*store.Chat, error) {
	ch, err := m.loadOrCreateActiveChat()
	if err != nil {
		return nil, err
	}
	if err := ch.LoadMessages(); err != nil {
		return nil, fmt.Errorf("load messages: %w", err)
	}
	return ch, nil
}

// ActiveID returns the id of the active chat ("" if none is mapped yet).
func (m *Manager) ActiveID() string {
	id, err := m.store.GetActiveChatID()
	if err != nil {
		return ""
	}
	return id
}

// Get loads any chat by full id (messages are NOT loaded).
func (m *Manager) Get(id string) (*store.Chat, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, ErrNotFound
	}
	ch, err := m.store.LoadChat(id)
	if err != nil || ch == nil {
		return nil, ErrNotFound
	}
	return ch, nil
}

// Project is the binding applied to a chat. The zero value means "no project".
type Project struct {
	ID   string
	Slug string
	Hash string
}

func (p Project) bound() bool { return strings.TrimSpace(p.Slug) != "" }

func applyProject(ch *store.Chat, p Project) {
	if p.bound() {
		ch.Mode = modeProject
		ch.ProjectSlug = p.Slug
		ch.ProjectID = p.ID
		ch.ProjectHash = p.Hash
		return
	}
	ch.Mode = modeChat
	ch.ProjectSlug = ""
	ch.ProjectID = ""
	ch.ProjectHash = ""
}

// GenerateFirstTitle asks the LLM to generate a short title (≤10 words) for
// a brand-new chat from the user's first message. It only runs when the chat
// has no title yet and the user hasn't manually renamed it (TitleLocked == false).
// Returns the generated title (already truncated to 10 words) or "" on failure.
func (m *Manager) GenerateFirstTitle(ctx context.Context, ch *store.Chat, firstUserMsg string) string {
	if ch == nil || ch.TitleLocked || m.llm == nil {
		return ""
	}
	firstUserMsg = strings.TrimSpace(firstUserMsg)
	if firstUserMsg == "" {
		return ""
	}

	prompt := `Generate a short, clear title (max 10 words) for a chat conversation based on this first user message. Return only the title, no quotes, no punctuation at the end, no explanation.

Message: ` + firstUserMsg

	resp, err := m.llm.Call(ctx, []types.Message{
		types.NewUserMessage(types.TextBlock(prompt)),
	}, llm.CallOptions{Optional: true,
		System:    "You generate concise chat titles. Max 10 words. No quotes, no trailing punctuation, no explanation.",
		NoTools:   true,
		MaxTokens: 40,
	})
	if err != nil {
		log.Error().Err(err).Str("chat", ch.ID).Msg("chat: first-title generation failed")
		return ""
	}

	title := strings.TrimSpace(types.ExtractText(resp.Content))
	title = strings.ReplaceAll(title, "\n", " ")
	title = strings.Trim(title, "\"'")

	// Enforce ≤10 words by taking the first 10.
	words := strings.Fields(title)
	if len(words) > 10 {
		words = words[:10]
		title = strings.Join(words, " ")
	}

	if title == "" {
		return ""
	}

	ch.Title = TruncTitle(title)
	if err := ch.Save(); err != nil {
		log.Error().Err(err).Str("chat", ch.ID).Msg("chat: failed to save first title")
		return ""
	}
	log.Info().Str("chat", ch.ID).Str("title", ch.Title).Msg("chat: first title generated")
	return ch.Title
}

// Reset force-closes the current chat and creates a new general chat
// (kept for callers that do not care about projects).
func (m *Manager) Reset(ctx context.Context) error {
	_, _, err := m.Start(ctx, Project{})
	return err
}

// Start makes a fresh chat the active one, optionally bound to a project.
//
// If the active chat is still empty it is re-used (and re-bound) instead of
// leaving an orphaned empty chat behind — the same behaviour ChatGPT/Claude
// have when you click "New chat" on an untouched conversation.
// reused reports whether that happened.
func (m *Manager) Start(ctx context.Context, p Project) (ch *store.Chat, reused bool, err error) {
	if cur, cerr := m.loadOrCreateActiveChat(); cerr == nil && cur != nil {
		if !cur.HasMessages() {
			applyProject(cur, p)
			cur.Status = "active"
			cur.EndedAt = time.Time{}
			if err := cur.Save(); err != nil {
				return nil, false, err
			}
			return cur, true, nil
		}
		if err := m.Close(ctx, cur); err != nil {
			log.Error().Err(err).Str("chat", cur.ID).Msg("chat: failed to close chat on new")
		}
	}
	nc := m.store.NewChat()
	applyProject(nc, p)
	if err := nc.Save(); err != nil {
		return nil, false, err
	}
	if err := m.store.SetActiveChatID(nc.ID); err != nil {
		return nil, false, err
	}
	return nc, false, nil
}

// Switch makes an existing chat the active one (re-opening it if it was
// closed) and returns it with messages loaded. The previously active chat is
// closed (summarised) when it has content.
func (m *Manager) Switch(ctx context.Context, id string) (*store.Chat, error) {
	target, err := m.Get(id)
	if err != nil {
		return nil, err
	}
	curID := m.ActiveID()
	if curID != "" && curID != target.ID {
		if cur, cerr := m.store.LoadChat(curID); cerr == nil && cur != nil && cur.HasMessages() && cur.Status == "active" {
			if err := m.Close(ctx, cur); err != nil {
				log.Error().Err(err).Str("chat", cur.ID).Msg("chat: failed to close previous chat on switch")
			}
		}
	}
	if target.Status != "active" {
		target.Status = "active"
		target.EndedAt = time.Time{}
		if err := target.Save(); err != nil {
			return nil, err
		}
	}
	if curID != target.ID {
		if err := m.store.SetActiveChatID(target.ID); err != nil {
			return nil, err
		}
	}
	if err := target.LoadMessages(); err != nil {
		return nil, fmt.Errorf("load messages: %w", err)
	}
	return target, nil
}

// Bind moves a chat into a project (or out of it when p is the zero value).
func (m *Manager) Bind(id string, p Project) (*store.Chat, error) {
	ch, err := m.Get(id)
	if err != nil {
		return nil, err
	}
	applyProject(ch, p)
	if err := ch.Save(); err != nil {
		return nil, err
	}
	return ch, nil
}

// Delete permanently removes a chat and its messages. When the chat was the
// active one, a fresh general chat becomes active so the mapping never points
// at a missing chat; wasActive reports that.
func (m *Manager) Delete(id string) (wasActive bool, err error) {
	ch, err := m.Get(id)
	if err != nil {
		return false, err
	}
	wasActive = ch.ID == m.ActiveID()
	// Mark first so an in-flight background summary cannot re-save the chat.
	m.markDeleted(ch.ID)
	if err := m.store.DeleteChat(ch.ID); err != nil {
		m.unmarkDeleted(ch.ID)
		return false, fmt.Errorf("delete chat: %w", err)
	}
	if wasActive {
		if _, err := m.createAndMap(); err != nil {
			return true, fmt.Errorf("chat deleted, but starting a new one failed: %w", err)
		}
	}
	return wasActive, nil
}

// Rename sets a user-chosen title; the background summariser will not
// overwrite it afterwards.
func (m *Manager) Rename(id, title string) (*store.Chat, error) {
	title = strings.TrimSpace(strings.ReplaceAll(title, "\n", " "))
	if title == "" {
		return nil, errors.New("title is empty")
	}
	ch, err := m.Get(id)
	if err != nil {
		return nil, err
	}
	ch.Title = TruncTitle(title)
	ch.TitleLocked = true
	if err := ch.Save(); err != nil {
		return nil, err
	}
	return ch, nil
}

func (m *Manager) createAndMap() (*store.Chat, error) {
	ch := m.store.NewChat()
	if err := ch.Save(); err != nil {
		return nil, err
	}
	if err := m.store.SetActiveChatID(ch.ID); err != nil {
		return nil, err
	}
	return ch, nil
}

func (m *Manager) loadOrCreateActiveChat() (*store.Chat, error) {
	chatID, err := m.store.GetActiveChatID()
	if err == nil && chatID != "" {
		ch, err := m.store.LoadChat(chatID)
		if err == nil && ch.Status == "active" {
			return ch, nil
		}
	}
	return m.createAndMap()
}
