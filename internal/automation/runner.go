package automation

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

const (
	PiTextTimeout = 5 * time.Minute
	MaxPiOutput   = 32 << 10

	codexListTimeout = 30 * time.Second
	maxCodexList     = 1 << 20
)

var ErrPiRunnerUnavailable = errors.New("pi runner is unavailable")

// ErrCodexRunnerUnavailable means that the one-shot Codex call could not run.
var ErrCodexRunnerUnavailable = errors.New("codex runner is unavailable")
var errOutputLimit = errors.New("pi output exceeded the limit")

// PiTextArgs is the complete capability boundary for the initial Pi preset:
// the reviewed prompt is its task input, and it has no tools, extensions, MCP, skills,
// prompt templates, project context, or saved session.
func PiTextArgs() []string {
	return []string{
		"--print", "--mode", "text", "--no-tools", "--no-extensions", "--no-mcp",
		"--no-skills", "--no-prompt-templates", "--no-context-files", "--no-approve",
		"--no-session",
	}
}

// RunPiText runs the approved text-only Pi preset in an empty temporary
// working directory. It never evaluates prompt text as shell syntax.
func RunPiText(parent context.Context, executable, prompt string) (string, error) {
	if executable == "" || strings.TrimSpace(prompt) == "" || len(prompt) > 4000 {
		return "", ErrPiRunnerUnavailable
	}
	return runText(parent, executable, PiTextArgs(), nil, prompt)
}

// CodexTextArgs is the one-shot Codex preset: the prompt comes on stdin, and
// the run saves no session and has no shell, hooks, apps, plugins, or MCP
// servers. The user's model and provider settings stay in force. servers names
// every MCP server of the user's configuration: Codex merges an override with
// the configuration, so an empty table would turn none of them off.
func CodexTextArgs(servers []string) []string {
	off := make([]string, 0, len(servers))
	for _, name := range servers {
		key, _ := json.Marshal(name) // a JSON string is a TOML string too
		off = append(off, string(key)+"={enabled=false}")
	}
	return []string{
		"exec", "--ephemeral", "--skip-git-repo-check", "--sandbox", "read-only", "--color", "never",
		"--disable", "shell_tool", "--disable", "hooks", "--disable", "apps", "--disable", "plugins",
		"-c", "mcp_servers={" + strings.Join(off, ",") + "}", "-",
	}
}

// RunCodexText runs the text-only Codex preset in an empty temporary folder.
// codexHome selects the profile; "" keeps the default one.
func RunCodexText(parent context.Context, executable, codexHome, prompt string) (string, error) {
	if executable == "" || strings.TrimSpace(prompt) == "" || len(prompt) > 4000 {
		return "", ErrCodexRunnerUnavailable
	}
	var env []string
	for _, kv := range os.Environ() {
		// The run belongs to no Rex pane.
		if !strings.HasPrefix(kv, "REX_") && (codexHome == "" || !strings.HasPrefix(kv, "CODEX_HOME=")) {
			env = append(env, kv)
		}
	}
	if codexHome != "" {
		env = append(env, "CODEX_HOME="+codexHome)
	}
	servers, err := codexMCPServers(parent, executable, env)
	if err != nil {
		return "", ErrCodexRunnerUnavailable // never run with servers that may be on
	}
	out, err := runText(parent, executable, CodexTextArgs(servers), env, prompt)
	if errors.Is(err, ErrPiRunnerUnavailable) {
		err = ErrCodexRunnerUnavailable
	}
	return out, err
}

// codexMCPServers names the MCP servers that Codex would start. The list can
// hold the user's secrets, so only the names leave this function.
func codexMCPServers(parent context.Context, executable string, env []string) ([]string, error) {
	workDir, cleanup, err := newEmptyWorkingDir()
	if err != nil {
		return nil, err
	}
	defer cleanup()
	ctx, cancel := context.WithTimeout(parent, codexListTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, "mcp", "list", "--json", "--disable", "apps", "--disable", "plugins")
	cmd.Dir = workDir
	cmd.Env = env
	out := &boundedOutput{limit: maxCodexList}
	cmd.Stdout = out
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	var list []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(out.String()), &list); err != nil {
		return nil, errors.New("codex gave no list of MCP servers")
	}
	names := make([]string, 0, len(list))
	for _, s := range list {
		if s.Name == "" {
			return nil, errors.New("codex listed an MCP server without a name")
		}
		names = append(names, s.Name)
	}
	return names, nil
}

// runText runs one text-only agent call. A nil env inherits the daemon's.
func runText(parent context.Context, executable string, args, env []string, prompt string) (string, error) {
	workDir, cleanup, err := newEmptyWorkingDir()
	if err != nil {
		return "", ErrPiRunnerUnavailable
	}
	defer cleanup()

	ctx, cancel := context.WithTimeout(parent, PiTextTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Dir = workDir
	cmd.Env = env
	cmd.Stdin = strings.NewReader(prompt)
	out := &boundedOutput{limit: MaxPiOutput}
	cmd.Stdout = out
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		switch {
		case out.exceeded:
			return "", errOutputLimit
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			return "", context.DeadlineExceeded
		default:
			return "", ErrPiRunnerUnavailable
		}
	}
	if out.exceeded {
		return "", errOutputLimit
	}
	result := strings.TrimSpace(strings.ToValidUTF8(out.String(), "�"))
	if result == "" {
		return "", errors.New("pi returned no text")
	}
	return result, nil
}

func newEmptyWorkingDir() (string, func(), error) {
	dir, err := os.MkdirTemp("", "rex-tg-automation-")
	if err != nil {
		return "", nil, err
	}
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}

type boundedOutput struct {
	strings.Builder
	limit    int
	exceeded bool
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	remaining := b.limit - b.Len()
	if remaining <= 0 {
		b.exceeded = true
		return 0, errOutputLimit
	}
	if len(p) > remaining {
		_, _ = b.Builder.Write(p[:remaining])
		b.exceeded = true
		return remaining, errOutputLimit
	}
	return b.Builder.Write(p)
}
