package skills

// A bundle is one "router" skill holding several related skills:
//
//	{SkillsDir}/founder/
//	  SKILL.md                      router + index (the only prompt entry)
//	  bundle.json                   manifest
//	  references/founder-cfo/...    unchanged child package
//	  references/founder-plan/...
//
// Children stay siblings, so relative paths such as ../founder-cfo/x.py work.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/gemechischala/awaki/internal/domain"
)

const (
	bundleFile       = "bundle.json"
	childrenDir      = "references"
	maxBundleInstall = 100 // children cost no prompt tokens, so the cap is higher
	manualSource     = "manual"
	autoMinGroup     = 3
)

type bundleChild struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type bundleManifest struct {
	Source      string        `json:"source"`
	Description string        `json:"description,omitempty"` // set only when chosen by a person or the agent
	Children    []bundleChild `json:"children"`
}

type packInfo struct {
	group       string // wanted router name
	source      string // identity used to merge reinstalls
	description string
}

// installLimit is the bulk-install cap for the chosen mode.
func installLimit(opts InstallOptions) int {
	if opts.Split {
		return maxBulkInstall
	}
	return maxBundleInstall
}

func readManifest(dir string) (bundleManifest, bool) {
	var mf bundleManifest
	data, err := os.ReadFile(filepath.Join(dir, bundleFile))
	if err != nil || json.Unmarshal(data, &mf) != nil {
		return mf, false
	}
	return mf, true
}

// installStaged is the single exit of every installer. Two or more skills from
// one source become one bundle unless opts.Split is set.
func (m *Manager) installStaged(dirs []string, pack packInfo, opts InstallOptions) ([]domain.Skill, error) {
	existing, err := m.bundleBySource(pack.source)
	if err != nil {
		return nil, err
	}
	if opts.Split || (len(dirs) < 2 && existing == "") {
		var out []domain.Skill
		for _, d := range dirs {
			sk, err := m.installSkillDir(d, "")
			if err != nil {
				return out, err
			}
			out = append(out, sk)
		}
		return out, nil
	}
	if len(dirs) == 0 {
		return nil, fmt.Errorf("no skills to install")
	}
	router := existing
	if router == "" {
		router = m.freeRouterName(pack)
	}
	sk, children, err := m.writeBundle(router, dirs, pack)
	if err != nil {
		return nil, err
	}
	// Drop older standalone copies, but only when the instructions are identical.
	for name, dir := range children {
		old, ok, _ := m.Get(name)
		if !ok || old.Name == router || len(old.Children) > 0 {
			continue
		}
		if skillBody(old.Dir) == skillBody(dir) {
			if err := m.st.DeleteSkill(old.Name); err != nil {
				return []domain.Skill{sk}, err
			}
		}
	}
	return []domain.Skill{sk}, nil
}

func skillBody(dir string) string {
	data, _ := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	return domain.ParseSkillMD(string(data)).Body
}

func (m *Manager) bundleBySource(source string) (string, error) {
	if source == "" || source == manualSource {
		return "", nil
	}
	list, err := m.List()
	if err != nil {
		return "", err
	}
	for _, s := range list {
		if mf, ok := readManifest(filepath.Dir(s.FilePath)); ok && mf.Source == source {
			return s.Name, nil
		}
	}
	return "", nil
}

func (m *Manager) freeRouterName(pack packInfo) string {
	base := sanitize(pack.group)
	if base == "" {
		base = "skill-pack"
	}
	name := base
	for i := 1; ; i++ {
		sk, ok, _ := m.Get(name)
		if !ok {
			return name
		}
		// A manual bundle with the same name is extended, not duplicated.
		if mf, isBundle := readManifest(sk.Dir); isBundle && pack.source == manualSource && mf.Source != "" {
			return name
		}
		name = base + "-pack"
		if i > 1 {
			name = fmt.Sprintf("%s-pack-%d", base, i)
		}
	}
}

// writeBundle merges dirs into router and returns child name -> staged source dir.
func (m *Manager) writeBundle(router string, dirs []string, pack packInfo) (domain.Skill, map[string]string, error) {
	var none domain.Skill
	tmp, err := os.MkdirTemp("", "awaki-bundle-*")
	if err != nil {
		return none, nil, err
	}
	// The returned source dirs are the callers' dirs, which outlive tmp.
	defer os.RemoveAll(tmp)
	stage := filepath.Join(tmp, router)

	mf := bundleManifest{Source: pack.source, Description: pack.description}
	if old, ok, _ := m.Get(router); ok {
		if prev, isBundle := readManifest(old.Dir); isBundle {
			if err := copyTree(old.Dir, stage); err != nil {
				return none, nil, err
			}
			mf.Children = prev.Children
			if mf.Description == "" {
				mf.Description = prev.Description
			}
			if pack.source == manualSource {
				mf.Source = prev.Source
			}
		}
	}

	added := map[string]string{}
	for _, d := range dirs {
		data, err := os.ReadFile(filepath.Join(d, "SKILL.md"))
		if err != nil {
			return none, nil, err
		}
		doc := domain.ParseSkillMD(string(data))
		name := sanitize(filepath.Base(d))
		if name != filepath.Base(d) || name == "" {
			name = sanitize(doc.Name)
		}
		if name == "" {
			return none, nil, fmt.Errorf("could not determine skill name for %s", d)
		}
		for n, i := name, 2; added[name] != ""; i++ {
			name = fmt.Sprintf("%s-%d", n, i)
		}
		dest := filepath.Join(stage, childrenDir, name)
		_ = os.RemoveAll(dest)
		if err := copyTree(d, dest); err != nil {
			return none, nil, err
		}
		_ = os.Remove(filepath.Join(dest, ".package_hash"))
		added[name] = d
		mf.upsert(bundleChild{Name: name, Description: domain.SkillDescription(string(data), "")})
	}
	sk, err := m.saveBundle(router, stage, mf)
	return sk, added, err
}

func (mf *bundleManifest) upsert(c bundleChild) {
	for i := range mf.Children {
		if mf.Children[i].Name == c.Name {
			mf.Children[i] = c
			return
		}
	}
	mf.Children = append(mf.Children, c)
}

// saveBundle regenerates the router files in stage and registers the result.
func (m *Manager) saveBundle(router, stage string, mf bundleManifest) (domain.Skill, error) {
	sort.Slice(mf.Children, func(i, j int) bool { return mf.Children[i].Name < mf.Children[j].Name })
	data, err := json.MarshalIndent(mf, "", "  ")
	if err != nil {
		return domain.Skill{}, err
	}
	if err := os.WriteFile(filepath.Join(stage, bundleFile), data, 0o644); err != nil {
		return domain.Skill{}, err
	}
	desc := mf.Description
	if desc == "" {
		desc = routerDescription(router, mf.Children)
	}
	content := routerMarkdown(router, desc, mf.Children)
	if err := os.WriteFile(filepath.Join(stage, "SKILL.md"), []byte(content), 0o644); err != nil {
		return domain.Skill{}, err
	}
	return m.installSkillDir(stage, router)
}

func routerDescription(router string, children []bundleChild) string {
	prefix := commonPrefix(children)
	names := make([]string, len(children))
	for i, c := range children {
		names[i] = strings.TrimPrefix(c.Name, prefix)
	}
	topic := strings.Trim(prefix, "-")
	if topic == "" {
		topic = router
	}
	return domain.ClipText(fmt.Sprintf("%s skill pack (%d). Use for any %s request: %s.",
		topic, len(children), topic, strings.Join(names, ", ")), 400)
}

// commonPrefix returns a shared "word-" prefix, or "".
func commonPrefix(children []bundleChild) string {
	if len(children) < 2 {
		return ""
	}
	head, _, ok := strings.Cut(children[0].Name, "-")
	if !ok {
		return ""
	}
	for _, c := range children {
		if !strings.HasPrefix(c.Name, head+"-") {
			return ""
		}
	}
	return head + "-"
}

var useWhenRe = regexp.MustCompile(`(?i)\b(use (this )?(skill )?(when|whenever|for)|when the user)\b`)

// indexLine keeps the opening sentence and the trigger phrases.
func indexLine(d string) string {
	d = strings.Join(strings.Fields(d), " ")
	first := d
	if i := strings.Index(d, ". "); i >= 0 {
		first = d[:i+1]
	}
	first = domain.ClipText(first, 160)
	if loc := useWhenRe.FindStringIndex(d); loc != nil && loc[0] >= len(first) {
		return first + " " + domain.ClipText(d[loc[0]:], 180)
	}
	return domain.ClipText(d, 340)
}

func routerMarkdown(router, desc string, children []bundleChild) string {
	var b strings.Builder
	fmt.Fprintf(&b, "---\nname: %s\ndescription: %q\n---\n\n# %s\n\n", router, desc, router)
	fmt.Fprintf(&b, "1. Pick the one child that fits the request from the index.\n")
	fmt.Fprintf(&b, "2. skill_read_file(name=%q, path=\"references/<child>/SKILL.md\") and follow it. This is part of reading this skill.\n", router)
	fmt.Fprintf(&b, "3. A child's own files are under references/<child>/; ../other-child/x means references/other-child/x.\n")
	fmt.Fprintf(&b, "4. Run scripts with bash from your workspace using the full paths shown, so outputs land in the workspace.\n")
	fmt.Fprintf(&b, "5. Where a child asks for sub-agents, use delegate; if you cannot, do the steps one by one.\n\n## Index\n\n")
	for _, c := range children {
		fmt.Fprintf(&b, "- %s: %s\n", c.Name, indexLine(c.Description))
	}
	return b.String()
}

// Bundle moves installed standalone skills into the router named group.
func (m *Manager) Bundle(group string, names []string, description string) (domain.Skill, error) {
	var none domain.Skill
	if sanitize(group) == "" {
		return none, fmt.Errorf("bundle name required")
	}
	tmp, err := os.MkdirTemp("", "awaki-regroup-*")
	if err != nil {
		return none, err
	}
	defer os.RemoveAll(tmp)

	var dirs, originals []string
	seen := map[string]bool{}
	for _, n := range names {
		sk, ok, err := m.Get(n)
		if err != nil {
			return none, err
		}
		if !ok {
			return none, fmt.Errorf("skill %q not found (nothing changed)", n)
		}
		if len(sk.Children) > 0 {
			return none, fmt.Errorf("%q is already a bundle; unbundle it first (nothing changed)", n)
		}
		if seen[sk.Name] {
			continue
		}
		seen[sk.Name] = true
		dest := filepath.Join(tmp, sanitize(sk.Name))
		if err := copyTree(sk.Dir, dest); err != nil {
			return none, err
		}
		dirs = append(dirs, dest)
		originals = append(originals, sk.Name)
	}
	if len(dirs) == 0 {
		return none, fmt.Errorf("no skills given")
	}
	pack := packInfo{group: group, source: manualSource, description: strings.TrimSpace(description)}
	router := m.freeRouterName(pack)
	sk, _, err := m.writeBundle(router, dirs, pack)
	if err != nil {
		return none, err
	}
	for _, n := range originals {
		if err := m.st.DeleteSkill(n); err != nil {
			return sk, err
		}
	}
	return sk, nil
}

// SuggestBundles groups standalone skills that share a name prefix.
func (m *Manager) SuggestBundles() (map[string][]string, error) {
	list, err := m.List()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, s := range list {
		if _, ok := readManifest(filepath.Dir(s.FilePath)); !ok {
			names = append(names, s.Name)
		}
	}
	sort.Strings(names)
	groups := map[string][]string{}
	for _, n := range names {
		head, _, _ := strings.Cut(n, "-")
		groups[head] = append(groups[head], n)
	}
	for k, v := range groups {
		if len(v) < autoMinGroup {
			delete(groups, k)
		}
	}
	return groups, nil
}

// Unbundle turns every child back into a standalone skill.
func (m *Manager) Unbundle(name string) ([]domain.Skill, error) {
	sk, ok, err := m.Get(name)
	if err != nil {
		return nil, err
	}
	mf, isBundle := bundleManifest{}, false
	if ok {
		mf, isBundle = readManifest(sk.Dir)
	}
	if !isBundle {
		return nil, fmt.Errorf("%q is not a bundle", name)
	}
	for _, c := range mf.Children {
		if other, exists, _ := m.Get(c.Name); exists && other.Name != sk.Name {
			return nil, fmt.Errorf("cannot unbundle: a skill named %q already exists", c.Name)
		}
	}
	tmp, err := os.MkdirTemp("", "awaki-unbundle-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	if err := copyTree(sk.Dir, tmp); err != nil {
		return nil, err
	}
	if err := m.st.DeleteSkill(sk.Name); err != nil {
		return nil, err
	}
	var out []domain.Skill
	for _, c := range mf.Children {
		got, err := m.installSkillDir(filepath.Join(tmp, childrenDir, c.Name), c.Name)
		if err != nil {
			return out, err
		}
		out = append(out, got)
	}
	return out, nil
}

// findChild locates a bundled skill by its own name.
func (m *Manager) findChild(name string) (router domain.Skill, child string, ok bool) {
	list, err := m.List()
	if err != nil {
		return router, "", false
	}
	name = sanitize(name)
	for _, s := range list {
		for _, c := range enrich(s).Children {
			if c == name {
				return enrich(s), c, true
			}
		}
	}
	return router, "", false
}

// resolve maps a skill or bundled-child name to the owning package and, for a
// child, its path prefix inside that package.
func (m *Manager) resolve(name string) (domain.Skill, string, error) {
	sk, ok, err := m.Get(name)
	if err != nil {
		return sk, "", err
	}
	if ok {
		return sk, "", nil
	}
	if r, c, found := m.findChild(name); found {
		return r, childrenDir + "/" + c, nil
	}
	return sk, "", fmt.Errorf("skill %q not found", name)
}

// ownerDir is the directory of the skill that a relative path belongs to.
func ownerDir(sk domain.Skill, rel string) string {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(sk.Children) > 0 && len(parts) > 2 && parts[0] == childrenDir {
		return filepath.Join(sk.Dir, parts[0], parts[1])
	}
	return sk.Dir
}

// expandSkillDir resolves the placeholders Claude-style skills use.
func expandSkillDir(text, dir string) string {
	return strings.NewReplacer("${CLAUDE_SKILL_DIR}", dir, "${SKILL_DIR}", dir).Replace(text)
}

// Read returns the SKILL.md of a skill or a bundled child, ready to follow.
func (m *Manager) Read(name string) (string, error) {
	sk, prefix, err := m.resolve(name)
	if err != nil {
		return "", err
	}
	if prefix != "" {
		return m.ReadFile(sk.Name, prefix+"/SKILL.md")
	}
	body, err := m.st.ReadSkill(sk.Name)
	if err != nil {
		return "", err
	}
	return expandSkillDir(body, sk.Dir), nil
}

// Update replaces the SKILL.md of a skill or a bundled child.
func (m *Manager) Update(name, content string) error {
	sk, prefix, err := m.resolve(name)
	if err != nil {
		return err
	}
	if prefix == "" {
		if len(sk.Children) > 0 {
			return fmt.Errorf("%q is a bundle: its router is generated. Update a child by name, or change the description with skill_bundle", sk.Name)
		}
		return m.st.UpdateSkill(sk.Name, content)
	}
	mf, _ := readManifest(sk.Dir)
	child := filepath.Base(prefix)
	if err := os.WriteFile(filepath.Join(sk.Dir, prefix, "SKILL.md"), []byte(content), 0o644); err != nil {
		return err
	}
	mf.upsert(bundleChild{Name: child, Description: domain.SkillDescription(content, "")})
	return m.resave(sk, mf)
}

// Describe sets a bundle's router description.
func (m *Manager) Describe(router, description string) (domain.Skill, error) {
	sk, ok, err := m.Get(router)
	if err != nil {
		return sk, err
	}
	mf, isBundle := bundleManifest{}, false
	if ok {
		mf, isBundle = readManifest(sk.Dir)
	}
	if !isBundle {
		return sk, fmt.Errorf("%q is not a bundle", router)
	}
	mf.Description = strings.TrimSpace(description)
	if err := m.resave(sk, mf); err != nil {
		return sk, err
	}
	sk, _, err = m.Get(router)
	return sk, err
}

func (m *Manager) removeChild(router domain.Skill, child string) error {
	mf, _ := readManifest(router.Dir)
	kept := mf.Children[:0]
	for _, c := range mf.Children {
		if c.Name != child {
			kept = append(kept, c)
		}
	}
	mf.Children = kept
	if len(mf.Children) == 0 {
		return m.st.DeleteSkill(router.Name)
	}
	if err := os.RemoveAll(filepath.Join(router.Dir, childrenDir, child)); err != nil {
		return err
	}
	return m.resave(router, mf)
}

func (m *Manager) resave(sk domain.Skill, mf bundleManifest) error {
	tmp, err := os.MkdirTemp("", "awaki-resave-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	stage := filepath.Join(tmp, sk.Name)
	if err := copyTree(sk.Dir, stage); err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(stage, ".package_hash"))
	_, err = m.saveBundle(sk.Name, stage, mf)
	return err
}

// repoGroup names a bundle after its GitHub repository.
func repoGroup(owner, repo string) string {
	switch strings.ToLower(repo) {
	case "skills", "agent-skills", "claude-skills", "plugins":
		return owner + "-" + repo
	}
	return repo
}

// localGroup names a bundle from a plugin manifest, else the folder name.
func localGroup(root string, dirs []string, fallback string) string {
	for _, p := range []string{".claude-plugin/plugin.json", ".claude-plugin/marketplace.json"} {
		for _, base := range []string{root, onlySubdir(root)} {
			var v struct {
				Name string `json:"name"`
			}
			data, err := os.ReadFile(filepath.Join(base, filepath.FromSlash(p)))
			if err == nil && json.Unmarshal(data, &v) == nil && v.Name != "" {
				return v.Name
			}
		}
	}
	var children []bundleChild
	for _, d := range dirs {
		children = append(children, bundleChild{Name: sanitize(filepath.Base(d))})
	}
	if p := commonPrefix(children); p != "" {
		return strings.Trim(p, "-")
	}
	if fallback == "" {
		sub := filepath.Base(onlySubdir(root))
		fallback = strings.TrimSuffix(strings.TrimSuffix(sub, "-main"), "-master")
		if onlySubdir(root) == root || fallback == "skills" {
			fallback = "skill-pack"
		}
	}
	return fallback
}

func onlySubdir(root string) string {
	entries, err := os.ReadDir(root)
	if err == nil && len(entries) == 1 && entries[0].IsDir() {
		return filepath.Join(root, entries[0].Name())
	}
	return root
}

// AutoBundleReport previews, or with apply performs, the prefix grouping.
func (m *Manager) AutoBundleReport(apply bool) (string, error) {
	groups, err := m.SuggestBundles()
	if err != nil {
		return "", err
	}
	if len(groups) == 0 {
		return fmt.Sprintf("No name prefix is shared by %d or more standalone skills.", autoMinGroup), nil
	}
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		name := k
		if apply {
			sk, err := m.Bundle(k, groups[k], "")
			if err != nil {
				return b.String(), err
			}
			name = sk.Name
		}
		fmt.Fprintf(&b, "%s (%d): %s\n", name, len(groups[k]), strings.Join(groups[k], ", "))
	}
	if apply {
		return "Bundled:\n" + b.String(), nil
	}
	return "Proposed bundles (nothing changed yet):\n" + b.String(), nil
}
