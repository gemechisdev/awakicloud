package core

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/gemechischala/awaki/internal/channel"
	"github.com/gemechischala/awaki/internal/providers"
	"github.com/gemechischala/awaki/internal/uikit"
)

const (
	pageSizeFetch   = 20
	fetchTwoColFrom = 10 // pages with fewer items use one button per row
)

var fetchSeq atomic.Int64

// fetchSession is the state of one "Fetch models" picker.
type fetchSession struct {
	SID      string // rejects taps on keyboards from an older fetch
	List     []providers.RemoteModel
	Added    map[string]bool // wire ids already saved on the provider
	Selected map[string]bool
	Query    string
	Page     int
}

func (f *fetchSession) clone() *fetchSession {
	cp := *f
	cp.Selected = make(map[string]bool, len(f.Selected))
	for k, v := range f.Selected {
		cp.Selected[k] = v
	}
	return &cp
}

// visible returns indexes into List that match the search query.
func (f *fetchSession) visible() []int {
	q := strings.ToLower(f.Query)
	var out []int
	for i, m := range f.List {
		if q == "" || strings.Contains(strings.ToLower(m.ID+" "+m.Name), q) {
			out = append(out, i)
		}
	}
	return out
}

func (f *fetchSession) pageItems() (items []int, total, pages int) {
	v := f.visible()
	pages = max(1, (len(v)+pageSizeFetch-1)/pageSizeFetch)
	f.Page = min(max(f.Page, 0), pages-1)
	start := f.Page * pageSizeFetch
	return v[start:min(start+pageSizeFetch, len(v))], len(v), pages
}

// diff lists what Save would change. Models missing upstream are never touched.
func (f *fetchSession) diff() (add []providers.RemoteModel, remove map[string]bool) {
	remove = map[string]bool{}
	for _, m := range f.List {
		switch {
		case f.Selected[m.ID] && !f.Added[m.ID]:
			add = append(add, m)
		case !f.Selected[m.ID] && f.Added[m.ID]:
			remove[m.ID] = true
		}
	}
	return add, remove
}

// middleTrunc keeps both ends, since model ids often differ only in the suffix.
func middleTrunc(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	head := (n - 1) / 2
	return string(r[:head]) + "…" + string(r[len(r)-(n-1-head):])
}

func (e *Engine) uiFetchModels(ctx context.Context, msg channel.Message, providerID string) {
	p, ok := e.providers.GetProvider(providerID)
	if !ok {
		_ = msg.Reply.SendText(ctx, "Provider not found.")
		return
	}
	e.ui.clear(wizKey(msg))
	_ = msg.Reply.SendText(ctx, "🔄 Fetching models from "+p.Name+"…")
	list, err := providers.FetchModels(ctx, p)
	if err != nil {
		e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
			Text: "❌ Could not fetch models.\n" + truncRunes(err.Error(), 300),
			Rows: [][]channel.Button{
				{{Text: "🔁 Retry", CallbackData: "ui:mdlfetch:" + providerID}},
				{{Text: "⬅ Provider", CallbackData: "ui:prv:" + providerID}},
			},
		})
		return
	}
	f := &fetchSession{
		SID:  strconv.FormatInt(fetchSeq.Add(1), 36),
		List: list, Added: map[string]bool{}, Selected: map[string]bool{},
	}
	for _, m := range e.providers.ListModelsByProvider(providerID) {
		f.Added[m.ModelID] = true
		f.Selected[m.ModelID] = true
	}
	w := &uiWizard{Kind: "fetch_models", ProviderID: providerID, Fetch: f}
	e.ui.set(wizKey(msg), w)
	e.uiFetchRender(ctx, msg, w)
}

func (e *Engine) uiFetchRender(ctx context.Context, msg channel.Message, w *uiWizard) {
	f := w.Fetch
	items, total, pages := f.pageItems()
	e.ui.set(wizKey(msg), w)
	add, remove := f.diff()
	selected := 0
	for _, m := range f.List {
		if f.Selected[m.ID] {
			selected++
		}
	}
	text := fmt.Sprintf("📥 Fetch models · %d selected of %d\nTap to select/deselect, then Save. Send text to search.", selected, len(f.List))
	if f.Query != "" {
		text += fmt.Sprintf("\n🔎 «%s»: %d match(es)", uikit.Keep(f.Query), total)
	}

	cols, width := 1, 48
	if len(items) >= fetchTwoColFrom {
		cols, width = 2, 24
	}
	cb := func(parts ...any) string {
		return "ui:fm:" + f.SID + ":" + strings.TrimSuffix(fmt.Sprintln(parts...), "\n")
	}
	var rows [][]channel.Button
	for n, i := range items {
		m := f.List[i]
		mark := "⚪ "
		if f.Selected[m.ID] {
			mark = "✅ "
		}
		b := channel.Button{Text: mark + uikit.Keep(middleTrunc(m.ID, width)), CallbackData: cb("t", i)}
		if n%cols == 0 {
			rows = append(rows, []channel.Button{b})
		} else {
			rows[len(rows)-1] = append(rows[len(rows)-1], b)
		}
	}
	for _, cells := range [][]uikit.Cell{uikit.Window(f.Page, pages), uikit.Nav(f.Page, pages)} {
		var row []channel.Button
		for _, c := range cells {
			b := channel.Button{Text: c.Label, CallbackData: "ui:noop"}
			if c.Kind == uikit.CellGo {
				b.CallbackData = cb("p", c.Page)
			}
			row = append(row, b)
		}
		if len(row) > 0 {
			rows = append(rows, row)
		}
	}
	if len(items) > 0 {
		rows = append(rows, []channel.Button{
			{Text: "☑️ Select page", CallbackData: cb("all")},
			{Text: "⬜ Clear page", CallbackData: cb("none")},
		})
	}
	if f.Query != "" {
		rows = append(rows, []channel.Button{{Text: "✖ Clear search", CallbackData: cb("q")}})
	}
	rows = append(rows, []channel.Button{
		{Text: fmt.Sprintf("💾 Save (+%d −%d)", len(add), len(remove)), CallbackData: cb("save")},
		{Text: "❌ Cancel", CallbackData: cb("x")},
	})
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{Text: text, Rows: rows})
}

// uiFetchAction handles ui:fm:<sid>:<action [arg]>.
func (e *Engine) uiFetchAction(ctx context.Context, msg channel.Message, sid, action string) {
	w := e.ui.get(wizKey(msg))
	fields := strings.Fields(action)
	if w == nil || w.Kind != "fetch_models" || w.Fetch == nil || w.Fetch.SID != sid || len(fields) == 0 {
		_ = msg.Reply.SendText(ctx, "This list has expired. Open the provider and tap Fetch models again.")
		return
	}
	f, arg := w.Fetch, 0
	if len(fields) > 1 {
		arg = parsePage(fields[1])
	}
	switch fields[0] {
	case "t":
		if arg < len(f.List) {
			id := f.List[arg].ID
			f.Selected[id] = !f.Selected[id]
		}
	case "p":
		f.Page = arg
	case "all", "none":
		items, _, _ := f.pageItems()
		for _, i := range items {
			f.Selected[f.List[i].ID] = fields[0] == "all"
		}
	case "q":
		f.Query, f.Page = "", 0
	case "x":
		e.ui.clear(wizKey(msg))
		e.uiProviderDetail(ctx, msg, w.ProviderID, 0)
		return
	case "save":
		add, remove := f.diff()
		added, removed, err := e.providers.SyncModels(w.ProviderID, add, remove)
		e.ui.clear(wizKey(msg))
		note := fmt.Sprintf("✅ Models saved: %d added, %d removed.", added, removed)
		if err != nil {
			note = "Save failed: " + err.Error()
		} else if added+removed > 0 {
			if err := e.reloadLLM(); err != nil {
				note += "\nNo model reloaded: " + err.Error()
			}
		}
		_ = msg.Reply.SendText(ctx, note)
		e.uiProviderDetail(ctx, msg, w.ProviderID, 0)
		return
	}
	e.uiFetchRender(ctx, msg, w)
}
