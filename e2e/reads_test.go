//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/rex"
)

// Rex answers the same over its socket as to its command, and both agree on what
// is gone.
func TestSocketReadsAreTheCommandsAnswers(t *testing.T) {
	t.Parallel()
	sock := startRex(t, "reads")
	ctx := context.Background()
	command := rex.New(rexBin, rex.WithServer("unix://"+sock))
	socket := rex.New(rexBin, rex.WithServer("unix://"+sock), rex.WithSocketReads())
	for name, script := range map[string]string{
		"text":   `printf '\033]0;the title\007\033[31mred\033[0m text\n\n  indented \n\n\n'; printf '\033]7501;state=idle:app=pi\033\\'; exec cat`,
		"empty":  `exec cat`,
		"long":   `for i in $(seq 3000); do echo "line $i ünï"; done; exec cat`,
		"screen": `printf '\033[?1049h\033[3;5Hfull screen'; exec cat`,
	} {
		if out, err := rexCmd(sock, "new", name, "--json", "--shell=none", "--", "/bin/bash", "-c", script).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	time.Sleep(time.Second)
	ss, err := command.Sessions(ctx)
	if err != nil || len(ss) != 4 {
		t.Fatalf("sessions %+v, %v", ss, err)
	}
	type answers struct {
		Process  rex.Process
		Status   []rex.StatusRecord
		Size     rex.PaneSize
		Title    string
		Text, VT string
	}
	ask := func(c *rex.Client, s, b string) (a answers) {
		t.Helper()
		var errs [6]error
		a.Process, errs[0] = c.Process(ctx, s, b)
		a.Status, errs[1] = c.ProgramStatus(ctx, s, b)
		a.Size, errs[2] = c.PaneSize(ctx, s, b)
		a.Title, errs[3] = c.Title(ctx, s, b)
		a.Text, errs[4] = c.Capture(ctx, s, b)
		a.VT, errs[5] = c.CaptureVT(ctx, s, b)
		for _, err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		return a
	}
	for _, s := range ss {
		bs, err := command.Blocks(ctx, s.ID)
		if err != nil || len(bs) != 1 {
			t.Fatal(bs, err)
		}
		start := time.Now()
		got := ask(socket, s.ID, bs[0].ID)
		took := time.Since(start)
		if want := ask(command, s.ID, bs[0].ID); !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\nsocket  %.900s\ncommand %.900s", s.Label, fmt.Sprintf("%+q", got.Text+got.VT), fmt.Sprintf("%+q", want.Text+want.VT))
		}
		t.Logf("%s: six answers in %v", s.Label, took)
	}
	bs, _ := command.Blocks(ctx, ss[0].ID)
	gone := strings.TrimRight(bs[0].ID, "0123456789abcdef") + "000000000000"
	if _, err := socket.Process(ctx, ss[0].ID, gone); !rex.IsGone(err) {
		t.Errorf("a block that is gone: %v", err)
	}
	if _, err := socket.Process(ctx, "session:01a2ce82-0000-7000-8000-000000000000", bs[0].ID); err == nil {
		t.Error("a session that is gone answers")
	}
}
