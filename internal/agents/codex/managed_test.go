package codex

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"rex-tg/internal/install"
)

func managedCodexFixture(t *testing.T) (home, profile, executable string) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	profile = filepath.Join(home, "isolated-codex")
	if err := os.Mkdir(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	executable, err = os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		t.Fatal(err)
	}
	paths := install.DefaultPaths(home, install.StablePath(executable, install.FileExists))
	paths.CodexHooks = filepath.Join(profile, "hooks.json")
	if _, err := install.InstallCodex(paths); err != nil {
		t.Fatal(err)
	}
	return home, profile, executable
}

func TestResolveManagedLaunchRequiresCanonicalIsolatedHomeAndHooks(t *testing.T) {
	home, profile, executable := managedCodexFixture(t)
	m, err := ResolveManagedLaunch(home, []string{ManagedDirect, profile, executable})
	if err != nil {
		t.Fatal(err)
	}
	if m.Home != home || m.Profile != profile || m.Executable != executable {
		t.Fatalf("resolved launch = %+v", m)
	}
	if got, want := m.Argv(), []string{m.Shim, ManagedExec, home, profile, executable, m.Fingerprint()}; !reflect.DeepEqual(got, want) {
		t.Fatalf("managed argv = %q, want %q", got, want)
	}

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"ordinary launch", []string{"codex"}},
		{"relative home", []string{ManagedDirect, profile, "codex"}},
		{"extra argument", []string{ManagedDirect, profile, executable, "--resume"}},
		{"default profile", []string{ManagedDirect, filepath.Join(home, ".codex"), executable}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ResolveManagedLaunch(home, tc.args); err == nil {
				t.Fatal("accepted an unproven launch")
			}
		})
	}

	alias := filepath.Join(home, "profile-alias")
	if err := os.Symlink(profile, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveManagedLaunch(home, []string{ManagedDirect, alias, executable}); err == nil {
		t.Fatal("accepted a symlink CODEX_HOME")
	}
	if err := os.Symlink(profile, filepath.Join(home, ".codex")); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveManagedLaunch(home, []string{ManagedDirect, profile, executable}); err == nil {
		t.Fatal("accepted the resolved default ~/.codex profile")
	}
}

func TestManagedLaunchUsesPinnedExecutableAndExactCodexHomeEnvironment(t *testing.T) {
	home, profile, executable := managedCodexFixture(t)
	m, err := ResolveManagedLaunch(home, []string{ManagedDirect, profile, executable})
	if err != nil {
		t.Fatal(err)
	}
	getenv := func(key string) string {
		return map[string]string{
			"REX_BLOCK": "block:one", "REX_SESSION": "session:one",
			"CODEX_HOME": "/ambient/codex", "OPENAI_API_KEY": "ambient-secret",
			"AWS_PROFILE": "ambient-profile", "PATH": "/ambient/path",
		}[key]
	}
	gotEnv, err := m.managedEnvironment(getenv)
	wantEnv := []string{
		"HOME=" + home,
		"PATH=" + filepath.Join(home, ".local", "bin") + ":/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin",
		"TERM=xterm-256color", "LANG=en_US.UTF-8", "REX_BLOCK=block:one", "REX_SESSION=session:one",
		"CODEX_HOME=" + profile,
	}
	if err != nil || !reflect.DeepEqual(gotEnv, wantEnv) {
		t.Fatalf("managed env = %q, err=%v, want %q", gotEnv, err, wantEnv)
	}
	if strings.Contains(strings.Join(gotEnv, "\n"), "ambient") || strings.Contains(strings.Join(gotEnv, "\n"), "secret") {
		t.Fatalf("ambient environment leaked: %q", gotEnv)
	}
	if got, want := m.nativeArgv(), []string{executable, "--no-daemon"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("native argv = %q, want %q", got, want)
	}

	called := false
	var execPath string
	var execArgv, execEnv []string
	args := []string{home, profile, executable, m.Fingerprint()}
	err = execManaged(args, getenv, func(path string, argv, env []string) error {
		called, execPath, execArgv, execEnv = true, path, argv, env
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "exec managed Codex") || !called {
		t.Fatalf("execManaged error=%v called=%v", err, called)
	}
	if execPath != executable || !reflect.DeepEqual(execArgv, []string{executable, "--no-daemon"}) || !reflect.DeepEqual(execEnv, wantEnv) {
		t.Fatalf("exec boundary path=%q argv=%q env=%q", execPath, execArgv, execEnv)
	}
	const nativeID = "native-session-id"
	if got, want := m.ResumeArgv(nativeID), append(m.Argv(), nativeID); !reflect.DeepEqual(got, want) {
		t.Fatalf("managed resume argv = %q, want %q", got, want)
	}
	called = false
	resumeArgs := []string{home, profile, executable, m.Fingerprint(), nativeID}
	err = execManaged(resumeArgs, getenv, func(path string, argv, env []string) error {
		called, execPath, execArgv, execEnv = true, path, argv, env
		return nil
	})
	if err == nil || !called || execPath != executable ||
		!reflect.DeepEqual(execArgv, []string{executable, "resume", "--no-daemon", nativeID}) || !reflect.DeepEqual(execEnv, wantEnv) {
		t.Fatalf("exact resume exec path=%q argv=%q env=%q called=%v err=%v", execPath, execArgv, execEnv, called, err)
	}
	called = false
	if err := execManaged(append(args, "resume", "shell"), getenv, func(string, []string, []string) error { called = true; return nil }); err == nil || called {
		t.Fatalf("invalid selector args reached exec: err=%v called=%v", err, called)
	}
}

func TestManagedLaunchMatchesOnlyCanonicalExactProfileTranscript(t *testing.T) {
	home, profile, executable := managedCodexFixture(t)
	m, err := ResolveManagedLaunch(home, []string{ManagedDirect, profile, executable})
	if err != nil {
		t.Fatal(err)
	}
	const id = "native-session-id"
	path := filepath.Join(profile, "sessions", "2026", "11", "11", "rollout-test-"+id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("native transcript"), 0600); err != nil {
		t.Fatal(err)
	}
	if !m.MatchesTranscript(id, path) {
		t.Fatalf("did not accept exact pinned rollout path %q", path)
	}
	for _, changed := range []string{
		filepath.Join(profile, "sessions", "2026", "11", "12", filepath.Base(path)),
		filepath.Join(profile, "sessions", "2026", "11", "11", "latest.jsonl"),
		filepath.Join(home, ".codex", "sessions", "2026", "11", "11", filepath.Base(path)),
		path + ".alias",
	} {
		if m.MatchesTranscript(id, changed) {
			t.Errorf("accepted non-pinned/non-exact transcript path %q", changed)
		}
	}
}

func TestManagedExecRefusesUnknownHookProofBeforeExec(t *testing.T) {
	home, profile, executable := managedCodexFixture(t)
	if err := os.WriteFile(filepath.Join(profile, "hooks.json"), []byte(`{"hooks":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	called := false
	err := execManaged([]string{home, profile, executable, "fingerprint"}, func(key string) string {
		if key == "REX_BLOCK" {
			return "block:one"
		}
		return ""
	}, func(string, []string, []string) error { called = true; return nil })
	if err == nil || called {
		t.Fatalf("unknown hook proof reached exec: err=%v called=%v", err, called)
	}
}

func TestManagedLaunchFingerprintChangesWhenProfileIsReplaced(t *testing.T) {
	home, profile, executable := managedCodexFixture(t)
	m, err := ResolveManagedLaunch(home, []string{ManagedDirect, profile, executable})
	if err != nil {
		t.Fatal(err)
	}
	old := profile + ".old"
	if err := os.Rename(profile, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	paths := install.DefaultPaths(home, install.StablePath(m.Shim, install.FileExists))
	paths.CodexHooks = filepath.Join(profile, "hooks.json")
	if _, err := install.InstallCodex(paths); err != nil {
		t.Fatal(err)
	}
	changed, err := ResolveManagedLaunch(home, []string{ManagedDirect, profile, executable})
	if err != nil || changed.Fingerprint() == m.Fingerprint() {
		t.Fatalf("replacement did not change profile pin: err=%v", err)
	}
}
