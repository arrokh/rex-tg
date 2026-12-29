package miniapp

import "syscall"

// changeTime is a file's status change time in nanoseconds.
func changeTime(st *syscall.Stat_t) int64 { return st.Ctimespec.Nano() }
