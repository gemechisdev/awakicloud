package core

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/gemechischala/awaki/internal/channel"
	"github.com/gemechischala/awaki/internal/providers"
	"github.com/gemechischala/awaki/internal/uikit"
)

func ctxLabel(n int) string {
	switch {
	case n >= 1_000_000 && n%1_000_000 == 0:
		return fmt.Sprintf("%dM", n/1_000_000)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1000:
		return fmt.Sprintf("%dK", n/1000)
	case n > 0:
		return strconv.Itoa(n)
	}
	return ""
}

// capBadges is the compact capability string of a model: 🛠 tools, 👁 vision,
// 🖼 image generation.
func capBadges(m providers.Model) string {
	var out []string
	if m.Capabilities.Tools {
		out = append(out, "🛠")
	}
	if m.Capabilities.Images {
		out = append(out, "👁")
	}
	if m.Capabilities.ImageGeneration {
		out = append(out, "🖼")
	}
	return strings.Join(out, " ")
}

// modelMeta is the grey second line of a model entry.
func modelMeta(m providers.Model, provider string) string {
	var meta []string
	if provider != "" {
		meta = append(meta, keep(truncRunes(provider, 24)))
	}
	if c := ctxLabel(m.ContextWindow); c != "" {
		meta = append(meta, c+" ctx")
	}
	if b := capBadges(m); b != "" {
		meta = append(meta, b)
	}
	if len(meta) == 0 {
		return "no details"
	}
	return strings.Join(meta, " · ")
}

// titledRows records section titles for a rich screen while rows are built.
type titledRows struct {
	rows   [][]channel.Button
	titles map[int]string
}

func (t *titledRows) add(title string, row ...[]channel.Button) {
	if t.titles == nil {
		t.titles = map[int]string{}
	}
	if title != "" {
		t.titles[len(t.rows)] = title
	}
	for _, r := range row {
		if len(r) > 0 {
			t.rows = append(t.rows, r)
		}
	}
}

func (e *Engine) uiProvidersList(ctx context.Context, msg channel.Message, page int) {
	e.ui.clear(wizKey(msg))
	all := e.providers.ListProviders()
	if len(all) == 0 {
		e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
			Text: "⚙ Settings › 🔌 **AI Providers**\n\nNo providers yet. Add one to connect an LLM.",
			Rows: [][]channel.Button{
				{{Text: "➕ Add Provider", CallbackData: "ui:prvadd"}},
				{{Text: "⬅ Settings", CallbackData: "ui:settings"}, {Text: "🏠 Home", CallbackData: "ui:home"}},
			},
		})
		return
	}
	st := e.listGet(msg, "providers")
	var list []providers.Provider
	for _, p := range all {
		if matchQuery(st.Query, p.Name, p.BaseURL, p.Protocol.DisplayName()) {
			list = append(list, p)
		}
	}
	start, end, pages, page := uikit.Bounds(len(list), pageSize, page)
	e.rememberPage(msg, "providers", page)
	activePID := ""
	if _, p, err := e.providers.ActivePair(); err == nil {
		activePID = p.ID
	}

	var b strings.Builder
	fmt.Fprintf(&b, "⚙ Settings › 🔌 **AI Providers**\n\n%s", plural(len(list), "provider", "providers"))
	if pages > 1 {
		fmt.Fprintf(&b, " · page %d/%d", page+1, pages)
	}
	b.WriteString(" · ✅ = active\n" + healthLegend)
	if st.Query != "" {
		fmt.Fprintf(&b, "\n🔎 «%s»", keep(st.Query))
	}
	b.WriteString("\n")
	var ids []string
	if len(list) == 0 {
		b.WriteString("\nNo provider matches your search.")
	}
	for i, p := range list[start:end] {
		mark := ""
		if p.ID == activePID {
			mark = " ✅"
		}
		key := "🔑 key set"
		if strings.TrimSpace(p.APIKey) == "" {
			key = "⚠ no key"
		}
		meta := []string{p.Protocol.DisplayName(), plural(len(e.providers.ListModelsByProvider(p.ID)), "model", "models"), key}
		if p.RateLimit != "" {
			meta = append(meta, keep(p.RateLimit))
		}
		fmt.Fprintf(&b, "\n%d. **%s**%s\n   %s", start+i+1, keep(truncRunes(p.Name, 40)), mark, strings.Join(meta, " · "))
		ids = append(ids, "ui:prv:"+p.ID)
	}
	if len(ids) > 0 {
		b.WriteString("\n\nTap a number to manage a provider.")
	}

	var t titledRows
	t.add("Actions", []channel.Button{
		{Text: "➕ Add provider", CallbackData: "ui:prvadd"},
		{Text: "🔎 Search", CallbackData: cb("lq", "providers")},
		{Text: "🧠 All models", CallbackData: "ui:models:0"},
	})
	if st.Query != "" {
		t.add("", []channel.Button{{Text: "✖ Clear search", CallbackData: cb("lqx", "providers")}})
	}
	if len(ids) > 0 {
		t.add("Pick a provider", numberRow(start+1, ids))
	}
	t.add("Pages", pagerRows(page, pages, "providers:{}")...)
	t.add("Go to", []channel.Button{{Text: "⬅ Settings", CallbackData: "ui:settings"}, {Text: "🏠 Home", CallbackData: "ui:home"}})
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{Text: b.String(), Rows: t.rows, RowTitles: t.titles})
}

func (e *Engine) uiProviderDetail(ctx context.Context, msg channel.Message, id string, modelPage int) {
	p, ok := e.providers.GetProvider(id)
	if !ok {
		_ = msg.Reply.SendText(ctx, "Provider not found.")
		e.uiProvidersList(ctx, msg, 0)
		return
	}
	models := e.providers.ListModelsByProvider(id)
	var b strings.Builder
	b.WriteString(fmt.Sprintf("🔹 Provider: %s\n\n", keep(p.Name)))
	b.WriteString(fmt.Sprintf("Protocol: %s\n", p.Protocol.DisplayName()))
	b.WriteString(fmt.Sprintf("Base URL: %s\n", keep(p.BaseURL)))
	b.WriteString(fmt.Sprintf("API key: %s\n", keep(providers.MaskKey(p.APIKey))))
	limit := p.RateLimit
	if limit == "" {
		limit = "unlimited"
	}
	b.WriteString("Rate limit: " + keep(limit) + "\n\n")
	b.WriteString(healthLegend + "\n\n")
	b.WriteString(fmt.Sprintf("Models (%d):", len(models)))

	rows := [][]channel.Button{{
		{Text: "✏️ Edit", CallbackData: "ui:prvedit:" + id},
		{Text: "🗑 Delete", CallbackData: "ui:prvdelc:" + id},
	}}

	total := len(models)
	if total == 0 {
		b.WriteString("\n(none yet)")
	} else {
		if modelPage < 0 { // Back from a model: return to the page it was opened from
			modelPage = e.listGet(msg, "prvm:"+id).Page
		}
		start, end, pages, mp := uikit.Bounds(total, pageSize, modelPage)
		e.rememberPage(msg, "prvm:"+id, mp)
		if pages > 1 {
			fmt.Fprintf(&b, " page %d/%d", mp+1, pages)
		}
		active := e.providers.ActiveModelID()
		var ids []string
		for i, m := range models[start:end] {
			mark := ""
			if m.ID == active {
				mark = " ✅"
			}
			fmt.Fprintf(&b, "\n%d. **%s**%s\n   %s", start+i+1, keep(truncRunes(m.DisplayName, 40)), mark, modelMeta(m, ""))
			b.WriteString(e.healthLine(m))
			ids = append(ids, "ui:mdl:"+m.ID)
		}
		rows = append(rows, numberRow(start+1, ids))
		rows = append(rows, pagerRows(mp, pages, uikit.Route("prvpage:"+id+":{}"))...)
	}
	rows = append(rows,
		[]channel.Button{{Text: "➕ Add Model", CallbackData: "ui:mdladd:" + id}, {Text: "📥 Fetch Models", CallbackData: "ui:mdlfetch:" + id}},
		[]channel.Button{{Text: "⬅ Providers", CallbackData: "ui:providers"}, {Text: "🏠 Home", CallbackData: "ui:home"}},
	)
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{Text: b.String(), Rows: rows})
}

func (e *Engine) uiConfirmDeleteProvider(ctx context.Context, msg channel.Message, id string) {
	p, ok := e.providers.GetProvider(id)
	if !ok {
		_ = msg.Reply.SendText(ctx, "Provider not found.")
		return
	}
	n := len(e.providers.ListModelsByProvider(id))
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
		Text: fmt.Sprintf("⚠️ Delete provider «%s»?\n\nRemoves the provider and its %d model(s). Cannot be undone.", keep(p.Name), n),
		Rows: [][]channel.Button{{
			{Text: "🔴 Yes, Delete", CallbackData: "ui:prvdel:" + id},
			{Text: "🔵 No, Cancel", CallbackData: "ui:prv:" + id},
		}},
	})
}

func (e *Engine) uiStartAddProvider(ctx context.Context, msg channel.Message) {
	e.ui.set(wizKey(msg), &uiWizard{Kind: "add_provider", Step: "name", Draft: map[string]string{}})
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
		Text: "➕ Add Provider — step 1/4\n\nSend the provider display name.\nExample: OpenRouter",
		Rows: [][]channel.Button{{{Text: "❌ Cancel", CallbackData: "ui:providers"}}},
	})
}

func (e *Engine) uiStartEditProvider(ctx context.Context, msg channel.Message, id string) {
	p, ok := e.providers.GetProvider(id)
	if !ok {
		_ = msg.Reply.SendText(ctx, "Provider not found.")
		return
	}
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
		Text: fmt.Sprintf("✏️ Edit «%s»\n\nChoose a field. API keys are never shown in full.", keep(p.Name)),
		Rows: [][]channel.Button{
			{{Text: "Name", CallbackData: "ui:prvf:" + id + ":name"}},
			{{Text: "Base URL", CallbackData: "ui:prvf:" + id + ":base_url"}},
			{{Text: "Protocol", CallbackData: "ui:prvf:" + id + ":protocol"}},
			{{Text: "API Key", CallbackData: "ui:prvf:" + id + ":api_key"}},
			{{Text: "⏱ Rate limit", CallbackData: "ui:prvf:" + id + ":rate_limit"}},
			{{Text: "⬅ Back", CallbackData: "ui:prv:" + id}},
		},
	})
}

func (e *Engine) uiEditProviderField(ctx context.Context, msg channel.Message, id, field string) {
	if field == "protocol" {
		var rows [][]channel.Button
		for _, p := range providers.AllProtocols() {
			rows = append(rows, []channel.Button{{
				Text: p.DisplayName(), CallbackData: "ui:prvproto:" + id + ":" + protocolShort(p),
			}})
		}
		rows = append(rows, []channel.Button{{Text: "⬅ Back", CallbackData: "ui:prvedit:" + id}})
		e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{Text: "Select API protocol:", Rows: rows})
		return
	}
	e.ui.set(wizKey(msg), &uiWizard{Kind: "edit_provider", Step: field, ProviderID: id, Field: field, Draft: map[string]string{}})
	prompt := map[string]string{
		"name": "Send the new provider name.", "base_url": "Send the new base URL.",
		"api_key":    "Send the new API key (stored securely, never logged in full).",
		"rate_limit": "Send the request limit, e.g. 1/min, 10/min or 60/min, 1000/day.\nUnits: sec, min, hour, day, month. Send off for unlimited.",
	}[field]
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
		Text: "✏️ " + prompt + "\n\nSend /cancel to abort.",
		Rows: [][]channel.Button{{{Text: "❌ Cancel", CallbackData: "ui:prv:" + id}}},
	})
}

func (e *Engine) uiModelDetail(ctx context.Context, msg channel.Message, id string) {
	m, ok := e.providers.GetModel(id)
	if !ok {
		_ = msg.Reply.SendText(ctx, "Model not found.")
		return
	}
	p, _ := e.providers.GetProvider(m.ProviderID)
	mark := ""
	if e.providers.ActiveModelID() == id {
		mark = " ✅ active"
	}
	cw := m.ContextWindow
	if cw == 0 {
		cw = 250000
	}
	imgGenMark := ""
	if e.providers.ImageGenModelID() == id {
		imgGenMark = " · 🖼 fallback"
	}
	text := fmt.Sprintf("🤖 Model: %s%s%s\n\nWire ID: %s\nProvider: %s\nContext: %d\nTools: %v · Vision: %v · ImgGen: %v · Stream: %v",
		keep(m.DisplayName), mark, imgGenMark, keep(m.ModelID), keep(p.Name), cw,
		m.Capabilities.Tools, m.Capabilities.Images, m.Capabilities.ImageGeneration, m.Capabilities.Streaming)
	text += "\n\n" + e.healthDetail(m)
	rows := [][]channel.Button{
		{{Text: "🟢 Use this model", CallbackData: "ui:mdlsel:" + id}},
		{{Text: "🧪 Test now", CallbackData: "ui:mdltest:" + id}},
		{{Text: "✏️ Display name", CallbackData: "ui:mdlf:" + id + ":display"}},
		{{Text: "✏️ Model ID", CallbackData: "ui:mdlf:" + id + ":model_id"}},
		{{Text: "✏️ Context length", CallbackData: "ui:mdlf:" + id + ":context"}},
		{
			{Text: toggleLabel("Tools", m.Capabilities.Tools), CallbackData: "ui:mdltog:" + id + ":tools"},
			{Text: toggleLabel("Vision", m.Capabilities.Images), CallbackData: "ui:mdltog:" + id + ":images"},
		},
		{
			{Text: toggleLabel("ImgGen", m.Capabilities.ImageGeneration), CallbackData: "ui:mdltog:" + id + ":imggen"},
			{Text: toggleLabel("Stream", m.Capabilities.Streaming), CallbackData: "ui:mdltog:" + id + ":stream"},
		},
		{{Text: "🖼 Set as image-gen fallback", CallbackData: "ui:imggen:" + id}},
		{{Text: "🗑 Delete Model", CallbackData: "ui:mdldelc:" + id}},
		{{Text: "⬅ Provider", CallbackData: "ui:prv:" + m.ProviderID}, {Text: "🧠 Models", CallbackData: "ui:models"}},
	}
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{Text: text, Rows: rows})
}

func toggleLabel(name string, on bool) string {
	if on {
		return "🟢 " + name
	}
	return "⚪ " + name
}

func (e *Engine) uiConfirmDeleteModel(ctx context.Context, msg channel.Message, id string) {
	m, ok := e.providers.GetModel(id)
	if !ok {
		_ = msg.Reply.SendText(ctx, "Model not found.")
		return
	}
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
		Text: fmt.Sprintf("⚠️ Delete model «%s»?\n\nThis cannot be undone.", keep(m.DisplayName)),
		Rows: [][]channel.Button{{
			{Text: "🔴 Yes, Delete", CallbackData: "ui:mdldel:" + id},
			{Text: "🔵 No, Cancel", CallbackData: "ui:mdl:" + id},
		}},
	})
}

func (e *Engine) uiStartAddModel(ctx context.Context, msg channel.Message, providerID string) {
	if _, ok := e.providers.GetProvider(providerID); !ok {
		_ = msg.Reply.SendText(ctx, "Provider not found.")
		return
	}
	e.ui.set(wizKey(msg), &uiWizard{Kind: "add_model", Step: "model_id", ProviderID: providerID, Draft: map[string]string{}})
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
		Text: "➕ Add Model — step 1/3\n\nSend the wire model ID the API expects.\nExample: anthropic/claude-sonnet-4.6",
		Rows: [][]channel.Button{{{Text: "❌ Cancel", CallbackData: "ui:prv:" + providerID}}},
	})
}

func (e *Engine) uiAllModels(ctx context.Context, msg channel.Message, page int) {
	e.ui.clear(wizKey(msg))
	all := e.providers.ListModels()
	if len(all) == 0 {
		e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
			Text: "⚙ Settings › 🧠 **Models**\n\nNo models yet.\nAdd a provider first, then add models under it.",
			Rows: [][]channel.Button{
				{{Text: "🔌 Providers", CallbackData: "ui:providers"}},
				{{Text: "⬅ Settings", CallbackData: "ui:settings"}, {Text: "🏠 Home", CallbackData: "ui:home"}},
			},
		})
		return
	}
	st := e.listGet(msg, "models")
	pnames := map[string]string{}
	for _, p := range e.providers.ListProviders() {
		pnames[p.ID] = p.Name
	}
	var list []providers.Model
	for _, m := range all {
		switch {
		case st.Provider != "" && m.ProviderID != st.Provider:
			continue
		case strings.Contains(st.Caps, "t") && !m.Capabilities.Tools:
			continue
		case strings.Contains(st.Caps, "v") && !m.Capabilities.Images:
			continue
		case strings.Contains(st.Caps, "i") && !m.Capabilities.ImageGeneration:
			continue
		case strings.Contains(st.Caps, "h") && !e.isWorking(m):
			continue
		case !matchQuery(st.Query, m.DisplayName, m.ModelID, pnames[m.ProviderID]):
			continue
		}
		list = append(list, m)
	}
	active := e.providers.ActiveModelID()
	start, end, pages, page := uikit.Bounds(len(list), pageSize, page)
	e.rememberPage(msg, "models", page)
	filtered := st.Provider != "" || st.Caps != "" || st.Query != ""

	var b strings.Builder
	fmt.Fprintf(&b, "⚙ Settings › 🧠 **Models**\n\n%s", plural(len(list), "model", "models"))
	if filtered {
		fmt.Fprintf(&b, " of %d", len(all))
	}
	if pages > 1 {
		fmt.Fprintf(&b, " · page %d/%d", page+1, pages)
	}
	b.WriteString(" · ✅ = active")
	if filtered {
		var f []string
		if st.Provider != "" {
			f = append(f, "🔌 "+keep(pnames[st.Provider]))
		}
		for _, c := range []struct{ k, label string }{{"t", "🛠 tools"}, {"v", "👁 vision"}, {"i", "🖼 image-gen"}, {"h", "🟢 working"}} {
			if strings.Contains(st.Caps, c.k) {
				f = append(f, c.label)
			}
		}
		if st.Query != "" {
			f = append(f, "🔎 «"+keep(st.Query)+"»")
		}
		b.WriteString("\nFilter: " + strings.Join(f, " · "))
	}
	b.WriteString("\n")
	var ids []string
	if len(list) == 0 {
		b.WriteString("\nNo model matches the filters.")
	}
	for i, m := range list[start:end] {
		mark := ""
		if m.ID == active {
			mark = " ✅"
		}
		fmt.Fprintf(&b, "\n%d. **%s**%s\n   %s", start+i+1, keep(truncRunes(m.DisplayName, 40)), mark, modelMeta(m, pnames[m.ProviderID]))
		b.WriteString(e.healthLine(m))
		ids = append(ids, "ui:mdl:"+m.ID)
	}
	if len(ids) > 0 {
		b.WriteString("\n\nTap a number to open a model. 🔎 searches name, id and provider.")
	}

	chip := func(label string, on bool, data string) channel.Button {
		if on {
			label = "● " + label
		}
		return channel.Button{Text: label, CallbackData: data}
	}
	provLabel := "🔌 All providers ▾"
	if st.Provider != "" {
		provLabel = "🔌 " + keep(truncRunes(pnames[st.Provider], 14)) + " ▾"
	}
	var t titledRows
	t.add("Filter", []channel.Button{
		{Text: provLabel, CallbackData: "ui:mpick:0"},
		chip("🛠", strings.Contains(st.Caps, "t"), cb("mf", "t")),
		chip("👁", strings.Contains(st.Caps, "v"), cb("mf", "v")),
		chip("🖼", strings.Contains(st.Caps, "i"), cb("mf", "i")),
		chip("🟢", strings.Contains(st.Caps, "h"), cb("mf", "h")),
		{Text: "🔎", CallbackData: cb("lq", "models")},
	})
	var quick []channel.Button
	if am, ok := e.providers.GetModel(active); ok && active != "" {
		quick = append(quick, channel.Button{Text: "★ " + keep(truncRunes(am.DisplayName, 24)), CallbackData: "ui:mdl:" + active})
	}
	if filtered {
		quick = append(quick, channel.Button{Text: "✖ Clear filters", CallbackData: cb("lqx", "models")})
	}
	t.add("Quick picks", quick)
	if len(ids) > 0 {
		t.add("Pick a model", numberRow(start+1, ids))
	}
	t.add("Pages", pagerRows(page, pages, "models:{}")...)
	t.add("Go to", []channel.Button{
		{Text: "⬅ Settings", CallbackData: "ui:settings"},
		{Text: "🔌 Providers", CallbackData: "ui:providers"},
		{Text: "🏠 Home", CallbackData: "ui:home"},
	})
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{Text: b.String(), Rows: t.rows, RowTitles: t.titles})
}

// uiModelProviderPicker chooses the provider filter of the models list.
func (e *Engine) uiModelProviderPicker(ctx context.Context, msg channel.Message, page int) {
	provs := e.providers.ListProviders()
	start, end, pages, page := uikit.Bounds(len(provs), pageSize, page)
	st := e.listGet(msg, "models")
	var b strings.Builder
	b.WriteString("⚙ Settings › 🧠 **Models** › 🔌 **Provider**\n\nShow models of one provider.")
	if pages > 1 {
		fmt.Fprintf(&b, " · page %d/%d", page+1, pages)
	}
	b.WriteString("\n")
	var ids []string
	for i, p := range provs[start:end] {
		mark := ""
		if p.ID == st.Provider {
			mark = " ●"
		}
		fmt.Fprintf(&b, "\n%d. **%s**%s\n   %s", start+i+1, keep(truncRunes(p.Name, 40)), mark,
			plural(len(e.providers.ListModelsByProvider(p.ID)), "model", "models"))
		ids = append(ids, "ui:mp:"+p.ID)
	}
	var t titledRows
	t.add("", []channel.Button{{Text: "🌐 All providers", CallbackData: "ui:mp:-"}})
	if len(ids) > 0 {
		t.add("Pick a provider", numberRow(start+1, ids))
	}
	t.add("Pages", pagerRows(page, pages, "mpick:{}")...)
	t.add("Go to", []channel.Button{{Text: "⬅ Models", CallbackData: "ui:models"}, {Text: "🏠 Home", CallbackData: "ui:home"}})
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{Text: b.String(), Rows: t.rows, RowTitles: t.titles})
}

func (e *Engine) uiEditModelField(ctx context.Context, msg channel.Message, id, field string) {
	e.ui.set(wizKey(msg), &uiWizard{Kind: "edit_model", Step: field, ModelID: id, Field: field, Draft: map[string]string{}})
	prompts := map[string]string{
		"display": "Send the new display name.", "model_id": "Send the new wire model ID.",
		"context": "Send context window size as a number (e.g. 250000).",
	}
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
		Text: "✏️ " + prompts[field] + "\n\nSend /cancel to abort.",
		Rows: [][]channel.Button{{{Text: "❌ Cancel", CallbackData: "ui:mdl:" + id}}},
	})
}

func atoiDefault(s string, def int) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n <= 0 {
		return def
	}
	return n
}
