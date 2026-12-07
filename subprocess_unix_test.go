//go:build !windows

package claude

import (
	"context"
	"runtime"
	"syscall"
	"testing"
	"time"
)

func TestSubprocessCloseEscalatesToKill(t *testing.T) {
	if testing.Short() || runtime.GOOS == "windows" {
		t.Skip("takes ~10 s")
	}
	c := NewClient(fakeOpts(t, "stubborn", nil))
	if err := c.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	pid := c.t.(*SubprocessTransport).cmd.Process.Pid
	start := time.Now()
	c.Close()
	d := time.Since(start)
	if d < 9*time.Second || d > 14*time.Second {
		t.Fatalf("Close took %v; want ~10 s (5 s grace, SIGTERM ignored, 5 s, SIGKILL)", d)
	}
	if err := syscall.Kill(pid, 0); err == nil {
		t.Fatal("process still alive after Close")
	}
}
