package telegram

import (
	"strings"
	"testing"
)

func TestContinueScreenKeepsButtonForLongText(t *testing.T) {
	km := continueScreen(7, strings.Repeat("é", 40000)+"```")
	if len([]rune(km.Text)) > richContinueLimit+200 || km.ChatID != 7 {
		t.Fatal(len([]rune(km.Text)), km.ChatID)
	}
	if len(km.Rows) != 1 || km.Rows[0][0].CallbackData != continueCallback {
		t.Fatalf("%+v", km.Rows)
	}
}
