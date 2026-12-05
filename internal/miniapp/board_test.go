package miniapp

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func TestBoardFilterAssetIsBundledAndServedAsImmutableGzip(t *testing.T) {
	server := httptest.NewServer(New(fakeToken, func() int64 { return 42 }, nil, nil).Handler())
	defer server.Close()

	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	response, err := client.Get(server.URL + "/board-filter-1.49.0.js")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Encoding") != "gzip" ||
		response.Header.Get("Cache-Control") != "public, max-age=604800, immutable" ||
		response.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("Board SDK response: status=%d headers=%v", response.StatusCode, response.Header)
	}
	reader, err := gzip.NewReader(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(reader)
	reader.Close()
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("third_party/board-filter-1.49.0.js")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("served Board SDK differs from the versioned bundle: served=%d bundled=%d bytes", len(got), len(want))
	}
}

func TestBoardFixtureKeepsUnknownEmptyAndSameFolderSessionsDistinct(t *testing.T) {
	data, err := os.ReadFile("testdata/board/control-state.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Agents []struct {
			Folder   string `json:"folder"`
			RexState string `json:"rexState"`
			Topic    *struct {
				Thread int64 `json:"thread"`
				Conv   int64 `json:"conv"`
			} `json:"topic"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	states := map[string]int{}
	folders := map[string]map[int64]bool{}
	for _, agent := range fixture.Agents {
		states[agent.RexState]++
		if agent.Topic == nil || agent.Topic.Thread <= 0 || agent.Topic.Conv <= 0 {
			continue
		}
		if folders[agent.Folder] == nil {
			folders[agent.Folder] = map[int64]bool{}
		}
		folders[agent.Folder][agent.Topic.Conv] = true
	}
	for _, state := range []string{"working", "blocked", "idle", "done", "error", "unknown", ""} {
		if states[state] == 0 {
			t.Errorf("fixture does not include rexState %q", state)
		}
	}
	if len(folders["/tmp/rex-tg-board-fixture/api"]) < 2 {
		t.Fatal("fixture needs two distinct linked sessions in one folder")
	}
}
