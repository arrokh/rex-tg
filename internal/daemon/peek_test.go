package daemon

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"rex-tg/internal/registry"
	"rex-tg/internal/telegram"
)

func TestRenderAgentPeekIsReadOnlyAndEscapesConversationText(t *testing.T) {
	view := agentPeek{
		Mode: "attach", Pane: 3, Conv: 8, Name: "Fix auth",
		Rex: "backend-auth · pane #3", Agent: "Claude Code", State: "working",
	}
	text, markup := renderAgentPeek(view, []registry.ConversationMessage{
		{Role: "user", Text: "<script>prompt</script>"},
		{Role: "assistant", Text: "I found the bug."},
	}, nil)
	for _, want := range []string{"Fix auth", "Rex: backend-auth", "&lt;script&gt;", "<b>You</b>", "<b>Claude Code</b>"} {
		if !strings.Contains(text, want) {
			t.Errorf("preview text %q lacks %q", text, want)
		}
	}
	if strings.Contains(text, "<script>") || len(markup.InlineKeyboard) != 2 {
		t.Fatalf("unsafe content or missing preview controls: %q %+v", text, markup)
	}
	buttons := markup.InlineKeyboard[0]
	if buttons[0].Text != "↻ Refresh" || buttons[1].Text != "Close preview" ||
		markup.InlineKeyboard[1][0].Text != "Attach" || markup.InlineKeyboard[1][0].CallbackData != "pa:3:8" {
		t.Fatalf("preview actions = %+v", markup)
	}
}

func TestRenderAgentPeekShowsAllTenLatestMessages(t *testing.T) {
	messages := make([]registry.ConversationMessage, 10)
	for i := range messages {
		messages[i] = registry.ConversationMessage{Role: "assistant", Text: fmt.Sprintf("message %d", i)}
	}
	text, _ := renderAgentPeek(agentPeek{Mode: "agents", Agent: "pi"}, messages, nil)
	for _, want := range []string{"message 0", "message 9", "Read-only preview · latest 10 messages"} {
		if !strings.Contains(text, want) {
			t.Errorf("preview omitted %q: %s", want, text)
		}
	}
}

func TestRenderAgentPeekShowsUnavailableStateWithoutTranscript(t *testing.T) {
	text, markup := renderAgentPeek(agentPeek{Mode: "agents", Name: "API", Pane: 7, Conv: 4}, nil, errors.New("unavailable"))
	if !strings.Contains(text, "history is unavailable") || len(markup.InlineKeyboard) != 1 {
		t.Fatalf("unavailable preview = %q %+v", text, markup)
	}
	for _, row := range markup.InlineKeyboard {
		for _, button := range row {
			if strings.HasPrefix(button.CallbackData, "pa:") {
				t.Fatal("the agents preview offered an attach action")
			}
		}
	}
}

var _ = telegram.InlineKeyboardMarkup{}
