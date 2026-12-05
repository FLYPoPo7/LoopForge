//go:build linux || darwin

package runner

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"agentflow/internal/domain"
	flowruntime "agentflow/internal/runtime"
)

func TestRunnerHostProjectCredentialsAreScopedAndRedacted(t *testing.T) {
	var mu sync.Mutex
	var logs strings.Builder
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/events") {
			mu.Lock()
			data, _ := io.ReadAll(r.Body)
			logs.Write(data)
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("{}"))
	}))
	defer server.Close()
	d, err := New(Config{ServerURL: server.URL, BootstrapToken: "test", StatePath: filepath.Join(t.TempDir(), "runner.json"), DefaultWorkspaceRoot: t.TempDir(), DisableAutoUpdate: true})
	if err != nil {
		t.Fatal(err)
	}
	d.state.RunnerID = "project-test"
	task := domain.RunnerTask{ID: "project-test", Provider: "script", Workspace: t.TempDir()}
	ctx := flowruntime.WithProjectCredentialEnv(t.Context(), map[string]string{"PROJECT_SERVICE_CREDENTIAL": "private-project-value"})
	result := d.executeHostCommand(ctx, task, flowruntime.CommandSpec{Provider: "script", Argv: []string{"sh", "-c", `test -n "$PROJECT_SERVICE_CREDENTIAL" && printf '%s\n' "$PROJECT_SERVICE_CREDENTIAL" && printf '%s\n' "$PROJECT_SERVICE_CREDENTIAL" >&2`}})
	if result.status != domain.RunnerTaskSuccess || !strings.Contains(result.result, "[redacted]") || strings.Contains(result.result, "private-project-value") {
		t.Fatalf("status=%s result=%q error=%s", result.status, result.result, result.errMsg)
	}
	mu.Lock()
	captured := logs.String()
	mu.Unlock()
	if strings.Contains(captured, "private-project-value") {
		t.Fatal("project secret entered Runner events")
	}
	plain := d.executeHostCommand(context.Background(), task, flowruntime.CommandSpec{Provider: "script", Argv: []string{"sh", "-c", `test -z "${PROJECT_SERVICE_CREDENTIAL+x}" && printf clean`}})
	if plain.status != domain.RunnerTaskSuccess || plain.result != "clean" {
		t.Fatalf("unbound command inherited project credentials: %+v", plain)
	}
	_, _, err = flowruntime.PrepareHostProjectCommand(ctx, flowruntime.WithCommandEnvironment(flowruntime.CommandSpec{}, map[string]string{"PROJECT_SERVICE_CREDENTIAL": "occupied"}))
	if err == nil {
		t.Fatal("host path accepted conflicting project variable")
	}
}
