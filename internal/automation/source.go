package automation

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ReadFileObservation reads a small ready record from a regular file whose
// resolved path remains inside home. The file content is data, never a prompt.
func ReadFileObservation(path, home string) (Observation, error) {
	root, err := filepath.EvalSymlinks(home)
	if err != nil {
		return Observation{}, errors.New("automation source home is unavailable")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return Observation{}, errors.New("invalid automation source path")
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return Observation{}, errors.New("automation source is unavailable")
	}
	rel, err := filepath.Rel(root, real)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return Observation{}, errors.New("automation source must be a file inside the home folder")
	}
	target, err := os.Stat(real)
	if err != nil || !target.Mode().IsRegular() || target.Size() > 4096 {
		return Observation{}, errors.New("automation source must be a regular file no larger than 4 KiB")
	}

	// O_NONBLOCK prevents a path swapped to a FIFO between Stat and Open from
	// hanging the daemon's core loop. Regular files ignore this flag.
	f, err := os.OpenFile(abs, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return Observation{}, errors.New("automation source is unavailable")
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || opened.Size() > 4096 {
		return Observation{}, errors.New("automation source must be a regular file no larger than 4 KiB")
	}
	if !os.SameFile(opened, target) {
		return Observation{}, errors.New("automation source changed while it was being checked")
	}
	record, err := ReadObservation(io.LimitReader(f, 4097))
	if err != nil {
		return Observation{}, err
	}
	return record, nil
}
