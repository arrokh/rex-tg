package codex

import (
	"crypto/sha256"
	"debug/elf"
	"debug/macho"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"rex-tg/internal/install"
)

// ManagedDirect is an explicit /new launch selector, not a shell command.
const ManagedDirect = "managed-direct"

// ManagedExec is the versioned private exec entry point in rex-tg.
const ManagedExec = "exec-managed-codex-v1"

type managedFileID struct {
	Device, Inode uint64
	Size, ModTime int64
}

// ManagedLaunch pins an isolated CODEX_HOME, its Rex hooks, and both executables.
type ManagedLaunch struct {
	Home, Profile, Executable, Shim string
	home, profile, executable, shim managedFileID
}

// ResolveManagedLaunch accepts only an absolute canonical CODEX_HOME and a
// native Codex executable. The selected home must already have current Rex hooks.
func ResolveManagedLaunch(home string, argv []string) (ManagedLaunch, error) {
	if len(argv) != 3 || argv[0] != ManagedDirect || !filepath.IsAbs(home) ||
		!filepath.IsAbs(argv[1]) || !filepath.IsAbs(argv[2]) ||
		filepath.Clean(argv[1]) != argv[1] || filepath.Clean(argv[2]) != argv[2] {
		return ManagedLaunch{}, errors.New("managed Codex launch needs exactly managed-direct, an absolute CODEX_HOME, and an absolute native Codex executable")
	}
	canonicalHome, err := filepath.EvalSymlinks(home)
	if err != nil || canonicalHome != filepath.Clean(home) {
		return ManagedLaunch{}, errors.New("cannot resolve the managed Codex user's home")
	}
	profile, err := filepath.EvalSymlinks(argv[1])
	if err != nil || profile != argv[1] {
		return ManagedLaunch{}, errors.New("managed CODEX_HOME must be an existing canonical directory, not a symlink")
	}
	defaultProfile := filepath.Join(canonicalHome, ".codex")
	if resolved, err := filepath.EvalSymlinks(defaultProfile); err == nil {
		defaultProfile = resolved
	}
	if profile == defaultProfile {
		return ManagedLaunch{}, errors.New("managed Codex needs an isolated CODEX_HOME, not the default ~/.codex profile")
	}
	homeID, err := managedIdentity(canonicalHome, true)
	if err != nil {
		return ManagedLaunch{}, err
	}
	profileID, err := managedIdentity(profile, true)
	if err != nil {
		return ManagedLaunch{}, err
	}
	bin, err := filepath.EvalSymlinks(argv[2])
	if err != nil {
		return ManagedLaunch{}, errors.New("cannot resolve the managed Codex executable")
	}
	binID, err := managedIdentity(bin, false)
	if err != nil || !nativeExecutable(bin) {
		return ManagedLaunch{}, errors.New("managed Codex needs a native executable, not an interpreter script or wrapper")
	}
	shim, err := os.Executable()
	if err != nil {
		return ManagedLaunch{}, errors.New("cannot locate the managed Codex launcher")
	}
	shim, err = filepath.EvalSymlinks(shim)
	if err != nil {
		return ManagedLaunch{}, errors.New("cannot resolve the managed Codex launcher")
	}
	shimID, err := managedIdentity(shim, false)
	if err != nil {
		return ManagedLaunch{}, err
	}
	hooksPath := filepath.Join(profile, "hooks.json")
	hooks, err := os.Lstat(hooksPath)
	if err != nil || !hooks.Mode().IsRegular() {
		return ManagedLaunch{}, errors.New("managed CODEX_HOME needs a regular hooks.json with current rex-tg hooks")
	}
	paths := install.DefaultPaths(canonicalHome, install.StablePath(shim, install.FileExists))
	paths.CodexHooks = hooksPath
	if !install.InspectCodex(paths).Installed() {
		return ManagedLaunch{}, errors.New("managed CODEX_HOME needs current rex-tg hooks in its hooks.json")
	}
	return ManagedLaunch{Home: canonicalHome, Profile: profile, Executable: bin, Shim: shim,
		home: homeID, profile: profileID, executable: binID, shim: shimID}, nil
}

func managedIdentity(path string, dir bool) (managedFileID, error) {
	info, err := os.Stat(path)
	if err != nil || (dir && !info.IsDir()) || (!dir && (!info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0)) {
		return managedFileID{}, errors.New("managed Codex file has the wrong type or permissions")
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Ino == 0 {
		return managedFileID{}, errors.New("cannot identify managed Codex file")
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
	data, _ := json.Marshal([]any{ManagedExec, m.Home, m.Profile, m.Executable, m.Shim,
		m.home, m.profile, m.executable, m.shim})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Argv is passed directly to Rex; the private selector has no shell parser.
func (m ManagedLaunch) Argv() []string {
	return []string{m.Shim, ManagedExec, m.Home, m.Profile, m.Executable, m.Fingerprint()}
}

func (m ManagedLaunch) nativeArgv() []string { return []string{m.Executable, "--no-daemon"} }

func (m ManagedLaunch) nativeResumeArgv(nativeID string) []string {
	return []string{m.Executable, "resume", "--no-daemon", nativeID}
}

// ResumeArgv passes one exact native ID through the managed exec boundary.
func (m ManagedLaunch) ResumeArgv(nativeID string) []string {
	return append(m.Argv(), nativeID)
}

// MatchesTranscript accepts only a canonical rollout in this pinned profile's
// dated sessions tree. The caller separately verifies its session_meta header.
func (m ManagedLaunch) MatchesTranscript(nativeID, transcript string) bool {
	if nativeID == "" || !filepath.IsAbs(transcript) || filepath.Clean(transcript) != transcript {
		return false
	}
	rel, err := filepath.Rel(filepath.Join(m.Profile, "sessions"), transcript)
	if err != nil || rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." {
		return false
	}
	parts := strings.Split(rel, string(filepath.Separator))
	if len(parts) != 4 || len(parts[0]) != 4 || len(parts[1]) != 2 || len(parts[2]) != 2 ||
		!digits(parts[0]) || !digits(parts[1]) || !digits(parts[2]) ||
		!strings.HasPrefix(parts[3], "rollout-") || !strings.HasSuffix(parts[3], ".jsonl") {
		return false
	}
	resolved, err := filepath.EvalSymlinks(transcript)
	return err == nil && resolved == transcript
}

func digits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

func (m ManagedLaunch) managedEnvironment(getenv func(string) string) ([]string, error) {
	block := getenv("REX_BLOCK")
	if block == "" {
		return nil, errors.New("managed Codex requires a Rex block")
	}
	return []string{
		"HOME=" + m.Home,
		"PATH=" + filepath.Join(m.Home, ".local", "bin") + ":/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin",
		"TERM=xterm-256color", "LANG=en_US.UTF-8",
		"REX_BLOCK=" + block, "REX_SESSION=" + getenv("REX_SESSION"),
		"CODEX_HOME=" + m.Profile,
	}, nil
}

// ExecManaged rechecks the pin at exec time. It starts Codex without a shell or wrapper.
func ExecManaged(args []string, getenv func(string) string) error {
	return execManaged(args, getenv, syscall.Exec)
}

func execManaged(args []string, getenv func(string) string, exec func(string, []string, []string) error) error {
	if len(args) != 4 && len(args) != 5 || len(args) == 5 && args[4] == "" {
		return errors.New("invalid managed Codex launch arguments")
	}
	m, err := ResolveManagedLaunch(args[0], []string{ManagedDirect, args[1], args[2]})
	if err != nil {
		return err
	}
	if m.Fingerprint() != args[3] {
		return errors.New("managed Codex launch pin changed before exec")
	}
	env, err := m.managedEnvironment(getenv)
	if err != nil {
		return err
	}
	argv := m.nativeArgv()
	if len(args) == 5 {
		argv = m.nativeResumeArgv(args[4])
	}
	return fmt.Errorf("exec managed Codex: %w", exec(m.Executable, argv, env))
}
