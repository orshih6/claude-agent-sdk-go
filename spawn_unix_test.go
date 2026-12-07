//go:build unix

package claude

import (
	"context"
	"os/exec"
	"os/user"
	"strings"
	"testing"
)

func TestRunAsUserSetsCredentials(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	for _, name := range []string{me.Username, me.Uid} {
		cmd := exec.Command("true")
		if err := runAsUser(cmd, name); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		c := cmd.SysProcAttr.Credential
		if c == nil || jsonRepr(c.Uid) != me.Uid || jsonRepr(c.Gid) != me.Gid || len(c.Groups) != 0 {
			t.Fatalf("%s: credential = %+v", name, c)
		}
	}
	if err := runAsUser(exec.Command("true"), "no-such-user-xyz"); err == nil {
		t.Fatal("unknown user must fail")
	}
	err = NewSubprocessTransport(&Options{CLIPath: "/bin/true", User: "no-such-user-xyz"}).Connect(context.Background())
	if err == nil || !strings.Contains(err.Error(), "as user no-such-user-xyz") {
		t.Fatalf("Connect err = %v", err)
	}
}
