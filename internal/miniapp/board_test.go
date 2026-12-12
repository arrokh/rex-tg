package miniapp

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestUISDKAssetsAreBundledAndServedFromTheMiniApp(t *testing.T) {
	server := httptest.NewServer(New(fakeToken, func() int64 { return 42 }, nil, nil).Handler())
	defer server.Close()

	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	want, err := os.ReadFile("third_party/ui-sdk-0.1.0-beta.24.js")
	if err != nil {
		t.Fatal(err)
	}
	scriptURL := fmt.Sprintf("/ui-sdk-0.1.0-beta.24.js?v=%.12x", sha256.Sum256(want))
	response, err := client.Get(server.URL + scriptURL)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Encoding") != "gzip" ||
		response.Header.Get("Cache-Control") != "public, max-age=604800, immutable" ||
		response.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("UI SDK response: status=%d headers=%v", response.StatusCode, response.Header)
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
	if !bytes.Equal(got, want) || len(got) < 150<<10 {
		t.Fatalf("served UI SDK differs from the versioned bundle: served=%d bundled=%d bytes", len(got), len(want))
	}

	css, err := client.Get(server.URL + "/ui-sdk-0.1.0-beta.24.css")
	if err != nil {
		t.Fatal(err)
	}
	defer css.Body.Close()
	cssBytes, err := io.ReadAll(css.Body)
	if err != nil {
		t.Fatal(err)
	}
	wantCSS, err := os.ReadFile("third_party/ui-sdk-0.1.0-beta.24.css")
	if err != nil {
		t.Fatal(err)
	}
	if css.StatusCode != http.StatusOK || css.Header.Get("Content-Type") != "text/css; charset=utf-8" ||
		css.Header.Get("Cache-Control") != "public, max-age=604800, immutable" || !bytes.Equal(cssBytes, wantCSS) {
		t.Fatalf("UI SDK CSS response: status=%d headers=%v", css.StatusCode, css.Header)
	}

	shell := string(appHTML)
	uiSDKScript := strings.Index(shell, `<script src="`+scriptURL+`">`)
	appScript := strings.Index(shell, "/app.js")
	if uiSDKScript < 0 ||
		uiSDKScript > appScript ||
		!strings.Contains(shell, "ui-sdk-0.1.0-beta.24.css") {
		t.Fatal("the shell must load the pinned UI SDK before the Board code")
	}
	js := string(appJS)
	for _, required := range []string{
		"/api/local/redeem", "ui-radio-group", "ui-dialog", "api/annotate/send",
		"api/control/peek", "peekSheet", "topicIdentity", "Peek conversation",
		"can_send_prompts", "rex-tg.board.pending.", "openBoardPrompt",
		"window.addEventListener(\"online\"",
	} {
		if !strings.Contains(js, required) {
			t.Errorf("Board script is missing %q", required)
		}
	}
	if strings.Contains(js, "RexBoardFilter") || strings.Contains(js, "board-filter-1.49.0.js") {
		t.Fatal("the retired Board filter SDK is still referenced")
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
