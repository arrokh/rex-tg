package telegram_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"maps"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/telegram"
)

func TestRequestCountsSeparateSourcesAndExcludeLocalHolds(t *testing.T) {
	var logs bytes.Buffer
	s, c := setup(t, telegram.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
	ctx := t.Context()
	const private = "untrusted input"
	m := send(t, c, 0, private)
	p := telegram.EditMessageTextParams{ChatID: chat, MessageID: m.MessageID, Text: private}
	auto := telegram.WithSource(ctx, "agents_board")
	if _, err := c.EditMessageText(auto, p); telegram.Classify(err) != telegram.ClassNotModified {
		t.Fatalf("unchanged text: %v", err)
	}
	p.Text += " changed"
	if _, err := c.EditMessageText(auto, p); err != nil {
		t.Fatal(err)
	}
	s.FailNext("editMessageText", 1, 429, private, 3600)
	if _, err := c.EditMessageText(telegram.WithSource(ctx, "agents_refresh"), p); telegram.Classify(err) != telegram.ClassRateLimited {
		t.Fatalf("expected a remote 429, got %v", err)
	}
	h, held := c.CurrentHold()
	if !held || h.Until.Sub(h.Since) != time.Hour {
		t.Fatalf("hold = %+v, active=%v", h, held)
	}
	if _, err := c.EditMessageText(auto, p); telegram.Classify(err) != telegram.ClassRateLimited {
		t.Fatalf("expected a local refusal, got %v", err)
	}
	if n := len(s.Calls("editMessageText")); n != 3 {
		t.Fatalf("edits reaching Telegram = %d", n)
	}
	if _, err := c.GetMe(telegram.WithSource(ctx, private)); err != nil {
		t.Fatal(err)
	}
	c.FlushRequestCounts()
	c.FlushRequestCounts()
	if strings.Contains(logs.String(), private) || strings.Contains(logs.String(), s.Token()) {
		t.Fatal("request diagnostics leaked input or credentials")
	}

	var batches []map[string]uint64
	var limited string
	for line := range strings.Lines(logs.String()) {
		var row struct {
			Msg, Source string
			Attempts    map[string]uint64
		}
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		switch row.Msg {
		case "Telegram requests":
			batches = append(batches, row.Attempts)
		case "Telegram rate limit":
			limited = row.Source
		}
	}
	want := map[string]uint64{"direct.sendMessage": 1, "agents_board.editMessageText": 2, "agents_refresh.editMessageText": 1}
	if limited != "agents_refresh" || len(batches) != 2 || !maps.Equal(batches[0], want) ||
		!maps.Equal(batches[1], map[string]uint64{"direct.getMe": 1}) {
		t.Fatalf("429 source = %q, request counts = %v", limited, batches)
	}
}
