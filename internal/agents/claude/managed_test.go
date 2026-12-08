package claude

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"rex-tg/internal/install"
)

func managedLaunchFixture(t *testing.T) (home, profile, executable string) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin, err = filepath.EvalSymlinks(bin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := install.InstallClaude(install.DefaultPaths(home, bin)); err != nil {
		t.Fatal(err)
	}
	return home, filepath.Join(home, ".claude"), bin
}

func TestResolveManagedLaunchRules(t *testing.T) {
	home, profile, executable := managedLaunchFixture(t)
	script := filepath.Join(home, "claude-wrapper")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"default argv", []string{"claude"}},
		{"absolute argv only", []string{executable}},
		{"relative executable", []string{ManagedDirect, profile, "claude"}},
		{"other profile", []string{ManagedDirect, filepath.Join(home, "other"), executable}},
		{"extra flag", []string{ManagedDirect, profile, executable, "--continue"}},
		{"shell wrapper", []string{ManagedDirect, profile, script}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ResolveManagedLaunch(home, tc.args); err == nil {
				t.Fatal("accepted an unproven launch")
			}
		})
	}
	args := []string{ManagedDirect, profile, executable}
	m, err := ResolveManagedLaunch(home, args)
	if err != nil {
		t.Fatal(err)
	}
	// Even a newly hook-installed directory at the same path is a new profile.
	if err := os.Rename(profile, profile+".old"); err != nil {
		t.Fatal(err)
	}
	if _, err := install.InstallClaude(install.DefaultPaths(home, executable)); err != nil {
		t.Fatal(err)
	}
	changed, err := ResolveManagedLaunch(home, args)
	if err != nil || changed.Fingerprint() == m.Fingerprint() {
		t.Fatalf("profile replacement did not change the pin: err=%v", err)
	}
	if err := os.RemoveAll(profile); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(profile+".old", profile); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveManagedLaunch(home, args); err == nil {
		t.Fatal("managed launch accepted a profile symlink")
	}
}

func TestManagedLaunchUsesExactResumeArgsAndControlledEnvironment(t *testing.T) {
	home, profile, executable := managedLaunchFixture(t)
	m, err := ResolveManagedLaunch(home, []string{ManagedDirect, profile, executable})
	if err != nil {
		t.Fatal(err)
	}
	const id = "0b0e0000-1234-4abc-9876-123456789abc"
	base := []string{m.Shim, ManagedExec, profile, executable, m.Fingerprint()}
	if got := m.Argv(""); !slices.Equal(got, base) {
		t.Fatalf("initial shim argv = %q, want %q", got, base)
	}
	if got, want := m.Argv(id), append(base, id); !slices.Equal(got, want) {
		t.Fatalf("resume shim argv = %q, want %q", got, want)
	}
	if got, want := m.nativeArgv(id), []string{executable, "--resume", id}; !slices.Equal(got, want) {
		t.Fatalf("native resume argv = %q, want %q", got, want)
	}
	getenv := func(key string) string {
		return map[string]string{"REX_BLOCK": "block:one", "REX_SESSION": "session:one", "CLAUDE_CONFIG_DIR": "/other", "CLAUDE_CODE_USE_BEDROCK": "1"}[key]
	}
	got, err := m.managedEnvironment(getenv)
	if want := []string{
		"HOME=" + home, "PATH=" + filepath.Join(home, ".local", "bin") + ":/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin",
		"TERM=xterm-256color", "LANG=en_US.UTF-8", "REX_BLOCK=block:one", "REX_SESSION=session:one", "CLAUDE_CONFIG_DIR=" + profile,
	}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("managed env = %q, err=%v, want %q", got, err, want)
	}
	if err := ExecManaged([]string{profile, executable, m.Fingerprint(), "--continue"}, getenv); err == nil {
		t.Fatal("exec accepted a non-native resume ID")
	}
}
