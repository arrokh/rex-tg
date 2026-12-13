package daemon

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/telegram"
)

func TestLogTelegramOperationOmitsRawError(t *testing.T) {
	var out bytes.Buffer
	d := &daemon{
		ctx: context.Background(),
		log: slog.New(slog.NewJSONHandler(&out, nil)),
	}
	err := &telegram.APIError{
		Method:      "createForumTopic",
		Code:        429,
		Description: "private description must not appear",
		RetryAfter:  4 * time.Hour,
		Held:        true,
		Local:       true,
	}
	d.logTelegramOperation("topic.create", "createForumTopic", 2, time.Now(), err, "source", "miniapp")
	log := out.String()
	for _, want := range []string{"Telegram operation", "topic.create", "createForumTopic", "retry_after", "local_hold", "miniapp"} {
		if !strings.Contains(log, want) {
			t.Errorf("log %q does not contain %q", log, want)
		}
	}
	if strings.Contains(log, err.Description) {
		t.Fatalf("raw API description leaked into log: %s", log)
	}
}
