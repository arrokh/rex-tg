package rex

import (
	"testing"
	"time"
)

func TestAgentStatusSkipsWorkers(t *testing.T) {
	at := func(s int) time.Time { return time.Unix(int64(s), 0) }
	root := StatusRecord{State: "working", UpdatedAt: at(10)}
	for _, tc := range []struct {
		name    string
		records []StatusRecord
		want    string // empty: no status
	}{
		{"none", nil, ""},
		{"only a worker", []StatusRecord{{ID: "subagents/a", State: "done", UpdatedAt: at(20)}}, ""},
		{"a worker ends later", []StatusRecord{root, {ID: "subagents/a", State: "done", UpdatedAt: at(20)}}, "working"},
		{"a worker has a question", []StatusRecord{root, {ID: "subagents/a", State: "blocked", Kind: "question", UpdatedAt: at(20)}}, "working"},
		{"a worker asks for permission", []StatusRecord{root, {ID: "a", State: "blocked", Kind: "permission", UpdatedAt: at(20)}}, "blocked"},
		{"the agent goes on beside a worker's prompt", []StatusRecord{{ID: "a", State: "blocked", Kind: "permission", UpdatedAt: at(20)}, {State: "done", UpdatedAt: at(25)}}, "blocked"},
		{"the newest of the agent", []StatusRecord{{State: "done", UpdatedAt: at(30)}, root}, "done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := AgentStatus(tc.records)
			if ok != (tc.want != "") || got.State != tc.want {
				t.Fatalf("status = %+v, found = %v, want %q", got, ok, tc.want)
			}
		})
	}
}
