package claude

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
	"regexp"
	"runtime"
	"syscall"

	"rex-tg/internal/install"
)

// ManagedDirect is an explicit /new launch selector, not a shell command.
const ManagedDirect = "managed-direct"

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
	Profile, Executable, Shim string
	profile, executable, shim managedFileID
}

func ResolveManagedLaunch(home string, argv []string) (ManagedLaunch, error) {
	if len(argv) != 3 || argv[0] != ManagedDirect || !filepath.IsAbs(home) || !filepath.IsAbs(argv[2]) ||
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
	return ManagedLaunch{Profile: profile, Executable: bin, Shim: shim, profile: pid, executable: bid, shim: sid}, nil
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
	data, _ := json.Marshal([]any{ManagedExec, m.Profile, m.Executable, m.Shim, m.profile, m.executable, m.shim})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (m ManagedLaunch) Argv(nativeID string) []string {
	argv := []string{m.Shim, ManagedExec, m.Profile, m.Executable, m.Fingerprint()}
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
	return []string{
		"HOME=" + home,
		"PATH=" + filepath.Join(home, ".local", "bin") + ":/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin",
		"TERM=xterm-256color", "LANG=en_US.UTF-8",
		"REX_BLOCK=" + block, "REX_SESSION=" + getenv("REX_SESSION"),
		"CLAUDE_CONFIG_DIR=" + m.Profile,
	}, nil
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
	if len(args) != 3 && len(args) != 4 || len(args) == 4 && !ValidNativeSessionID(args[3]) {
		return errors.New("invalid managed Claude launch arguments")
	}
	m, err := ResolveManagedLaunch(filepath.Dir(args[0]), []string{ManagedDirect, args[0], args[1]})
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
	if len(args) == 4 {
		nativeID = args[3]
	}
	return fmt.Errorf("exec managed Claude: %w", syscall.Exec(m.Executable, m.nativeArgv(nativeID), env))
}
