package daemon

import (
	"testing"

	"rex-tg/internal/store"
)

func TestTopicVerificationBatchRoundRobin(t *testing.T) {
	const count = topicVerificationBatchSize + 3
	threads := make([]store.Thread, count)
	for i := range threads {
		threads[i].ID = int64(i + 1)
	}

	var cursor int64
	seen := make(map[int64]bool, count)
	for pass := 0; pass < 3; pass++ {
		first := cursor + 1
		if first > count {
			first = 1
		}
		batch, next := topicVerificationBatch(threads, cursor, topicVerificationBatchSize)
		if len(batch) > topicVerificationBatchSize {
			t.Fatalf("batch size %d exceeds limit %d", len(batch), topicVerificationBatchSize)
		}
		if len(batch) == 0 {
			t.Fatal("round-robin batch unexpectedly empty")
		}
		if batch[0].ID != first {
			t.Fatalf("batch after cursor %d starts at topic %d, want %d", cursor, batch[0].ID, first)
		}
		for _, th := range batch {
			seen[th.ID] = true
		}
		cursor = next
	}
	if len(seen) != count {
		t.Fatalf("round-robin scan starved a topic: visited %v", seen)
	}
}
