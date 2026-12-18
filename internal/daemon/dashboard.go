package daemon

import (
	"strings"

	"rex-tg/internal/telegram"
)

func (d *daemon) dashboardCommand(chat, thread int64) {
	if strings.TrimSpace(d.cfg.MiniApp.URL) == "" {
		d.say(chat, thread, "📊 The dashboard is available locally on your Mac. Run <code>rex-tg dashboard</code> to open it.", nil)
		return
	}
	if !d.miniAppReady() {
		d.say(chat, thread, "📊 The dashboard is not ready. Check rex-tg status, or open it locally on your Mac with <code>rex-tg dashboard</code>.", nil)
		return
	}
	url := strings.TrimRight(miniBase(d.cfg), "/") + "/dashboard"
	markup := &telegram.InlineKeyboardMarkup{InlineKeyboard: [][]telegram.InlineKeyboardButton{{
		{Text: "📊 Open Dashboard", WebApp: &telegram.WebAppInfo{URL: url}},
	}}}
	d.say(chat, thread, "📊 Open the read-only dashboard.", markup)
}
