package core

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/gemechischala/awaki/internal/channel"
	"github.com/gemechischala/awaki/internal/uikit"
)

// pageSize is the number of rows every dynamic list shows per page. The
// items are numbered in the message text and picked with one row of number
// buttons, so a page costs one button row, not one row per item.
const pageSize = 8

// safeData degrades callback data over Telegram's 64-byte limit to a no-op
// instead of letting ButtonRow cut it silently.
func safeData(s string) string {
	if len(s) > maxCallbackBytes {
		return "ui:noop"
	}
	return s
}

// pagerRows builds the numbered window row (5+ pages) and the control row
// ⏮ ◀ n/N ▶ ⏭ for a list. Prev on the first page goes to the last page, Next
// on the last page goes to the first, and the double arrows jump
// uikit.JumpSize pages (also wrapping). Nil for a single page.
func pagerRows(page, pages int, route uikit.Route) [][]channel.Button {
	if pages <= 1 {
		return nil
	}
	page = uikit.Clamp(page, pages)
	conv := func(cells []uikit.Cell) []channel.Button {
		out := make([]channel.Button, 0, len(cells))
		for _, c := range cells {
			b := channel.Button{Text: c.Label}
			switch c.Kind {
			case uikit.CellGo:
				b.CallbackData = safeData(route.Data(c.Page))
			case uikit.CellCurrent:
				b.CallbackData = cb("noop")
			default: // jump prompt
				b.CallbackData = safeData(route.JumpData(page, pages))
			}
			out = append(out, b)
		}
		return out
	}
	var rows [][]channel.Button
	if w := uikit.Window(page, pages); len(w) > 0 {
		rows = append(rows, conv(w))
	}
	return append(rows, conv(uikit.Nav(page, pages)))
}

// pageNav is the legacy helper used by pickers: it derives the route
// template from data(page) so every existing list gets wrap-around paging.
func pageNav(page, pages int, data func(int) string) [][]channel.Button {
	const probe = 987654321
	tmpl := strings.TrimPrefix(strings.Replace(data(probe), strconv.Itoa(probe), uikit.Placeholder, 1), "ui:")
	return pagerRows(page, pages, uikit.Route(tmpl))
}

// numberRow is one row of number buttons (global item numbers) that open the
// item with the given callback data.
func numberRow(first int, data []string) []channel.Button {
	row := make([]channel.Button, 0, len(data))
	for i, d := range data {
		row = append(row, channel.Button{Text: strconv.Itoa(first + i), CallbackData: safeData(d)})
	}
	return row
}

// matchQuery is a case-insensitive "all words appear" match over fields.
func matchQuery(q string, fields ...string) bool {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return true
	}
	hay := strings.ToLower(strings.Join(fields, " "))
	for _, w := range strings.Fields(q) {
		if !strings.Contains(hay, w) {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// Per-user list state (search text, filters, last page) so that Back from a
// detail screen returns to the same page and filter instead of page 1.
// ---------------------------------------------------------------------------

type listState struct {
	Query    string // free-text search
	Provider string // models: provider id filter
	Caps     string // models: letters t(ools) v(ision) i(mage-gen)
	Sort     string // projects: "" recent | name | size
	Mode     string // chats: "" open | manage
	Page     int    // last rendered page (0-based)
}

type listStates struct {
	mu sync.Mutex
	m  map[string]listState
}

func listKey(msg channel.Message, list string) string {
	return fmt.Sprintf("%d|%s", wizKey(msg), list)
}

func (e *Engine) listGet(msg channel.Message, list string) listState {
	e.lists.mu.Lock()
	defer e.lists.mu.Unlock()
	return e.lists.m[listKey(msg, list)]
}

func (e *Engine) listUpdate(msg channel.Message, list string, fn func(*listState)) listState {
	e.lists.mu.Lock()
	defer e.lists.mu.Unlock()
	if e.lists.m == nil {
		e.lists.m = map[string]listState{}
	}
	k := listKey(msg, list)
	st := e.lists.m[k]
	fn(&st)
	e.lists.m[k] = st
	return st
}

// rememberPage records the page a list was last shown on.
func (e *Engine) rememberPage(msg channel.Message, list string, page int) {
	e.listUpdate(msg, list, func(s *listState) { s.Page = page })
}

// pageArg returns the page in parts[i], or the remembered page when the
// callback carries none (Back buttons use "ui:<list>" with no page).
func (e *Engine) pageArg(msg channel.Message, list string, parts []string, i int) int {
	if len(parts) > i {
		return parsePage(parts[i])
	}
	return e.listGet(msg, list).Page
}

// ---------------------------------------------------------------------------
// "Go to page" and search prompts
// ---------------------------------------------------------------------------

func (e *Engine) uiPageJumpStart(ctx context.Context, msg channel.Message, data string) {
	cur, pages, route, ok := uikit.ParseJump(data)
	if !ok {
		return
	}
	e.ui.set(wizKey(msg), &uiWizard{Kind: "page_jump", Draft: map[string]string{
		"route": string(route), "pages": strconv.Itoa(pages), "cur": strconv.Itoa(cur),
	}})
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
		Text: fmt.Sprintf("🔢 **Go to page**\n\nSend a number from 1 to %d.\nYou are on page %d.", pages, cur+1),
		Rows: [][]channel.Button{
			{
				{Text: "⏮ First", CallbackData: safeData(route.Data(0))},
				{Text: "Last ⏭", CallbackData: safeData(route.Data(pages - 1))},
			},
			{{Text: "⬅ Back", CallbackData: safeData(route.Data(cur))}},
		},
	})
}

func (e *Engine) wizardPageJump(ctx context.Context, msg channel.Message, w *uiWizard, text string) bool {
	pages, _ := strconv.Atoi(w.Draft["pages"])
	n, err := strconv.Atoi(strings.TrimSpace(text))
	if err != nil || n < 1 || n > pages {
		_ = msg.Reply.SendText(ctx, fmt.Sprintf("Send a page number between 1 and %d.", pages))
		return true
	}
	e.ui.clear(wizKey(msg))
	return e.routeUI(ctx, msg, uikit.Route(w.Draft["route"]).Data(n-1))
}

// uiListSearchStart asks for search text for a list ("providers", "models",
// "skills", "projects", "chats"). arg carries the chat scope token.
func (e *Engine) uiListSearchStart(ctx context.Context, msg channel.Message, list, arg string) {
	e.ui.set(wizKey(msg), &uiWizard{Kind: "list_search", Draft: map[string]string{"list": list, "arg": arg}})
	cur := e.listGet(msg, list).Query
	text := "🔎 **Search " + list + "**\n\nSend part of a name. Several words must all match."
	if cur != "" {
		text += "\nCurrent: " + keep(cur)
	}
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
		Text: text,
		Rows: [][]channel.Button{{
			{Text: "✖ Clear search", CallbackData: cb("lqx", list, arg)},
			{Text: "⬅ Back", CallbackData: cb("lback", list, arg)},
		}},
	})
}

func (e *Engine) wizardListSearch(ctx context.Context, msg channel.Message, w *uiWizard, text string) bool {
	list, arg := w.Draft["list"], w.Draft["arg"]
	e.ui.clear(wizKey(msg))
	q := truncRunes(strings.TrimSpace(text), 60)
	if q == "-" {
		q = ""
	}
	e.listUpdate(msg, list, func(s *listState) { s.Query, s.Page = q, 0 })
	e.renderList(ctx, msg, list, arg, 0)
	return true
}

// uiListClear drops search/filters of a list and shows its first page.
func (e *Engine) uiListClear(ctx context.Context, msg channel.Message, list, arg string) {
	e.ui.clear(wizKey(msg))
	e.listUpdate(msg, list, func(s *listState) { *s = listState{Sort: s.Sort, Mode: s.Mode} })
	e.renderList(ctx, msg, list, arg, 0)
}

// renderList re-renders a list screen by name.
func (e *Engine) renderList(ctx context.Context, msg channel.Message, list, arg string, page int) {
	switch list {
	case "providers":
		e.uiProvidersList(ctx, msg, page)
	case "models":
		e.uiAllModels(ctx, msg, page)
	case "skills":
		e.cmdSkillsList(ctx, msg, page)
	case "projects":
		e.uiProjects(ctx, msg, page)
	case "chats":
		e.uiChats(ctx, msg, parseScope(arg), page)
	default:
		e.uiHome(ctx, msg)
	}
}

// keep marks data (names, ids) so the monospace pass leaves it plain.
func keep(s string) string { return uikit.Keep(mdSafe(s)) }
