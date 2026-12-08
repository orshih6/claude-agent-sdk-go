package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func envOf(o *Options) string {
	return strings.Join(NewSubprocessTransport(o).buildEnv(), "\n")
}

func TestOAuthTokenFile(t *testing.T) {
	t.Setenv(oauthTokenEnv, "")
	os.Unsetenv(oauthTokenEnv)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	os.Unsetenv("CLAUDE_CONFIG_DIR")
	home := t.TempDir()
	t.Setenv("HOME", home)
	file := filepath.Join(home, "tok")
	if err := os.WriteFile(file, []byte("  from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if env := envOf(&Options{}); strings.Contains(env, oauthTokenEnv) {
		t.Fatal("no OAuthTokenFile: nothing added")
	}
	if env := envOf(&Options{OAuthTokenFile: file}); !strings.Contains(env, oauthTokenEnv+"=from-file\n") && !strings.HasSuffix(env, oauthTokenEnv+"=from-file") {
		t.Fatalf("token from file, trimmed: %s", env)
	}
	if env := envOf(&Options{OAuthTokenFile: "~/tok"}); !strings.Contains(env, oauthTokenEnv+"=from-file") {
		t.Fatal("~/ expands to the home folder")
	}
	if env := envOf(&Options{OAuthTokenFile: filepath.Join(home, "missing")}); strings.Contains(env, oauthTokenEnv) {
		t.Fatal("missing file: CLI's own login")
	}
	if env := envOf(&Options{OAuthTokenFile: file, Env: map[string]string{oauthTokenEnv: "explicit"}}); !strings.Contains(env, oauthTokenEnv+"=explicit") || strings.Contains(env, "from-file") {
		t.Fatal("an explicit Env token wins")
	}
	if env := envOf(&Options{OAuthTokenFile: file, Env: map[string]string{"CLAUDE_CONFIG_DIR": "/x"}}); strings.Contains(env, "from-file") {
		t.Fatal("CLAUDE_CONFIG_DIR chooses another login")
	}
	t.Setenv(oauthTokenEnv, "inherited")
	if env := envOf(&Options{OAuthTokenFile: file}); strings.Contains(env, "from-file") {
		t.Fatal("an inherited token wins")
	}
	if env := envOf(&Options{OAuthTokenFile: file, UnsetEnv: []string{oauthTokenEnv}}); !strings.Contains(env, "from-file") {
		t.Fatal("UnsetEnv of the inherited token lets the file apply")
	}
}
