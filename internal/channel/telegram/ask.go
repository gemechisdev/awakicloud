package telegram

import (
	"strings"

	"github.com/go-telegram/bot/models"
)

// hasAskCaption reports whether any message is captioned with /ask.
func hasAskCaption(msgs []*models.Message) bool {
	for _, m := range msgs {
		if f := strings.Fields(m.Caption); len(f) > 0 {
			if name, _, _ := strings.Cut(f[0], "@"); name == "/ask" {
				return true
			}
		}
	}
	return false
}
