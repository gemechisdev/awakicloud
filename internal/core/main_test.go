package core

import (
	"os"
	"testing"

	"github.com/gemechischala/awaki/internal/uikit"
)

// The long-standing UI tests assert on plain text; tests that care about the
// monospace pass switch it on explicitly (see ui_pager_test.go).
func TestMain(m *testing.M) {
	uikit.SetMono(false)
	os.Exit(m.Run())
}
