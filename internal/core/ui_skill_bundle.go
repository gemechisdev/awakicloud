package core

// Visual bundle builder for /skills. Callbacks are "ui:skb<action>:…"; the
// pick list is snapshotted in the wizard and addressed by index, so long skill
// names never exceed Telegram's 64-byte callback limit.

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/gemechischala/awaki/internal/channel"
	skillpkg "github.com/gemechischala/awaki/internal/skills"
	"github.com/gemechischala/awaki/internal/uikit"
)

const (
	wizSkillPick = "skill_bundle"
	wizSkillDesc = "skill_desc"
	maxTargets   = 8
)

func isSkillWizard(kind string) bool { return kind == wizSkillPick || kind == wizSkillDesc }

func (e *Engine) routeSkillBundle(ctx context.Context, msg channel.Message, parts []string) {
	mgr := e.skillMgr()
	if mgr == nil {
		return
	}
	// Skill names never contain ":", so each argument is exactly one part.
	arg, arg2 := "", ""
	if len(parts) > 2 {
		arg = parts[2]
	}
	if len(parts) > 3 {
		arg2 = parts[3]
	}
	switch parts[1] {
	case "skbnew":
		e.startSkillPick(ctx, msg, "", "")
	case "skbinto":
		e.startSkillPick(ctx, msg, arg, "")
	case "skbwith":
		e.startSkillPick(ctx, msg, "", arg)
	case "skbp": // page
		e.renderSkillPick(ctx, msg, parsePage(arg))
	case "skbx": // toggle
		e.toggleSkillPick(ctx, msg, parsePage(arg))
	case "skbnext":
		e.renderSkillTarget(ctx, msg)
	case "skbt": // choose an existing bundle as the target
		e.confirmSkillPick(ctx, msg, targetAt(e.ui.get(wizKey(msg)), parsePage(arg)))
	case "skbsug":
		if w := e.ui.get(wizKey(msg)); w != nil {
			e.confirmSkillPick(ctx, msg, w.Draft["suggest"])
		}
	case "skbgo":
		e.applySkillPick(ctx, msg)
	case "skbcancel":
		e.ui.clear(wizKey(msg))
		e.cmdSkillsList(ctx, msg, e.listGet(msg, "skills").Page)
	case "skbauto":
		e.uiSkillAuto(ctx, msg, false)
	case "skbautoy":
		e.uiSkillAuto(ctx, msg, true)
	case "skbout":
		e.uiSkillTakeOut(ctx, msg, arg, parsePage(arg2))
	case "skbej":
		e.uiSkillEject(ctx, msg, arg, parsePage(arg2))
	case "skbai":
		_ = msg.Reply.SendText(ctx, "✨ Writing description…")
		sk, usedAI, err := mgr.Regenerate(arg)
		if err != nil {
			_ = msg.Reply.SendText(ctx, "Failed: "+err.Error())
			return
		}
		if !usedAI {
			_ = msg.Reply.SendText(ctx, "The model did not answer, so a standard description was used. Try again later.")
		}
		e.cmdSkillDetail(ctx, msg, sk.Name)
	case "skbedit":
		e.ui.set(wizKey(msg), &uiWizard{Kind: wizSkillDesc, Draft: map[string]string{"name": arg}})
		e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
			Text: "✏️ **Edit description**\n\nSend one line saying when the agent should use " + code(arg) + ".",
			Rows: [][]channel.Button{{{Text: "❌ Cancel", CallbackData: cb("skbback", arg)}}},
		})
	case "skbback":
		e.cmdSkillDetail(ctx, msg, arg)
	case "skbun":
		e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
			Text: "📤 **Unbundle " + keep(arg) + "?**\n\nEvery skill in it becomes standalone again, which makes the prompt longer.",
			Rows: [][]channel.Button{{
				{Text: "📤 Yes, unbundle", CallbackData: cb("skbuny", arg)},
				{Text: "↩ Cancel", CallbackData: cb("skbback", arg)},
			}},
		})
	case "skbuny":
		list, err := mgr.Unbundle(arg)
		if err != nil {
			_ = msg.Reply.SendText(ctx, "Failed: "+err.Error())
			return
		}
		_ = msg.Reply.SendText(ctx, "Unbundled into "+plural(len(list), "skill", "skills")+".")
		e.cmdSkillsList(ctx, msg, 0)
	}
}

// startSkillPick opens the multi-select list. target presets the destination
// bundle; preselect ticks one skill.
func (e *Engine) startSkillPick(ctx context.Context, msg channel.Message, target, preselect string) {
	all, err := e.skillMgr().List()
	if err != nil {
		_ = msg.Reply.SendText(ctx, "Error: "+err.Error())
		return
	}
	var names []string
	for _, s := range all {
		if s.Name != target {
			names = append(names, s.Name)
		}
	}
	slices.Sort(names)
	sel := map[string]bool{}
	if preselect != "" {
		sel[preselect] = true
	}
	e.ui.set(wizKey(msg), &uiWizard{
		Kind: wizSkillPick, Step: "pick",
		Draft:         map[string]string{"names": strings.Join(names, "\n"), "target": target},
		SelectedItems: map[string]map[string]bool{"skills": sel},
	})
	e.renderSkillPick(ctx, msg, 0)
}

// pickState returns the live builder, or explains that it expired.
func (e *Engine) pickState(ctx context.Context, msg channel.Message) *uiWizard {
	w := e.ui.get(wizKey(msg))
	if w == nil || w.Kind != wizSkillPick {
		e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
			Text: "This selection has expired.",
			Rows: [][]channel.Button{{{Text: "🧩 Start again", CallbackData: cb("skbnew")}}},
		})
		return nil
	}
	return w
}

func pickNames(w *uiWizard) []string { return strings.Split(w.Draft["names"], "\n") }

// picked lists the ticked skills in list order.
func picked(w *uiWizard) []string {
	var out []string
	for _, n := range pickNames(w) {
		if w.SelectedItems["skills"][n] {
			out = append(out, n)
		}
	}
	return out
}

func (e *Engine) saveWizard(msg channel.Message, w *uiWizard) { e.ui.set(wizKey(msg), w) }

func (e *Engine) renderSkillPick(ctx context.Context, msg channel.Message, page int) {
	w := e.pickState(ctx, msg)
	if w == nil {
		return
	}
	w.Step, w.Page = "pick", page
	e.saveWizard(msg, w)
	names := pickNames(w)
	start, end, pages, page := uikit.Bounds(len(names), pageSize, page)
	sel := w.SelectedItems["skills"]

	var b strings.Builder
	if t := w.Draft["target"]; t != "" {
		fmt.Fprintf(&b, "➕ **Add to %s**\n\nTick skills or bundles to merge into it.\n", keep(t))
	} else {
		b.WriteString("🧩 **Bundle / merge**\n\nTick skills and bundles to combine.\n")
	}
	var nums []channel.Button
	for i := start; i < end; i++ {
		mark := "▫️"
		if sel[names[i]] {
			mark = "✅"
		}
		kind := ""
		if sk, ok, _ := e.skillMgr().Get(names[i]); ok && len(sk.Children) > 0 {
			kind = " · 📦 " + strconv.Itoa(len(sk.Children))
		}
		fmt.Fprintf(&b, "\n%s %d. %s%s", mark, i+1, keep(truncRunes(names[i], 40)), kind)
		nums = append(nums, channel.Button{Text: strconv.Itoa(i + 1), CallbackData: cb("skbx", strconv.Itoa(i))})
	}
	rows := [][]channel.Button{nums}
	if pages > 1 {
		rows = append(rows, []channel.Button{
			{Text: "◀", CallbackData: cb("skbp", strconv.Itoa((page+pages-1)%pages))},
			{Text: fmt.Sprintf("%d/%d", page+1, pages), CallbackData: cb("noop")},
			{Text: "▶", CallbackData: cb("skbp", strconv.Itoa((page+1)%pages))},
		})
	}
	rows = append(rows, []channel.Button{
		{Text: fmt.Sprintf("➡ Next (%d)", len(picked(w))), CallbackData: cb("skbnext")},
		{Text: "❌ Cancel", CallbackData: cb("skbcancel")},
	})
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{Text: b.String(), Rows: rows})
}

func (e *Engine) toggleSkillPick(ctx context.Context, msg channel.Message, i int) {
	w := e.pickState(ctx, msg)
	if w == nil {
		return
	}
	if names := pickNames(w); i >= 0 && i < len(names) {
		sel := w.SelectedItems["skills"]
		sel[names[i]] = !sel[names[i]]
		e.saveWizard(msg, w)
	}
	e.renderSkillPick(ctx, msg, w.Page)
}

func targetAt(w *uiWizard, i int) string {
	if w == nil {
		return ""
	}
	list := strings.Split(w.Draft["targets"], "\n")
	if i < 0 || i >= len(list) {
		return ""
	}
	return list[i]
}

// suggestName proposes a bundle name from the shared prefix, else the first pick.
func suggestName(sel []string) string {
	head, _, _ := strings.Cut(sel[0], "-")
	for _, n := range sel[1:] {
		if h, _, _ := strings.Cut(n, "-"); h != head {
			return skillpkg.BundleName(sel[0])
		}
	}
	return skillpkg.BundleName(head)
}

// renderSkillTarget asks which bundle receives the ticked skills.
func (e *Engine) renderSkillTarget(ctx context.Context, msg channel.Message) {
	w := e.pickState(ctx, msg)
	if w == nil {
		return
	}
	sel := picked(w)
	if len(sel) == 0 {
		_ = msg.Reply.SendText(ctx, "Tick at least one skill first.")
		return
	}
	if t := w.Draft["target"]; t != "" {
		e.confirmSkillPick(ctx, msg, t)
		return
	}
	var bundles []string
	all, _ := e.skillMgr().List()
	for _, s := range all {
		if sk, ok, _ := e.skillMgr().Get(s.Name); ok && len(sk.Children) > 0 && len(bundles) < maxTargets {
			bundles = append(bundles, sk.Name)
		}
	}
	slices.Sort(bundles)
	w.Step = "name"
	w.Draft["targets"] = strings.Join(bundles, "\n")
	w.Draft["suggest"] = suggestName(sel)
	e.saveWizard(msg, w)

	var b strings.Builder
	fmt.Fprintf(&b, "📦 **Where should %s go?**\n\nSend a new bundle name (\"-skill\" is added for you)", plural(len(sel), "item", "items"))
	rows := [][]channel.Button{{{Text: "✨ Use " + w.Draft["suggest"], CallbackData: cb("skbsug")}}}
	if len(bundles) > 0 {
		b.WriteString(", or pick an existing bundle:\n")
		var nums []channel.Button
		for i, n := range bundles {
			fmt.Fprintf(&b, "\n%d. %s", i+1, keep(n))
			nums = append(nums, channel.Button{Text: strconv.Itoa(i + 1), CallbackData: cb("skbt", strconv.Itoa(i))})
		}
		rows = append(rows, nums)
	}
	rows = append(rows, []channel.Button{
		{Text: "⬅ Back", CallbackData: cb("skbp", strconv.Itoa(w.Page))},
		{Text: "❌ Cancel", CallbackData: cb("skbcancel")},
	})
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{Text: b.String(), Rows: rows})
}

func (e *Engine) confirmSkillPick(ctx context.Context, msg channel.Message, target string) {
	w := e.pickState(ctx, msg)
	if w == nil || target == "" {
		return
	}
	w.Step = "confirm"
	w.Draft["dest"] = target
	e.saveWizard(msg, w)
	sel := picked(w)
	text := fmt.Sprintf("**Confirm**\n\nMerge into %s:\n%s\n\nMerged bundles and standalone copies are removed; their skills stay inside the result.",
		keep(target), keep(truncRunes(strings.Join(sel, ", "), 900)))
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
		Text: text,
		Rows: [][]channel.Button{
			{{Text: "✅ Merge", CallbackData: cb("skbgo")}},
			{{Text: "⬅ Back", CallbackData: cb("skbp", strconv.Itoa(w.Page))}, {Text: "❌ Cancel", CallbackData: cb("skbcancel")}},
		},
	})
}

func (e *Engine) applySkillPick(ctx context.Context, msg channel.Message) {
	w := e.pickState(ctx, msg)
	if w == nil || w.Draft["dest"] == "" {
		return
	}
	// Clear first so a double tap cannot merge twice.
	e.ui.clear(wizKey(msg))
	_ = msg.Reply.SendText(ctx, "✨ Merging and writing the description…")
	sk, err := e.skillMgr().Bundle(w.Draft["dest"], picked(w), "")
	if err != nil {
		_ = msg.Reply.SendText(ctx, "Failed: "+err.Error())
		e.cmdSkillsList(ctx, msg, 0)
		return
	}
	e.cmdSkillDetail(ctx, msg, sk.Name)
}

func (e *Engine) wizardSkillBundle(ctx context.Context, msg channel.Message, w *uiWizard, text string) bool {
	text = strings.TrimSpace(text)
	if e.requireAdmin(ctx, msg) {
		e.ui.clear(wizKey(msg))
		return true
	}
	switch {
	case w.Kind == wizSkillDesc:
		if text == "" {
			_ = msg.Reply.SendText(ctx, "Send a one-line description.")
			return true
		}
		e.ui.clear(wizKey(msg))
		sk, err := e.skillMgr().Describe(w.Draft["name"], truncRunes(oneLine(text), 400))
		if err != nil {
			_ = msg.Reply.SendText(ctx, "Failed: "+err.Error())
			return true
		}
		e.cmdSkillDetail(ctx, msg, sk.Name)
	case w.Step == "name" || w.Step == "confirm":
		if len(skillpkg.BundleName(text)) > 40 || skillpkg.BundleName(text) == "bundle-skill" {
			_ = msg.Reply.SendText(ctx, "Send a short name using letters, digits and hyphens.")
			return true
		}
		e.confirmSkillPick(ctx, msg, skillpkg.BundleName(text))
	default:
		_ = msg.Reply.SendText(ctx, "Tap the numbers to tick skills, then Next. Send /cancel to stop.")
	}
	return true
}

func (e *Engine) uiSkillAuto(ctx context.Context, msg channel.Message, apply bool) {
	if apply {
		_ = msg.Reply.SendText(ctx, "✨ Grouping and writing descriptions…")
	}
	out, err := e.skillMgr().AutoBundleReport(apply)
	if err != nil {
		out = "Failed: " + err.Error()
	}
	rows := [][]channel.Button{{{Text: "⬅ Skills", CallbackData: cb("skills")}}}
	if groups, _ := e.skillMgr().SuggestBundles(); !apply && len(groups) > 0 {
		rows = append([][]channel.Button{{{Text: "✅ Apply", CallbackData: cb("skbautoy")}}}, rows...)
	}
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{Text: "⚡ **Auto group**\n\n" + keep2(truncRunes(out, 2500)), Rows: rows})
}

// keep2 protects a multi-line report without collapsing its line breaks.
func keep2(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = keep(l)
	}
	return strings.Join(lines, "\n")
}

func (e *Engine) uiSkillTakeOut(ctx context.Context, msg channel.Message, bundle string, page int) {
	sk, ok, err := e.skillMgr().Get(bundle)
	if err != nil || !ok || len(sk.Children) == 0 {
		e.cmdSkillsList(ctx, msg, 0)
		return
	}
	start, end, pages, page := uikit.Bounds(len(sk.Children), pageSize, page)
	var b strings.Builder
	fmt.Fprintf(&b, "➖ **Take out of %s**\n\nTap a number to make that skill standalone.\n", keep(bundle))
	var nums []channel.Button
	for i := start; i < end; i++ {
		fmt.Fprintf(&b, "\n%d. %s", i+1, keep(sk.Children[i]))
		nums = append(nums, channel.Button{Text: strconv.Itoa(i + 1), CallbackData: cb("skbej", bundle, strconv.Itoa(i))})
	}
	rows := [][]channel.Button{nums}
	if pages > 1 {
		rows = append(rows, []channel.Button{
			{Text: "◀", CallbackData: cb("skbout", bundle, strconv.Itoa((page+pages-1)%pages))},
			{Text: fmt.Sprintf("%d/%d", page+1, pages), CallbackData: cb("noop")},
			{Text: "▶", CallbackData: cb("skbout", bundle, strconv.Itoa((page+1)%pages))},
		})
	}
	rows = append(rows, []channel.Button{{Text: "⬅ Back", CallbackData: cb("skbback", bundle)}})
	e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{Text: b.String(), Rows: rows})
}

func (e *Engine) uiSkillEject(ctx context.Context, msg channel.Message, bundle string, i int) {
	mgr := e.skillMgr()
	sk, ok, _ := mgr.Get(bundle)
	if !ok || i < 0 || i >= len(sk.Children) {
		e.cmdSkillsList(ctx, msg, 0)
		return
	}
	child := sk.Children[i]
	if err := mgr.Eject(bundle, child); err != nil {
		_ = msg.Reply.SendText(ctx, "Failed: "+err.Error())
		return
	}
	_ = msg.Reply.SendText(ctx, child+" is now a standalone skill.")
	e.uiSkillTakeOut(ctx, msg, bundle, i/pageSize)
}

// uiSkillRemove deletes a skill; a bundle asks first because it holds many.
func (e *Engine) uiSkillRemove(ctx context.Context, msg channel.Message, name string, confirmed bool) {
	mgr := e.skillMgr()
	if mgr == nil {
		return
	}
	if sk, ok, _ := mgr.Get(name); ok && len(sk.Children) > 0 && !confirmed {
		e.deliverKeyboard(ctx, msg, channel.KeyboardMessage{
			Text: fmt.Sprintf("⚠️ **Remove %s and its %d skills?**\n\nThis cannot be undone.", keep(name), len(sk.Children)),
			Rows: [][]channel.Button{{
				{Text: "🗑 Yes, remove", CallbackData: cb("skillremy", name)},
				{Text: "↩ Cancel", CallbackData: cb("skill", name)},
			}},
		})
		return
	}
	if err := mgr.Remove(name); err != nil {
		_ = msg.Reply.SendText(ctx, "Remove failed: "+err.Error())
		return
	}
	_ = msg.Reply.SendText(ctx, "Removed skill: "+name)
	e.cmdSkillsList(ctx, msg, 0)
}
