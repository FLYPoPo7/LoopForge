package runtime

import (
	"encoding/json"
	"runtime"
	"slices"
	"sort"
	"strings"
)

// WithCodexGitEnvironment lets a LOOP shell inherit the already bound Git
// relay. Only names go on argv: the relay capability and credentials remain
// in the existing command-lifetime environment/relay, never in CLI config.
func WithCodexGitEnvironment(command CommandSpec) CommandSpec {
	if command.Provider != "codex" || command.codexSOP == nil || !slices.Contains(command.CredentialBindings, BindGit) || len(command.Argv) < 2 {
		return command
	}
	names := []string{"PATH", "SHELL", "TMPDIR", "TEMP", "TMP", "HOME", "LANG", "LC_ALL", "LC_CTYPE", "LOGNAME", "USER"}
	if runtime.GOOS == "windows" {
		names = append(names, "PATHEXT", "COMSPEC", "SYSTEMROOT", "WINDIR", "SYSTEMDRIVE", "USERNAME", "USERDOMAIN", "USERPROFILE", "HOMEDRIVE", "HOMEPATH", "PROGRAMFILES", "PROGRAMFILES(X86)", "PROGRAMW6432", "PROGRAMDATA", "LOCALAPPDATA", "APPDATA", "POWERSHELL", "PWSH")
	}
	// These exact names belong to bindWorkspaceGitEnvironment. In particular,
	// never inherit GIT_* or AGENTFLOW_* wholesale, or any provider API key.
	for _, name := range []string{SessionGatewayEnv, GitHostsEnv, workspaceGitBinsEnv, workspaceGitHTTPOriginEnv, workspaceGitHTTPSystemGitEnv,
		"GIT_TERMINAL_PROMPT", "GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0", "GIT_CONFIG_KEY_1", "GIT_CONFIG_VALUE_1", "GIT_CONFIG_SYSTEM", "GIT_CONFIG_NOSYSTEM", "GIT_CONFIG_GLOBAL"} {
		if _, bound := command.environment[name]; bound {
			names = append(names, name)
		}
	}
	if command.environment[workspaceGitBinsEnv] != "" {
		// Docker's launch preamble sets these after binding, before Codex starts.
		names = append(names, "GIT_EXEC_PATH", workspaceGitHTTPSystemGitEnv)
	}
	// Keep explicit non-secret isolation overrides such as ZDOTDIR/PREFIX and
	// the workspace Git ceiling, which the existing runtime already sets.
	const prefix = "shell_environment_policy.set."
	for _, arg := range command.Argv {
		if strings.HasPrefix(arg, prefix) {
			name, _, ok := strings.Cut(strings.TrimPrefix(arg, prefix), "=")
			if ok && codexIsolationEnvKey(name) && validCodexShellEnvName(name) {
				names = append(names, name)
			}
		}
	}
	sort.Strings(names)
	names = slices.Compact(names)
	encoded, _ := json.Marshal(names) // JSON string arrays are also valid TOML.
	include := "shell_environment_policy.include_only=" + string(encoded)
	if slices.Contains(command.Argv, include) {
		return command
	}
	// core drops the relay; include_only restores exactly core + the binding.
	// KEY in GIT_CONFIG_KEY_n would otherwise match Codex's default excludes.
	extra := []string{"-c", `shell_environment_policy.inherit="all"`, "-c", "shell_environment_policy.ignore_default_excludes=true", "-c", include}
	argv := make([]string, 0, len(command.Argv)+len(extra))
	argv = append(argv, command.Argv[:len(command.Argv)-1]...)
	argv = append(argv, extra...)
	argv = append(argv, command.Argv[len(command.Argv)-1])
	command.Argv = argv
	return command
}

func validCodexShellEnvName(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		if !(r == '_' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || i > 0 && r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}
