//go:build linux || darwin

package runner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentflow/internal/domain"
	flowruntime "agentflow/internal/runtime"
	"agentflow/internal/testutil/codexgit"
)

func TestCodexSOPRunnerGitProjectSSHWithNativeCLI(t *testing.T) {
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
	for _, driver := range []string{"host", "bwrap"} {
		t.Run(driver, func(t *testing.T) {
			workspace := t.TempDir()
			fixture := codexgit.New(t, workspace)
			var mu sync.Mutex
			var events strings.Builder
			platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/events") {
					var body struct{ Events []domain.RunnerTaskEvent }
					_ = json.NewDecoder(r.Body).Decode(&body)
					mu.Lock()
					for _, e := range body.Events {
						events.WriteString(e.Data)
					}
					mu.Unlock()
				}
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte("{}"))
			}))
			defer platform.Close()
			d, err := New(Config{ServerURL: platform.URL, BootstrapToken: "test", StatePath: filepath.Join(t.TempDir(), "runner.json"), DefaultWorkspaceRoot: workspace, DisableAutoUpdate: true})
			if err != nil {
				t.Fatal(err)
			}
			d.state.RunnerID = "native-git-runner"
			inv := &domain.RunnerInvocation{InvocationID: "native-git", DisableBrowser: true, CredentialSource: domain.RuntimeAuthPersonal, CodexAPIKey: "fake-model-key", CodexBaseURL: fixture.ModelURL, GitHTTPCredentials: fixture.Credentials(), GitSSHKeys: fixture.SSHKeys(), Executor: domain.ExecutorDefinition{Kind: "codex", Binary: binary, Protocol: "jsonl", Model: "gateway-test-model", Args: []string{"exec", "--json", "--skip-git-repo-check", "--sandbox", "danger-full-access", "-c", "features.plugins=false", "-c", `web_search="disabled"`}}, Agent: domain.AgentDefinition{ID: "native-git-runner"}}
			if driver == "bwrap" {
				if !flowruntime.NativeSandboxAvailable("bwrap") {
					t.Skip("bwrap namespaces unavailable")
				}

			}
			task := domain.RunnerTask{ID: "native-git", Provider: "codex", Workspace: workspace, Prompt: "Verify Git and project credentials through the shell.", Invocation: inv, ProjectCredentialEnv: map[string]string{"PROJECT_SERVICE_CREDENTIAL": codexgit.ProjectToken}}
			if driver == "bwrap" {
				task.Sandbox = &domain.RunnerSandboxSpec{Profile: domain.SandboxProfile{Driver: "bwrap"}}
			}
			ctx, cancel := context.WithTimeout(fixture.Context(t.Context()), 60*time.Second)
			defer cancel()
			// executeTask establishes the scoped context before dispatching invocations.
			ctx = flowruntime.WithProjectCredentialEnv(ctx, task.ProjectCredentialEnv)
			result, _ := d.executeInvocation(ctx, task)
			if result.status != domain.RunnerTaskSuccess || result.result != "GIT_PROJECT_SSH_OK" {
				t.Errorf("driver=%s status=%s result=%q error=%s", driver, result.status, result.result, result.errMsg)
			}
			fixture.Verify(t, workspace)
			mu.Lock()
			captured := events.String()
			mu.Unlock()
			codexgit.AssertNoSecrets(t, captured)
		})
	}
}
