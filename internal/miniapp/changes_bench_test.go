package miniapp

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
)

// A repository with 5000 files, a few of them changed, on a branch.
func BenchmarkChanges(b *testing.B) {
	root := changesRepo(b)
	for i := range 5000 {
		write(b, filepath.Join(root, fmt.Sprint("d", i%50), fmt.Sprint("f", i, ".txt")), "a\nb\n")
	}
	gitT(b, root, "add", "-A")
	gitT(b, root, "commit", "-q", "-m", "files")
	gitT(b, root, "checkout", "-q", "-b", "feature")
	write(b, filepath.Join(root, "main.go"), "package main // 2\n")
	gitT(b, root, "commit", "-q", "-am", "two")
	for i := range 20 {
		write(b, filepath.Join(root, "d1", fmt.Sprint("new", i)), "x\n")
		write(b, filepath.Join(root, fmt.Sprint("d", i), fmt.Sprint("f", i, ".txt")), "c\n")
	}
	ctx := context.Background()
	b.Run("list", func(b *testing.B) {
		for b.Loop() {
			if _, err := ListChanges(ctx, root, "", TurnRange{}); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("all", func(b *testing.B) {
		for b.Loop() {
			if _, err := AllChanges(ctx, root, TurnRange{}); err != nil {
				b.Fatal(err)
			}
		}
	})
}
