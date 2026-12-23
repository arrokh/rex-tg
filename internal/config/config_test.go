package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/agents"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDashboardConfig(t *testing.T) {
	home := t.TempDir()
	cfg := Default(home)
	if cfg.Dashboard.Timezone != "" || cfg.MetricsPath() != filepath.Join(home, ".local/state/rex-tg/metrics.db") {
		t.Fatal("unexpected dashboard defaults")
	}
	cfg, err := Load(write(t, "[state]\ndir='~/custom'\n[dashboard]\ntimezone='Asia/Jakarta'"), home)
	if err != nil || cfg.Dashboard.Timezone != "Asia/Jakarta" || cfg.MetricsPath() != filepath.Join(home, "custom/metrics.db") {
		t.Fatal("dashboard config", err)
	}
	for _, zone := range []string{"Local", "Not/AZone", "../unsupported"} {
		if _, err := Load(write(t, "[dashboard]\ntimezone='"+zone+"'"), home); err == nil || !strings.Contains(err.Error(), "dashboard.timezone") {
			t.Errorf("zone %q: %v", zone, err)
		}
	}
}

func TestDefaultRexCLIFindsCurrentAppSupportInstall(t *testing.T) {
	home := t.TempDir()
	cli := filepath.Join(home, "Library", "Application Support", "com.superlogical.rex", "RexServer", "Versions", "Current", "Rex Server.app", "Contents", "MacOS", "rex")
	if err := os.MkdirAll(filepath.Dir(cli), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cli, []byte("fixture"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := Default(home).Rex.CLI; got != cli {
		t.Fatalf("default Rex CLI = %q, want installed path %q", got, cli)
	}
}

func TestDefaultRexCLIFallsBackToAnAppBundlePath(t *testing.T) {
	const current = "/Applications/Rex.app/Contents/Helpers/Rex Server.rex/Contents/MacOS/rex"
	const legacy = "/Applications/Rex Beta.app/Contents/Helpers/Rex Server.rex/Contents/MacOS/rex"
	if got := defaultRexCLI(t.TempDir()); got != current && got != legacy {
		t.Fatalf("default Rex CLI fallback = %q, want a supported app-bundle path", got)
	}
}

func TestLoadMigratesMissingLegacyRexCLI(t *testing.T) {
	home := t.TempDir()
	want := filepath.Join(home, "Library", "Application Support", "com.superlogical.rex", "RexServer", "Versions", "Current", "Rex Server.app", "Contents", "MacOS", "rex")
	if err := os.MkdirAll(filepath.Dir(want), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(want, []byte("fixture"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := write(t, `[rex]
cli = "/Applications/Rex Beta.app/Contents/Helpers/Rex Server.rex/Contents/MacOS/rex"
`)
	got, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	if got.Rex.CLI != want {
		t.Fatalf("migrated Rex CLI = %q, want %q", got.Rex.CLI, want)
	}
}

func TestLoadPreservesCustomMissingRexCLI(t *testing.T) {
	const custom = "/custom/rex"
	got, err := Load(write(t, `[rex]
cli = "/custom/rex"
`), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got.Rex.CLI != custom {
		t.Fatalf("custom Rex CLI = %q, want %q", got.Rex.CLI, custom)
	}
}

func TestTelegramLongPoll(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{
		{"", time.Minute}, {"1s", time.Second}, {"25s", 25 * time.Second}, {"60s", time.Minute}, {"0s", 0}, {"1.5s", 0}, {"61s", 0},
	} {
		body := "[telegram]\n"
		if tc.value != "" {
			body += "long_poll = \"" + tc.value + "\"\n"
		}
		c, err := Load(write(t, body), t.TempDir())
		if tc.want == 0 {
			if err == nil || !strings.Contains(err.Error(), "long_poll") {
				t.Errorf("%q: %v", tc.value, err)
			}
		} else if err != nil || c.Telegram.LongPoll.Duration != tc.want {
			t.Errorf("%q: got %v, %v", tc.value, c.Telegram.LongPoll, err)
		}
	}
}

func TestDefaults(t *testing.T) {
	c := Default("/h")
	if got := c.Display.ProgressDelay.Duration; got != 5*time.Second {
		t.Errorf("progress delay = %s", got)
	}
	if c.Telegram.RatePerSecond != 1 || c.Telegram.RateBurst != 5 {
		t.Errorf("telegram = %+v", c.Telegram)
	}
	if c.Rex.ScanInterval.Duration != 30*time.Second || c.Rex.NewSession != "rex-tg" {
		t.Errorf("rex = %+v", c.Rex)
	}
	if c.Display.MessageLength != 1500 {
		t.Errorf("message_length = %d, want 1500", c.Display.MessageLength)
	}
	if c.Display.TurnImages != 4 {
		t.Errorf("turn_images = %d, want 4", c.Display.TurnImages)
	}
	// Drafts are off; turned on, they go at the fastest speed.
	if c.Display.Stream || c.Display.StreamInterval.Duration != MinStreamInterval {
		t.Errorf("stream %v every %v, want off, every %v", c.Display.Stream, c.Display.StreamInterval.Duration, MinStreamInterval)
	}
	// cux runs claude as its child, so a pane with cux in front is Claude Code.
	if got := strings.Join(c.Agents.ClaudeArgv0, " "); got != "claude cux" {
		t.Errorf("claude_argv0 = %q", got)
	}
	if got := c.Agents.ClaudeExecGlob[0]; got != "/h/.local/share/claude/versions/*" {
		t.Errorf("glob = %q", got)
	}
	if c.Display.Mode != "progress" || c.Display.Backfill != 3 || !c.Display.ShowMacPrompts {
		t.Errorf("display = %+v", c.Display)
	}
	if !c.Agents.AutoOpenTopics {
		t.Error("auto_open_topics = false, want true")
	}
	if c.InputSettings.QueueExpiry.Duration != 30*time.Minute || c.InputSettings.BusyAfterTyping.Duration != 15*time.Second ||
		c.InputSettings.JoinWindow.Duration != 300*time.Millisecond || c.InputSettings.JoinWindowLong.Duration != 1500*time.Millisecond ||
		c.InputSettings.WhileBusy != "steer" || c.Display.ProgressAnimation.Duration != 0 || c.Display.ProgressEditInterval.Duration != time.Minute || c.Display.RichMessages ||
		c.Display.SummaryAfter.Duration != 2*time.Minute {
		t.Errorf("input = %+v", c.InputSettings)
	}
	if c.DBPath() != "/h/.local/state/rex-tg/rex-tg.db" || c.SpoolDir() != "/h/.local/state/rex-tg/spool" ||
		c.LogDir() != "/h/.local/state/rex-tg/logs" || c.LockPath() != "/h/.local/state/rex-tg/daemon.lock" ||
		!strings.HasPrefix(c.UploadDir(), c.State.Dir) {
		t.Errorf("paths: %s %s %s %s %s", c.DBPath(), c.SpoolDir(), c.LogDir(), c.LockPath(), c.UploadDir())
	}
	if !c.Voice.EnableSTT || !c.Voice.AutoProcessSTT || c.Voice.DisableSTT || c.Voice.HexCLI != "" {
		t.Errorf("voice defaults = %+v, want STT and auto processing on, disable off", c.Voice)
	}
	cl := c.Input(agents.Claude)
	if cl.PasteEnterDelay.Duration != 300*time.Millisecond || cl.WhileWorking != "steer" ||
		len(cl.InterruptKeys) != 1 || cl.InterruptKeys[0] != "escape" {
		t.Errorf("claude = %+v", cl)
	}
	if len(cl.Answers) != 0 || len(c.Input(agents.Codex).Answers) != 0 || len(c.Input(agents.Pi).Answers) != 0 ||
		cl.AllowUnknownPermissionAnswers || c.Input(agents.Codex).AllowUnknownPermissionAnswers || c.Input(agents.Pi).AllowUnknownPermissionAnswers {
		t.Errorf("fallback answers must be opt-in: claude=%+v codex=%+v pi=%+v", cl, c.Input(agents.Codex), c.Input(agents.Pi))
	}
	if got := c.Input("nope"); got.WhileWorking != "" {
		t.Errorf("unknown runtime = %+v", got)
	}
	for rt, want := range map[agents.Runtime]string{agents.Pi: "pi", agents.Claude: "claude", agents.Codex: "codex"} {
		if l := c.Input(rt).Launch; len(l) != 1 || l[0] != want {
			t.Errorf("%s launch = %q", rt, l)
		}
	}
}

func TestLoadAcceptsLegacyProgressAnimationSetting(t *testing.T) {
	c, err := Load(write(t, "[display]\nprogress_animation = \"500ms\"\n"), "/h")
	if err != nil {
		t.Fatal(err)
	}
	if c.Display.ProgressAnimation.Duration != 500*time.Millisecond {
		t.Errorf("legacy animation = %v", c.Display.ProgressAnimation.Duration)
	}
}

func TestLoadMissingGivesDefaults(t *testing.T) {
	c, err := Load(filepath.Join(t.TempDir(), "none.toml"), "/h")
	if err != nil {
		t.Fatal(err)
	}
	if c.Display.Mode != "progress" {
		t.Errorf("mode = %q", c.Display.Mode)
	}
}

func TestLoad(t *testing.T) {
	p := write(t, `
[telegram]
rate_per_second = 2.5
rate_burst = 9

[rex]
cli = "~/bin/rex"
scan_interval = "10s"
new_session = "agents"
new_folders = ["~/work/app/", " /srv/site "]

[agents]
auto_open_topics = false
pi_argv0 = ["pi", "pi2"]
claude_exec_glob = ["~/vers/*"]

[agents.claude]
launch = ["claude", "--model", "opus"]
paste_enter_delay = "500ms"
while_working = "queue"
allow_unknown_permission_answers = true
answers = [{label="1 Yes", keys=["1"]}]

[display]
mode = "final"
backfill = 5
show_mac_prompts = false
progress_delay = "3s"
send_files = [".PDF", " csv "]
stream = true
stream_interval = "2s"
message_length = 2000
rich_messages = true

[input]
queue_expiry = "1h"
max_upload_mb = 7

[voice]
hex_cli = "~/bin/hex"
enable_stt = false
auto_process_stt = false
disable_stt = true
language = "en"

[state]
dir = "~/st"
`)
	c, err := Load(p, "/h")
	if err != nil {
		t.Fatal(err)
	}
	if c.Telegram.RatePerSecond != 2.5 || c.Telegram.RateBurst != 9 {
		t.Errorf("telegram = %+v", c.Telegram)
	}
	if c.Rex.CLI != "/h/bin/rex" || c.Rex.ScanInterval.Duration != 10*time.Second || c.Rex.NewSession != "agents" {
		t.Errorf("rex = %+v", c.Rex)
	}
	if strings.Join(c.Rex.NewFolders, ",") != "/h/work/app,/srv/site" {
		t.Errorf("new folders = %q", c.Rex.NewFolders)
	}
	if c.Agents.AutoOpenTopics || len(c.Agents.PiArgv0) != 2 || c.Agents.ClaudeExecGlob[0] != "/h/vers/*" {
		t.Errorf("agents = %+v", c.Agents)
	}
	if c.Agents.ClaudeArgv0[0] != "claude" {
		t.Error("untouched default lost")
	}
	cl := c.Input(agents.Claude)
	if cl.PasteEnterDelay.Duration != 500*time.Millisecond || cl.WhileWorking != "queue" || !cl.AllowUnknownPermissionAnswers || len(cl.Answers) != 1 {
		t.Errorf("claude = %+v", cl)
	}
	if cl.InterruptKeys[0] != "escape" {
		t.Error("claude interrupt default lost")
	}
	if strings.Join(cl.Launch, " ") != "claude --model opus" || c.Input(agents.Pi).Launch[0] != "pi" {
		t.Errorf("launch: claude %q, pi %q", cl.Launch, c.Input(agents.Pi).Launch)
	}
	if len(c.Input(agents.Codex).Answers) != 0 {
		t.Errorf("codex fallback should be empty unless configured: %+v", c.Input(agents.Codex).Answers)
	}
	if strings.Join(c.Display.SendFiles, ",") != "pdf,csv" || !c.Display.Stream || c.Display.StreamInterval.Duration != 2*time.Second || c.Display.MessageLength != 2000 || !c.Display.RichMessages {
		t.Errorf("send files %q, stream %v", c.Display.SendFiles, c.Display.Stream)
	}
	if c.Display.Mode != "final" || c.Display.Backfill != 5 || c.Display.ShowMacPrompts || c.Display.ProgressDelay.Duration != 3*time.Second {
		t.Errorf("display = %+v", c.Display)
	}
	if c.InputSettings.QueueExpiry.Duration != time.Hour || c.InputSettings.MaxUploadMB != 7 {
		t.Errorf("input = %+v", c.InputSettings)
	}
	if c.Voice.HexCLI != "/h/bin/hex" || c.Voice.EnableSTT || c.Voice.AutoProcessSTT || !c.Voice.DisableSTT || c.Voice.Language != "en" {
		t.Errorf("voice = %+v", c.Voice)
	}
	if c.State.Dir != "/h/st" || c.DBPath() != "/h/st/rex-tg.db" {
		t.Errorf("state = %+v", c.State)
	}
}

func TestLoadAcceptsLegacyWhisperSettings(t *testing.T) {
	c, err := Load(write(t, `[voice]
whisper_cli = "/usr/local/bin/whisper-cli"
model = "/models/base.bin"
`), "/h")
	if err != nil {
		t.Fatal(err)
	}
	if c.Voice.LegacyWhisperCLI != "/usr/local/bin/whisper-cli" || c.Voice.LegacyWhisperModel != "/models/base.bin" {
		t.Errorf("legacy voice settings = %+v", c.Voice)
	}
	if !c.Voice.EnableSTT || !c.Voice.AutoProcessSTT {
		t.Errorf("new voice defaults = %+v", c.Voice)
	}
}

func TestLoadErrors(t *testing.T) {
	tests := []struct{ name, body, want string }{
		{"unknown key", "[telegram]\nrate_per_sec = 1\n", "rate_per_sec"},
		{"unknown table", "[nope]\nx = 1\n", "nope"},
		{"bad duration", "[rex]\nscan_interval = \"soon\"\n", "duration"},
		{"negative duration", "[rex]\nscan_interval = \"-1s\"\n", "negative"},
		{"bad mode", "[display]\nmode = \"loud\"\n", "display.mode"},
		{"bad while working", "[agents.pi]\nwhile_working = \"x\"\n", "while_working"},
		{"bad while busy", "[input]\nwhile_busy = \"later\"\n", "input.while_busy"},
		{"empty launch", "[agents.codex]\nlaunch = []\n", "agents.codex.launch"},
		{"blank launch", "[agents.pi]\nlaunch = [\" \"]\n", "agents.pi.launch"},
		{"syntax", "[rex\n", "parse"},
		{"relative state dir", "[state]\ndir = \"state\"\n", "absolute"},
		{"proxy scheme", "[telegram]\nproxy = \"ftp://p.example:21\"\n", "socks5h"},
		{"proxy no host", "[telegram]\nproxy = \"socks5://\"\n", "host"},
		{"fallback not a bool", "[telegram]\nfallback = \"yes\"\n", "fallback"},
		{"proxy not a url", "[telegram]\nproxy = \"nonsense\"\n", "telegram.proxy"},
		{"plain http api", "[telegram]\napi_base = \"http://api.telegram.org\"\n", "https"},
		{"empty new session", "[rex]\nnew_session = \" \"\n", "rex.new_session"},
		{"new session read as an option", "[rex]\nnew_session = \"-x\"\n", "rex.new_session"},
		{"new session with a newline", "[rex]\nnew_session = \"a\\nb\"\n", "rex.new_session"},
		{"relative new folder", "[rex]\nnew_folders = [\"work/app\"]\n", "rex.new_folders"},
		{"empty new folder", "[rex]\nnew_folders = [\"\"]\n", "rex.new_folders"},
		{"a path as a file type", "[display]\nsend_files = [\"a/pdf\"]\n", "display.send_files"},
		{"an empty file type", "[display]\nsend_files = [\"\"]\n", "display.send_files"},
		{"drafts too fast", "[display]\nstream_interval = \"500ms\"\n", "display.stream_interval"},
		{"messages too long", "[display]\nmessage_length = 5000\n", "display.message_length"},
		{"messages too short", "[display]\nmessage_length = 10\n", "display.message_length"},
		{"too many turn images", "[display]\nturn_images = 11\n", "display.turn_images"},
		{"negative turn images", "[display]\nturn_images = -1\n", "display.turn_images"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(write(t, tc.body), "/h")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestDurationText(t *testing.T) {
	var d Duration
	if err := d.UnmarshalText([]byte("1m30s")); err != nil || d.Duration != 90*time.Second {
		t.Fatalf("d = %v, err = %v", d, err)
	}
	b, _ := d.MarshalText()
	if string(b) != "1m30s" {
		t.Errorf("marshal = %s", b)
	}
	if err := d.UnmarshalText([]byte("x")); err == nil {
		t.Error("want error")
	}
}

func TestProxyConfig(t *testing.T) {
	c, err := Load(write(t, "[telegram]\n"), "/h")
	if err != nil || c.TelegramProxy() != nil {
		t.Fatalf("default: %v, %v", c.TelegramProxy(), err)
	}
	for _, p := range []string{"http://h:8080", "https://h", "socks5://u:" + "pw@127.0.0.1:1080", "socks5h://h:1080"} {
		c, err := Load(write(t, "[telegram]\nproxy = \""+p+"\"\n"), "/h")
		if err != nil || c.TelegramProxy() == nil || c.TelegramProxy().Hostname() == "" {
			t.Errorf("%s: %v", p, err)
		}
	}
	// The fake password is split, so secret scanners do not read a whole
	// URL with a password (AGENTS.md).
	_, err = Load(write(t, "[telegram]\nproxy = \"ftp://u:"+"secretpw@h\"\n"), "/h")
	if err == nil || strings.Contains(err.Error(), "secretpw") {
		t.Errorf("err = %v, must not hold the password", err)
	}
}

// Plain http is allowed only for a local test server.
func TestLocalHTTPAPIBaseIsAllowed(t *testing.T) {
	for _, base := range []string{"http://127.0.0.1:8080", "http://localhost:9000", "https://api.telegram.org"} {
		if _, err := Load(write(t, "[telegram]\napi_base = \""+base+"\"\n"), "/h"); err != nil {
			t.Errorf("%s: %v", base, err)
		}
	}
}

func TestChoices(t *testing.T) {
	c, err := Load(write(t, "[agents.claude.choices]\nmodel = [\"opus\", \"claude-x\"]\n"), "/h")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Input(agents.Claude).Choices["model"]; len(got) != 2 || got[1] != "claude-x" {
		t.Errorf("choices = %v", got)
	}
	if got := c.Input(agents.Pi).Choices["model"]; len(got) != 0 {
		t.Errorf("default choices = %v", got)
	}
	if _, err := Load(write(t, "[agents.codex.choices]\nmodel = [\"a b\"]\n"), "/h"); err == nil || !strings.Contains(err.Error(), "agents.codex.choices.model") {
		t.Errorf("a bad value gave %v", err)
	}
}

func TestFallbackConfig(t *testing.T) {
	c, err := Load(write(t, ""), "/h")
	if err != nil || !c.Telegram.Fallback {
		t.Fatalf("default: %v, %v", c.Telegram.Fallback, err)
	}
	c, err = Load(write(t, "[telegram]\nfallback = false\n"), "/h")
	if err != nil || c.Telegram.Fallback {
		t.Fatalf("off: %v, %v", c.Telegram.Fallback, err)
	}
}

// With tailnet_only, the Mini App runs only behind a listen address that
// other devices cannot reach.
func TestMiniAppProblem(t *testing.T) {
	for _, c := range []struct {
		listen  string
		tailnet bool
		url     string
		bad     bool
	}{
		{"127.0.0.1:8770", true, "https://mac.example.ts.net:8443", false},
		{"[::1]:8770", true, "https://mac.example.ts.net:8443", false},
		{"localhost:8770", true, "https://mac.example.ts.net:8443", false},
		{"0.0.0.0:8770", true, "https://mac.example.ts.net:8443", true},
		{":8770", true, "https://mac.example.ts.net:8443", true},
		{"192.168.1.5:8770", true, "https://mac.example.ts.net:8443", true},
		{"8770", true, "https://mac.example.ts.net:8443", true},
		{"0.0.0.0:8770", false, "https://mac.example.ts.net:8443", false}, // the user's own choice, without the tailnet check
		{"0.0.0.0:8770", true, "", false},                                 // the Mini App is off anyway
	} {
		var cfg Config
		cfg.MiniApp.Listen, cfg.MiniApp.TailnetOnly, cfg.MiniApp.URL = c.listen, c.tailnet, c.url
		if got := cfg.MiniAppProblem(); (got != "") != c.bad {
			t.Errorf("%q tailnet=%v url=%q: %q", c.listen, c.tailnet, c.url, got)
		}
	}
}
