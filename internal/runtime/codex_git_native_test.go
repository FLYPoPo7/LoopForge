//go:build linux || darwin

package runtime

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/testutil/codexgit"
)

func TestCodexSOPGitProjectSSHWithNativeCLI(t *testing.T) {
	if os.Getenv("AGENTFLOW_TEST_NATIVE_PROVIDERS") != "1" {
		t.Skip("set AGENTFLOW_TEST_NATIVE_PROVIDERS=1 for the installed CLI")
	}
	binary, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTFLOW_CODEX_BIN", binary)
	t.Setenv("AGENTFLOW_BROWSER", "off")
	t.Setenv("UNRELATED_SECRET", "must-not-reach-tools")
	for _, driver := range []string{"local", "bwrap"} {
		t.Run(driver, func(t *testing.T) {
			workspace := t.TempDir()
			fixture := codexgit.New(t, workspace)
			ctx, cancel := context.WithTimeout(fixture.Context(t.Context()), 60*time.Second)
			defer cancel()
			ctx = WithProjectCredentialEnv(ctx, map[string]string{"PROJECT_SERVICE_CREDENTIAL": codexgit.ProjectToken})
			var sandbox Sandbox = &localSandbox{workspace: workspace}
			if driver == "bwrap" {
				if !NativeSandboxAvailable("bwrap") {
					t.Skip("bwrap namespaces unavailable")
				}
				sandbox, err = createBwrap("native-git", workspace, domain.SandboxProfile{Driver: "bwrap"}, ProviderRequirements("codex"))
				if err != nil {
					t.Fatal(err)
				}
			}
			defer sandbox.Close(context.Background())
			sandbox = WithSandboxCredentials(sandbox, RunCredentials{Codex: ProviderCredential{APIKey: "fake-model-key", BaseURL: fixture.ModelURL}, GitHTTPCredentials: fixture.Credentials(), GitSSHKeys: fixture.SSHKeys()})
			ex := domain.ExecutorDefinition{Kind: "codex", Binary: binary, Protocol: "jsonl", Model: "gateway-test-model", Args: []string{"exec", "--json", "--skip-git-repo-check", "--sandbox", "danger-full-access", "-c", "features.plugins=false", "-c", `web_search="disabled"`}}
			var events strings.Builder
			output, err := NewExecutorRunner().Run(ctx, sandbox, "native-git", ex, domain.AgentDefinition{ID: "native-git"}, domain.AgentAssetBundle{}, "Verify the requested Git and project credentials through the shell.", InvocationOptions{DisableBrowser: true}, func(event domain.TelemetryEvent) { events.WriteString(event.Message) })
			if err != nil || output != "GIT_PROJECT_SSH_OK" {
				t.Errorf("driver=%s output=%q err=%v events=%s", driver, output, err, events.String())
			}
			fixture.Verify(t, workspace)
			codexgit.AssertNoSecrets(t, events.String())
		})
	}
}
