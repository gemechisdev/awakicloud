package core

import (
	"fmt"
	"testing"

	"github.com/gemechischala/awaki/internal/providers"
)

func TestFetchSessionPagingAndDiff(t *testing.T) {
	f := &fetchSession{Added: map[string]bool{"m00": true}, Selected: map[string]bool{"m01": true}}
	for i := 0; i < 45; i++ {
		f.List = append(f.List, providers.RemoteModel{ID: fmt.Sprintf("m%02d", i)})
	}
	f.Page = 99
	items, total, pages := f.pageItems()
	if len(items) != 5 || total != 45 || pages != 3 || f.Page != 2 {
		t.Fatalf("paging: %d %d %d %d", len(items), total, pages, f.Page)
	}
	add, remove := f.diff()
	if len(add) != 1 || add[0].ID != "m01" || !remove["m00"] {
		t.Fatalf("diff: %v %v", add, remove)
	}
}
