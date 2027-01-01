package rex

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestStreamSplitter(t *testing.T) {
	stream := "snapshot\x1b_rex1;42;{\"type\":\"resize\",\"cols\":80,\"rows\":24}\x1b\\one \x1b_rex1;7;{\"type\":\"resize\"}\x1b\\ two\x1b_rex1;42;{\"type\":\"child_exited\"}\x1b\\end"
	for size := 1; size <= len(stream); size++ { // cut everywhere
		var out strings.Builder
		var msgs []streamMessage
		p := &streamSplitter{mark: []byte("\x1b_rex1;42;")}
		for b := []byte(stream); len(b) > 0; b = b[min(size, len(b)):] {
			p.feed(b[:min(size, len(b))], func(o []byte) { out.Write(o) }, func(m streamMessage) { msgs = append(msgs, m) })
		}
		// A message with another nonce is the program's own output.
		if want := "one \x1b_rex1;7;{\"type\":\"resize\"}\x1b\\ twoend"; out.String() != want {
			t.Fatalf("size %d: output %q, want %q", size, out.String(), want)
		}
		if want := []streamMessage{{"resize", 80, 24}, {Type: "child_exited"}}; !reflect.DeepEqual(msgs, want) {
			t.Fatalf("size %d: messages %+v", size, msgs)
		}
	}
}

// fakeServer speaks enough of Rex's protocol for one Live.
func fakeServer(t *testing.T, busy ...time.Duration) (endpoint string, calls chan string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "rx") // a socket path must be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	calls = make(chan string, 32)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/control", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"rex.control.v1"}})
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		_, _, _ = c.Read(ctx)
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"welcome","protocol":"rex.control.v1"}`))
		for {
			_, b, err := c.Read(ctx)
			if err != nil {
				return
			}
			var m struct {
				ID, Method string
				Payload    struct {
					SessionID string `json:"session_id"`
					Args      map[string]any
				}
			}
			_ = json.Unmarshal(b, &m)
			name := m.Method[strings.LastIndex(m.Method, ".")+1:]
			answer := `{}`
			switch name {
			case "connect":
				answer = `{"ticket":"` + base64.RawURLEncoding.EncodeToString(make([]byte, 16)) + `"}`
			case "format":
				answer = `{"content":"the screen"}`
			case "resize":
				name = "resize " + strings.Join([]string{str(m.Payload.Args["columns"]), str(m.Payload.Args["rows"])}, "x")
			}
			calls <- name
			reply := `{"type":"response","id":"` + m.ID + `","payload":` + answer + `}`
			if name == "attach" && m.Payload.SessionID == "session:gone" {
				m.Payload.Args = map[string]any{"data": "refuse"}
			}
			switch m.Payload.Args["data"] {
			case "refuse":
				reply = `{"type":"response","id":"` + m.ID + `","error":{"code":"not_found","message":"gone"}}`
			case "drop":
				return
			}
			_ = c.Write(ctx, websocket.MessageText, []byte(reply))
		}
	})
	mux.HandleFunc("/api/data", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"rex.data.terminal.v1"}})
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		_, _, _ = c.Read(ctx)
		welcome := make([]byte, 32)
		welcome[0], welcome[24] = 0x81, 42
		_ = c.Write(ctx, websocket.MessageBinary, welcome)
		_ = c.Write(ctx, websocket.MessageBinary, []byte("snapshot\x1b_rex1;42;{\"type\":\"resize\",\"cols\":47,\"rows\":30}\x1b\\"))
		for _, d := range busy { // a program that never rests, for this long
			for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(3 * time.Millisecond) {
				_ = c.Write(ctx, websocket.MessageBinary, []byte("."))
			}
		}
		time.Sleep(300 * time.Millisecond)
		_ = c.Write(ctx, websocket.MessageBinary, []byte("later"))
		<-ctx.Done()
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return "unix://" + sock, calls
}

func str(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestLive(t *testing.T) {
	endpoint, calls := fakeServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	l, err := DialLive(ctx, endpoint, "S1", "B1", 5, 9999) // out of the limits
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for _, want := range []string{"attach", "own_block", "resize 20x200", "connect"} {
		if got := <-calls; got != want {
			t.Fatalf("call %q, want %q", got, want)
		}
	}
	for _, want := range []LiveEvent{{Cols: 47, Rows: 30}, {Seed: []byte("the screen")}, {Data: []byte("later")}} {
		if got := <-l.Events(); !reflect.DeepEqual(got, want) {
			t.Errorf("event %+v, want %+v", got, want)
		}
	}
	if err := l.Write(ctx, "a"); err != nil {
		t.Error(err)
	}
	var refused *CallError
	if err := l.Write(ctx, "refuse"); !errors.As(err, &refused) || refused.Code != "not_found" {
		t.Errorf("a refused write: %v", err)
	}
	if err := l.Write(ctx, "drop"); err == nil || errors.As(err, &refused) {
		t.Errorf("a dropped write must stay unknown: %v", err)
	}
	if _, open := <-l.Events(); open {
		t.Error("events go on after the connection dropped")
	}
	if _, err := DialLive(ctx, "https://host:1", "S1", "B1", 80, 24); err == nil {
		t.Error("a remote server was dialed")
	}
}

// A program that draws all the time does not keep the page empty: the first
// screen comes at once, and a second one, with the output after it, soon.
func TestLiveOfABusyPane(t *testing.T) {
	endpoint, calls := fakeServer(t, 2*time.Second)
	go func() {
		for range calls { // many reads of the screen
		}
	}()
	start := time.Now()
	l, err := DialLive(context.Background(), endpoint, "S1", "B1", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var kinds []string
	var at []time.Duration
	for e := range l.Events() {
		switch {
		case e.Seed != nil:
			kinds, at = append(kinds, "seed"), append(at, time.Since(start))
		case e.Data != nil:
			kinds, at = append(kinds, "data"), append(at, time.Since(start))
		}
		if len(kinds) == 3 {
			break
		}
	}
	if strings.Join(kinds, " ") != "seed seed data" || at[0] > seedLimit/2 || at[1] < seedLimit || at[1] > 3*seedLimit {
		t.Errorf("%v at %v", kinds, at)
	}
}
