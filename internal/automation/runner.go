package automation

import (
	"context"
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
)

var ErrPiRunnerUnavailable = errors.New("pi runner is unavailable")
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
	workDir, cleanup, err := newEmptyWorkingDir()
	if err != nil {
		return "", ErrPiRunnerUnavailable
	}
	defer cleanup()

	ctx, cancel := context.WithTimeout(parent, PiTextTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, executable, PiTextArgs()...)
	cmd.Dir = workDir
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
