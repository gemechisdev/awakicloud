package core

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	skillpkg "github.com/gemechischala/awaki/internal/skills"
)

func seedSkills(t *testing.T, h *harness, names ...string) {
	t.Helper()
	for _, n := range names {
		if _, err := skillpkg.NewManager(h.st).InstallMarkdown(n, "Does "+n, "# "+n); err != nil {
			t.Fatal(err)
		}
	}
}

// tick selects a skill on the builder screen by its position in the sorted list.
func tick(h *harness, name string) {
	w := h.e.ui.get(0)
	h.tap("ui:skbx:" + strconv.Itoa(slices.Index(pickNames(w), name)))
}

func skillNames(h *harness) []string {
	list, _ := h.st.LoadSkills()
	var out []string
	for _, s := range list {
		out = append(out, s.Name)
	}
	slices.Sort(out)
	return out
}

func TestSkillBundleButtons(t *testing.T) {
	h := newHarness(t)
	seedSkills(t, h, "a-one", "a-two", "solo", "z-extra")

	h.tap("ui:skills")
	h.tap("ui:skbnew") // skill + skill
	tick(h, "a-one")
	tick(h, "a-two")
	h.tap("ui:skbnext")
	h.typeText("alpha")
	h.tap("ui:skbgo")
	h.tap("ui:skbnew") // second bundle
	tick(h, "solo")
	h.tap("ui:skbnext")
	h.typeText("beta-skills")
	h.tap("ui:skbgo")
	if got := skillNames(h); !slices.Equal(got, []string{"alpha-skill", "beta-skill", "z-extra"}) {
		t.Fatal(got)
	}

	h.tap("ui:skbwith:z-extra") // skill + bundle
	h.tap("ui:skbnext")
	h.tap("ui:skbt:0")
	h.tap("ui:skbgo")

	h.tap("ui:skbinto:alpha-skill") // bundle + bundle
	tick(h, "beta-skill")
	h.tap("ui:skbnext")
	h.tap("ui:skbgo")
	if got := skillNames(h); !slices.Equal(got, []string{"alpha-skill"}) {
		t.Fatal(got)
	}
	sk, _, _ := skillpkg.NewManager(h.st).Get("alpha-skill")
	if len(sk.Children) != 4 {
		t.Fatal(sk.Children)
	}

	h.tap("ui:skbout:alpha-skill:0")
	h.tap("ui:skbej:alpha-skill:0")
	if got := skillNames(h); !slices.Equal(got, []string{"a-one", "alpha-skill"}) {
		t.Fatal(got)
	}
	h.tap("ui:skbedit:alpha-skill")
	h.typeText("Use for alpha things")
	if list, _ := h.st.LoadSkills(); len(list) != 2 || !strings.Contains(list[1].Description, "alpha things") {
		t.Fatalf("%+v", list)
	}
	h.tap("ui:skillrem:alpha-skill") // asks first
	if len(skillNames(h)) != 2 {
		t.Fatal(skillNames(h))
	}
	h.tap("ui:skillremy:alpha-skill")
	if got := skillNames(h); !slices.Equal(got, []string{"a-one"}) {
		t.Fatal(got)
	}
	h.tap("ui:skbnew")
	h.tap("ui:home") // leaving drops the builder
	if h.e.ui.get(0) != nil {
		t.Fatal("wizard not cleared")
	}
	h.assertCallbackLimits()
}
