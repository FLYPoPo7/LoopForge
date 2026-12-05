package runtime

import (
	"slices"
	"strconv"
)

// WithCodexGitEnvironment shares the official project-credential shell policy.
// Call after Git/SSH binding and project validation, immediately before launch.
// Only names enter argv; the command-lifetime relay retains credential values.
func WithCodexGitEnvironment(command CommandSpec) CommandSpec {
	if command.Provider != "codex" || command.NetworkIsolated {
		return command
	}
	env := mergeEnvironmentMaps(nil, command.projectCredentialEnv)
	if command.codexWorkflow && slices.Contains(command.CredentialBindings, BindGit) {
		for _, name := range []string{SessionGatewayEnv, GitHostsEnv, workspaceGitBinsEnv, workspaceGitHTTPOriginEnv, workspaceGitHTTPSystemGitEnv,
			"GIT_TERMINAL_PROMPT", "GIT_CONFIG_COUNT", "GIT_CONFIG_SYSTEM", "GIT_CONFIG_NOSYSTEM", "GIT_CONFIG_GLOBAL",
			"GIT_ALLOW_PROTOCOL", "GIT_SSH_COMMAND", "GIT_SSH_VARIANT", "GIT_EXEC_PATH"} {
			if _, bound := command.environment[name]; bound {
				env[name] = ""
			}
		}
		// SSH adds URL rewrites after the HTTPS helper. Match the bound count,
		// rather than hard-coding the two HTTPS entries or allowing GIT_*.
		count, _ := strconv.Atoi(command.environment["GIT_CONFIG_COUNT"])
		for i := 0; i < count; i++ {
			for _, prefix := range []string{"GIT_CONFIG_KEY_", "GIT_CONFIG_VALUE_"} {
				name := prefix + strconv.Itoa(i)
				if _, bound := command.environment[name]; bound {
					env[name] = ""
				}
			}
		}
		if command.environment[workspaceGitBinsEnv] != "" {
			// Docker's launch preamble sets these just before starting Codex.
			env["GIT_EXEC_PATH"] = ""
			env[workspaceGitHTTPSystemGitEnv] = ""
		}
	}
	if len(env) > 0 {
		command.Argv = withCodexProjectCredentialEnv(command.Argv, env)
	}
	return command
}
