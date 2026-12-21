package mcp

import (
	"strings"
	"testing"

	"github.com/gemechischala/awaki/internal/tools/types"
)

func TestWithinBudget(t *testing.T) {
	small := []types.Tool{{Name: "a", Description: "d"}}
	if len(withinBudget(small)) != 1 {
		t.Error("small set must be kept")
	}
	big := []types.Tool{{Name: "a", Description: strings.Repeat("d", maxBridgeBytes)}}
	if withinBudget(big) != nil {
		t.Error("oversized set must be dropped")
	}
}
