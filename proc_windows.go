//go:build windows

package claude

import (
	"os"
	"os/exec"
)

func setProcAttrs(cmd *exec.Cmd) {}

// Windows has no SIGTERM; terminate the process.
func terminate(p *os.Process) { _ = p.Kill() }
