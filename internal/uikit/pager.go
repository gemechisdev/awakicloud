package uikit

import (
	"fmt"
	"strconv"
	"strings"
)

// JumpSize is how many pages the double-arrow buttons move.
const JumpSize = 3

// Placeholder is substituted by the page number in a route template.
const Placeholder = "{}"

// Pages returns how many pages total items need at size per page (min 1).
func Pages(total, size int) int {
	if size <= 0 {
		size = 1
	}
	p := (total + size - 1) / size
	if p < 1 {
		p = 1
	}
	return p
}

// Clamp forces page into [0, pages-1].
func Clamp(page, pages int) int {
	if pages < 1 {
		return 0
	}
	if page < 0 {
		return 0
	}
	if page >= pages {
		return pages - 1
	}
	return page
}

// Step moves page by delta and wraps around both ends:
// Step(0,-1,5)=4, Step(4,+1,5)=0, Step(1,-3,5)=3.
func Step(page, delta, pages int) int {
	if pages < 1 {
		return 0
	}
	return ((page+delta)%pages + pages) % pages
}

// Bounds returns the slice bounds of page and the clamped page.
func Bounds(total, size, page int) (start, end, pages, clamped int) {
	if size <= 0 {
		size = 1
	}
	pages = Pages(total, size)
	clamped = Clamp(page, pages)
	start = clamped * size
	end = min(start+size, total)
	if start > end {
		start = end
	}
	return start, end, pages, clamped
}

// CellKind says what a pager cell does.
type CellKind int

const (
	CellGo      CellKind = iota // go to Page
	CellCurrent                 // the page being shown (inert)
	CellJump                    // ask the user to type a page number
	CellGap                     // "…" - same action as CellJump
)

// Cell is one pager button.
type Cell struct {
	Label string
	Page  int // 0-based target for CellGo
	Kind  CellKind
}

// Nav returns the control row: [⏮] ◀ n/N ▶ [⏭]. Wraps around both ends.
// The double arrows (±JumpSize pages) appear from 5 pages up.
func Nav(page, pages int) []Cell {
	if pages <= 1 {
		return nil
	}
	page = Clamp(page, pages)
	var row []Cell
	long := pages >= 5
	if long {
		row = append(row, Cell{Label: "⏮", Page: Step(page, -JumpSize, pages)})
	}
	row = append(row,
		Cell{Label: "◀", Page: Step(page, -1, pages)},
		Cell{Label: fmt.Sprintf("%d/%d", page+1, pages), Kind: CellJump},
		Cell{Label: "▶", Page: Step(page, 1, pages)},
	)
	if long {
		row = append(row, Cell{Label: "⏭", Page: Step(page, JumpSize, pages)})
	}
	return row
}

// Window returns the numbered row "1 … 5 [6] 7 … 16" (only from 5 pages up).
func Window(page, pages int) []Cell {
	if pages < 5 {
		return nil
	}
	page = Clamp(page, pages)
	keep := map[int]bool{0: true, pages - 1: true}
	for p := page - 1; p <= page+1; p++ {
		if p >= 0 && p < pages {
			keep[p] = true
		}
	}
	var row []Cell
	prev := -1
	for p := 0; p < pages; p++ {
		if !keep[p] {
			continue
		}
		if p-prev > 1 {
			row = append(row, Cell{Label: "…", Kind: CellGap})
		}
		if p == page {
			row = append(row, Cell{Label: "⟦" + strconv.Itoa(p+1) + "⟧", Kind: CellCurrent})
		} else {
			row = append(row, Cell{Label: strconv.Itoa(p + 1), Page: p})
		}
		prev = p
	}
	return row
}

// Route is a callback template with Placeholder where the page goes, without
// the "ui:" prefix, e.g. "models:{}" or "chats:all:{}".
type Route string

// Data renders the callback data for page.
func (r Route) Data(page int) string {
	return "ui:" + strings.Replace(string(r), Placeholder, strconv.Itoa(page), 1)
}

// JumpData is the callback that opens the "type a page number" prompt.
func (r Route) JumpData(cur, pages int) string {
	return fmt.Sprintf("ui:pj:%d:%d:%s", cur, pages, string(r))
}

// ParseJump splits "ui:pj:<cur>:<pages>:<route>" back into its parts.
func ParseJump(data string) (cur, pages int, r Route, ok bool) {
	parts := strings.SplitN(data, ":", 5)
	if len(parts) != 5 || parts[0] != "ui" || parts[1] != "pj" {
		return 0, 0, "", false
	}
	c, err1 := strconv.Atoi(parts[2])
	n, err2 := strconv.Atoi(parts[3])
	if err1 != nil || err2 != nil || n < 1 || !strings.Contains(parts[4], Placeholder) {
		return 0, 0, "", false
	}
	return c, n, Route(parts[4]), true
}
