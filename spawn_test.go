package claude

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"os/user"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

func TestBaseEnvReplacesTheInheritedEnvironment(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "ghp_secret")
	env := strings.Join(NewSubprocessTransport(&Options{BaseEnv: []string{"PATH=/usr/bin", "HOME=/sandbox"}, Env: map[string]string{"EXTRA": "1"}}).buildEnv(), "\n")
	if strings.Contains(env, "GITHUB_TOKEN") {
		t.Fatal("BaseEnv must not inherit this process's environment")
	}
	for _, want := range []string{"PATH=/usr/bin", "HOME=/sandbox", "EXTRA=1", "CLAUDE_CODE_ENTRYPOINT=sdk-go", sdkReadsSessionStateEnv + "=1"} {
		if !strings.Contains(env, want) {
			t.Errorf("missing %s", want)
		}
	}
}

func TestBaseEnvReachesTheCLIAndConfigureCommandRuns(t *testing.T) {
	rec := t.TempDir() + "/rec.json"
	exe, _ := os.Executable()
	t.Setenv("GITHUB_TOKEN", "ghp_secret")
	var configured atomic.Bool
	var pid, started atomic.Int64
	o := &Options{CLIPath: exe, BaseEnv: []string{"PATH=" + os.Getenv("PATH")},
		Env: map[string]string{"FAKE_CLAUDE_SCENARIO": "echo", "FAKE_CLAUDE_RECORD": rec},
		ConfigureCommand: func(cmd *exec.Cmd) {
			configured.Store(true)
			if cmd.Path == "" || cmd.Stdin == nil {
				t.Error("hook must see the prepared command")
			}
		},
		OnProcessStart: func(p *os.Process) { started.Store(int64(p.Pid)) }}
	c := NewClient(o)
	if err := c.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	pid.Store(int64(c.t.(*SubprocessTransport).cmd.Process.Pid))
	c.Close()
	if !configured.Load() || pid.Load() == 0 || started.Load() != pid.Load() {
		t.Fatal("ConfigureCommand not called")
	}
	var r struct{ Env []string }
	b, _ := os.ReadFile(rec)
	json.Unmarshal(b, &r)
	if strings.Contains(strings.Join(r.Env, "\n"), "GITHUB_TOKEN") {
		t.Fatal("the CLI saw a variable outside BaseEnv")
	}
}

func TestRunAsUserSetsCredentials(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix only")
	}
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
