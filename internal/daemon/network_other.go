//go:build !darwin

package daemon

import "context"

func networkChangeSignals(context.Context) <-chan struct{} { return nil }
