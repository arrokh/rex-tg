package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"rex-tg/internal/miniapp"
)

// attachTimeout is longer than the daemon's own waits (a scan, then the
// topic), so the daemon's answer comes first.
const attachTimeout = 60 * time.Second

// attachCmd links the agent session in this Rex pane to a Telegram topic, or
// tells which topic it has. It asks once: a request without an answer may
// have made the topic, so it is never repeated here.
func attachCmd(ctx context.Context, args []string, env Env) int {
	env = env.withDefaults()
	fs := newFlags("attach", env)
	configPath := fs.String("config", "", "config file")
	if code, stop := parseFlags(fs, args); stop {
		return code
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(env.Stderr, "rex-tg attach: "+format+"\n", a...)
		return 1
	}
	block := strings.TrimSpace(env.Getenv("REX_BLOCK"))
	if block == "" {
		return fail("this is not a Rex pane (REX_BLOCK is not set). Run it from an agent inside Rex.")
	}
	if env.Getenv(claudeJobEnv) != "" {
		return fail("this Claude Code session runs in the background, so its Rex pane is not known here. " +
			"Open its topic from /agents in Telegram.")
	}
	cfg, err := env.loadConfig(*configPath)
	if err != nil {
		return fail("%v", err)
	}
	base, err := localBoardBase(cfg.MiniApp.Listen)
	if err != nil {
		return fail("%v", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/local/attach", nil)
	if err != nil {
		return fail("%v", err)
	}
	req.Header.Set(miniapp.AttachBlockHeader, block)
	client := &http.Client{Timeout: attachTimeout, Transport: &http.Transport{Proxy: nil}} // loopback only
	resp, err := client.Do(req)
	if err != nil {
		return fail("no answer from the rex-tg daemon: %v\n"+
			"If a sandbox blocks local network access, run this command outside it. Otherwise check rex-tg doctor. "+
			"If the request timed out, look in Telegram before you try again.", err)
	}
	defer resp.Body.Close()
	var body struct {
		miniapp.AttachResult
		Error string `json:"error"`
	}
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&body)
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return fail("the running daemon is older than this command. Restart rex-tg, then try again.")
	case resp.StatusCode != http.StatusOK && body.Error != "":
		return fail("%s", body.Error)
	case resp.StatusCode != http.StatusOK || decodeErr != nil || body.Link == "":
		return fail("the daemon gave an answer that is not valid (HTTP %d). Look in Telegram before you try again.", resp.StatusCode)
	}
	if body.Status == miniapp.AttachExists {
		fmt.Fprintf(env.Stdout, "Already attached to the Telegram topic %q.\n%s\n", body.Name, body.Link)
	} else {
		fmt.Fprintf(env.Stdout, "Created the Telegram topic %q and attached this session.\n%s\n", body.Name, body.Link)
	}
	return 0
}
