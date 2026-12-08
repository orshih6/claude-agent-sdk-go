package claude

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// DefaultOAuthTokenFile is the conventional place for a `claude setup-token`
// token, for Options.OAuthTokenFile. Keep it readable only by its owner.
const DefaultOAuthTokenFile = "~/.config/claude-cli/oauth-token"

const oauthTokenEnv = "CLAUDE_CODE_OAUTH_TOKEN"

// applyOAuthTokenFile sets CLAUDE_CODE_OAUTH_TOKEN in env from
// o.OAuthTokenFile when no other login was chosen.
func applyOAuthTokenFile(env map[string]string, o *Options) {
	if o == nil || o.OAuthTokenFile == "" || env[oauthTokenEnv] != "" || env["CLAUDE_CONFIG_DIR"] != "" {
		return
	}
	path := o.OAuthTokenFile
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			o.logger().Warn("claude: OAuthTokenFile: no home folder", "err", err)
			return
		}
		path = filepath.Join(home, rest)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			o.logger().Warn("claude: OAuthTokenFile unreadable; using the CLI's own login", "path", path, "err", err)
		}
		return
	}
	if tok := strings.TrimSpace(string(b)); tok != "" {
		env[oauthTokenEnv] = tok
	}
}
