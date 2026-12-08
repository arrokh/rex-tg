package claude

import (
	"context"
	"crypto/sha256"
	"debug/elf"
	"debug/macho"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"

	"rex-tg/internal/install"
)

// ManagedDirect is an explicit /new launch selector, not a shell command.
const ManagedDirect = "managed-direct"

// ManagedCux opts in to a native cux wrapper and a pinned native Claude child.
const ManagedCux = "managed-cux"

// ManagedExec is the private exec entry point in rex-tg. It starts only a
// verified native Claude executable with a controlled environment.
const ManagedExec = "exec-managed-claude-v1"

var nativeSessionID = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

// ValidNativeSessionID reports whether the value can select an exact session.
func ValidNativeSessionID(id string) bool { return nativeSessionID.MatchString(id) }

type managedFileID struct {
	Device, Inode uint64
	Size, ModTime int64
}

// ManagedLaunch pins both executables and the hook-installed config directory.
// Directory contents can change; replacing the directory changes its identity.
type ManagedLaunch struct {
	Profile, Executable, Shim        string
	claudeChild                      string
	profile, executable, shim, child managedFileID
}

func ResolveManagedLaunch(home string, argv []string) (ManagedLaunch, error) {
	cux := len(argv) == 4 && argv[0] == ManagedCux
	if (!cux && (len(argv) != 3 || argv[0] != ManagedDirect)) || !filepath.IsAbs(home) || !filepath.IsAbs(argv[2]) ||
		filepath.Clean(argv[1]) != argv[1] || argv[1] != filepath.Join(home, ".claude") {
		return ManagedLaunch{}, errors.New("managed Claude launch needs exactly managed-direct, the absolute hook-installed .claude directory, and an absolute native Claude executable")
	}
	profile, err := filepath.EvalSymlinks(argv[1])
	if err != nil {
		return ManagedLaunch{}, errors.New("cannot resolve the managed Claude config directory")
	}
	home, err = filepath.EvalSymlinks(home)
	if err != nil || profile != filepath.Join(home, ".claude") {
		return ManagedLaunch{}, errors.New("managed Claude config must be the local hook-installed .claude directory, not a profile symlink")
	}
	pid, err := managedIdentity(profile, true)
	if err != nil {
		return ManagedLaunch{}, err
	}
	bin, err := filepath.EvalSymlinks(argv[2])
	if err != nil {
		return ManagedLaunch{}, errors.New("cannot resolve the managed Claude executable")
	}
	bid, err := managedIdentity(bin, false)
	if err != nil || !nativeExecutable(bin) {
		return ManagedLaunch{}, errors.New("managed Claude needs a native executable, not an interpreter script or wrapper")
	}
	shim, err := os.Executable()
	if err != nil {
		return ManagedLaunch{}, errors.New("cannot locate the managed Claude launcher")
	}
	shim, err = filepath.EvalSymlinks(shim)
	if err != nil {
		return ManagedLaunch{}, errors.New("cannot resolve the managed Claude launcher")
	}
	sid, err := managedIdentity(shim, false)
	if err != nil {
		return ManagedLaunch{}, err
	}
	paths := install.DefaultPaths(home, install.StablePath(shim, install.FileExists))
	settings, err := os.Lstat(paths.ClaudeSettings)
	if err != nil || !settings.Mode().IsRegular() || !install.InspectClaude(paths).Installed() {
		return ManagedLaunch{}, errors.New("managed Claude needs current rex-tg hooks in the selected .claude directory")
	}
	m := ManagedLaunch{Profile: profile, Executable: bin, Shim: shim, profile: pid, executable: bid, shim: sid}
	if cux {
		if filepath.Base(bin) != "cux" || !filepath.IsAbs(argv[3]) {
			return ManagedLaunch{}, errors.New("managed cux needs a native cux executable named cux and an absolute Claude executable")
		}
		child, err := filepath.EvalSymlinks(argv[3])
		if err != nil || child == bin || !nativeExecutable(child) {
			return ManagedLaunch{}, errors.New("managed cux needs a separate native Claude executable")
		}
		identity, err := managedIdentity(child, false)
		if err != nil {
			return ManagedLaunch{}, err
		}
		m.claudeChild, m.child = child, identity
		if err := m.checkCuxConfig(); err != nil {
			return ManagedLaunch{}, err
		}
	}
	return m, nil
}

func managedIdentity(path string, dir bool) (managedFileID, error) {
	info, err := os.Stat(path)
	if err != nil || (dir && !info.IsDir()) || (!dir && (!info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0)) {
		return managedFileID{}, errors.New("managed Claude file has the wrong type or permissions")
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Ino == 0 {
		return managedFileID{}, errors.New("cannot identify managed Claude file")
	}
	id := managedFileID{Device: uint64(st.Dev), Inode: st.Ino}
	if !dir {
		id.Size, id.ModTime = info.Size(), info.ModTime().UnixNano()
	}
	return id, nil
}

func nativeExecutable(path string) bool {
	switch runtime.GOOS {
	case "darwin":
		if f, err := macho.Open(path); err == nil {
			defer f.Close()
			return f.Type == macho.TypeExec
		}
		if f, err := macho.OpenFat(path); err == nil {
			defer f.Close()
			for _, arch := range f.Arches {
				if arch.Type != macho.TypeExec {
					return false
				}
			}
			return len(f.Arches) != 0
		}
	case "linux":
		if f, err := elf.Open(path); err == nil {
			defer f.Close()
			return f.Type == elf.ET_EXEC || f.Type == elf.ET_DYN
		}
	}
	return false
}

func (m ManagedLaunch) Fingerprint() string {
	pin := []any{ManagedExec, m.Profile, m.Executable, m.Shim, m.profile, m.executable, m.shim}
	if m.claudeChild != "" {
		pin = append(pin, ManagedCux, m.claudeChild, m.child)
	}
	data, _ := json.Marshal(pin)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (m ManagedLaunch) Argv(nativeID string) []string {
	argv := []string{m.Shim, ManagedExec, m.Profile, m.Executable, m.Fingerprint()}
	if m.claudeChild != "" {
		argv = append(argv, ManagedCux, m.claudeChild)
	}
	if nativeID != "" {
		argv = append(argv, nativeID)
	}
	return argv
}

// MatchesTranscript requires the same canonical file Claude will look up in
// the pinned profile and CWD. Do not guess a project path by transcript ID.
func (m ManagedLaunch) MatchesTranscript(cwd, nativeID, transcript string) bool {
	if !ValidNativeSessionID(nativeID) || !filepath.IsAbs(cwd) ||
		transcript != filepath.Join(m.Profile, "projects", projectDirName(cwd), nativeID+".jsonl") {
		return false
	}
	resolved, err := filepath.EvalSymlinks(transcript)
	return err == nil && resolved == transcript
}

// managedEnvironment keeps only Rex routing and fixed local values. In
// particular, Rex's environment must not select Claude credentials/providers.
func (m ManagedLaunch) managedEnvironment(getenv func(string) string) ([]string, error) {
	block := getenv("REX_BLOCK")
	if block == "" {
		return nil, errors.New("managed Claude requires a Rex block")
	}
	home := filepath.Dir(m.Profile)
	env := []string{
		"HOME=" + home,
		"PATH=" + filepath.Join(home, ".local", "bin") + ":/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin",
		"TERM=xterm-256color", "LANG=en_US.UTF-8",
		"REX_BLOCK=" + block, "REX_SESSION=" + getenv("REX_SESSION"),
		"CLAUDE_CONFIG_DIR=" + m.Profile,
	}
	if m.claudeChild != "" {
		env = append(env, "CUX_CLAUDE_BIN="+m.claudeChild)
	}
	return env, nil
}

func (m ManagedLaunch) nativeArgv(nativeID string) []string {
	argv := []string{m.Executable}
	if nativeID != "" {
		argv = append(argv, "--resume", nativeID)
	}
	return argv
}

// ExecManaged rechecks the pin at exec time. Exec keeps the Rex child's PID;
// a successful launch leaves neither a shell nor a wrapper process in front.
func ExecManaged(args []string, getenv func(string) string) error {
	if len(args) < 3 {
		return errors.New("invalid managed Claude launch arguments")
	}
	selector := []string{ManagedDirect, args[0], args[1]}
	tail := args[3:]
	if len(tail) >= 2 && tail[0] == ManagedCux {
		selector = []string{ManagedCux, args[0], args[1], tail[1]}
		tail = tail[2:]
	}
	if len(tail) > 1 || len(tail) == 1 && !ValidNativeSessionID(tail[0]) {
		return errors.New("invalid managed Claude launch arguments")
	}
	m, err := ResolveManagedLaunch(filepath.Dir(args[0]), selector)
	if err != nil {
		return err
	}
	if m.Fingerprint() != args[2] {
		return errors.New("managed Claude launch pin changed before exec")
	}
	env, err := m.managedEnvironment(getenv)
	if err != nil {
		return err
	}
	var nativeID string
	if len(tail) == 1 {
		nativeID = tail[0]
	}
	if m.claudeChild != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		version := exec.CommandContext(ctx, m.Executable, "--version")
		version.Env = env
		out, err := version.Output()
		if err != nil || strings.TrimSpace(string(out)) != "cux 0.4.1" {
			return errors.New("managed cux requires the verified native cux 0.4.1")
		}
		if err := m.checkCuxConfig(); err != nil {
			return err
		}
	}
	return fmt.Errorf("exec managed Claude: %w", syscall.Exec(m.Executable, m.nativeArgv(nativeID), env))
}

// cux 0.4.1 reads this file from HOME when XDG_CONFIG_HOME is unset.
// Require explicit safe values instead of accepting cux's replay defaults.
func (m ManagedLaunch) checkCuxConfig() error {
	path := filepath.Join(filepath.Dir(m.Profile), ".config", "cux", "config.json")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return errors.New("managed cux needs a regular ~/.config/cux/config.json")
	}
	data, err := os.ReadFile(path)
	var cfg struct {
		AutoResume  *bool   `json:"auto_resume"`
		AutoMessage *string `json:"auto_message"`
	}
	if err != nil || json.Unmarshal(data, &cfg) != nil ||
		cfg.AutoResume == nil || *cfg.AutoResume || cfg.AutoMessage == nil || *cfg.AutoMessage != "" {
		return errors.New("managed cux needs auto_resume=false and an empty auto_message")
	}
	return nil
}
