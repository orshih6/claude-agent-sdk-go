//go:build windows

package claude

import (
	"errors"
	"os"
	"os/exec"
)

func setProcAttrs(cmd *exec.Cmd) {}

// Windows has no SIGTERM; terminate the process.
func terminate(p *os.Process) { _ = p.Kill() }

func runAsUser(cmd *exec.Cmd, name string) error {
	return errors.New("Options.User is not supported on Windows")
}
