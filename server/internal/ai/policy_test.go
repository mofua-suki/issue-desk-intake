package ai

import (
	"slices"
	"strings"
	"testing"
)

func TestCodexPolicyProtectsAntigravityDirectories(t *testing.T) {
	config := Security{ProtectedReadDirs: []string{"/dev/shm/issue-desk-antigravity/", "/data/agy"}}
	args := policy(config, "/data/agy", true)
	permissions := args[len(args)-1]
	for _, want := range []string{`"/dev/shm/issue-desk-antigravity"="deny"`, `"/data/agy"="deny"`} {
		if !strings.Contains(permissions, want) {
			t.Errorf("permissions lack %s: %s", want, permissions)
		}
	}
}

func TestCodexPolicyOmitsNestedTokenDenyUnderProtectedDirectory(t *testing.T) {
	config := Security{
		TokenFiles: []string{
			"/data/agy/antigravity-cli/antigravity-oauth-token",
			"/data/agy/work/credentials/token",
			"/data/agy/tool-and-token/token",
			"/data/agy-other/credentials/token",
			"/state/private/token",
			"/etc/private/token",
		},
		ProtectedReadDirs: []string{"/data/agy/", "/"},
		ToolExecutables:   []string{"/data/agy/work/codex", "/data/agy/tool-and-token/codex"},
	}
	args := policy(config, "/work", false)
	permissions := args[len(args)-1]
	for _, redundant := range []string{`"/data/agy/antigravity-cli"=`, `"/data/agy/tool-and-token"=`} {
		if strings.Contains(permissions, redundant) {
			t.Errorf("redundant nested rule %s: %s", redundant, permissions)
		}
	}
	for _, want := range []string{
		`"/data/agy"="deny"`,
		`"/data/agy/work"="read"`, `"/data/agy/work/credentials"="deny"`,
		`"/data/agy-other/credentials"="deny"`, `"/state/private"="deny"`, `"/etc/private"="deny"`,
	} {
		if !strings.Contains(permissions, want) {
			t.Errorf("permissions lack %s: %s", want, permissions)
		}
	}
}

func TestClaudeSettingsDenyAbsoluteAntigravityAndExistingProtectedPaths(t *testing.T) {
	t.Setenv("HOME", "/home/intake")
	t.Setenv("CODEX_HOME", "relative-codex")
	t.Setenv("CLAUDE_CONFIG_DIR", "/home/intake/claude")
	config := Security{
		RuntimeDir: "/state/runtime", ApplicationDir: "/app",
		TokenFiles:        []string{"/state/private/token", "relative/file"},
		ProtectedReadDirs: []string{"/dev/shm/issue-desk-antigravity/", "/data/agy"},
	}
	permissions := ClaudeSettings(config, "/workspace")["permissions"].(map[string]any)
	denies := permissions["deny"].([]string)
	for _, want := range []string{
		"Read(//dev/shm/issue-desk-antigravity/**)", "Read(//data/agy/**)",
		"Read(//state/private/**)", "Read(//state/runtime/control/**)", "Read(//state/runtime/state/**)", "Read(//app/**)",
		"Read(//home/intake/**)", "Edit(//home/intake/**)", "Read(//home/intake/claude/**)",
		"Read(relative-codex/**)", "Read(relative/**)",
	} {
		if !slices.Contains(denies, want) {
			t.Errorf("missing deny rule %q: %v", want, denies)
		}
	}
	allow := permissions["allow"].([]string)
	if !slices.Equal(allow, []string{"Read(/workspace/**)", "Glob(/workspace/**)", "Grep(/workspace/**)"}) {
		t.Errorf("workspace allow rules: %v", allow)
	}
}
