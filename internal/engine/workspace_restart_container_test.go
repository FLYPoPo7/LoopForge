package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

// TestWorkspaceContainerFixture is the in-container fixture for
// scripts/check-workspace-rebuild.py. The actual backend is a separate process
// running cmd/agentflow; this helper only seeds an isolated DB, records source
// evidence, and sends test gate decisions through the existing Engine API.
func TestWorkspaceContainerFixture(t *testing.T) {
	if os.Getenv("AGENTFLOW_REBUILD_TEST") != "1" {
		t.Skip("invoked only by the isolated container rebuild harness")
	}
	root := os.Getenv("AGENTFLOW_REBUILD_TEST_ROOT")
	dsn := os.Getenv("AGENTFLOW_REBUILD_TEST_DSN")
	if !strings.HasPrefix(root, "/var/lib/docker/volumes/lf-recovery-") || !strings.Contains(dsn, "/workspace_rebuild_test?") {
		t.Fatal("refusing a workspace/database outside the isolated rebuild harness")
	}
	s, err := repo.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	runID := os.Getenv("AGENTFLOW_REBUILD_TEST_RUN_ID")
	if !strings.HasPrefix(runID, "run-lf-recovery-") {
		t.Fatal("invalid isolated test run ID")
	}
	mode := os.Getenv("AGENTFLOW_REBUILD_TEST_MODE")
	switch mode {
	case "seed":
		origin := filepath.Join(filepath.Dir(root), "origin")
		if err := os.MkdirAll(origin, 0700); err != nil {
			t.Fatal(err)
		}
		gitInit(t, origin)
		gitCommitFile(t, origin, "README.md", "isolated baseline\n")
		profile := domain.SandboxProfile{ID: "container-rebuild-test", Name: "Isolated rebuild sandbox", Driver: domain.SandboxDriverDocker,
			Dockerfile: &domain.SandboxDockerfile{Content: "FROM " + os.Getenv("AGENTFLOW_REBUILD_TEST_IMAGE") + "\nENTRYPOINT []\nCMD []\n"}}
		if err := s.PutSandbox(profile); err != nil {
			t.Fatal(err)
		}
		implement := `git config user.name 'Rebuild Test'
git config user.email rebuild@example.invalid
printf 'unpublished source\n' > source.txt
git add source.txt && git commit -qm unpublished
printf 'staged source\n' > source.txt && git add source.txt
printf 'unstaged source\n' > source.txt
printf 'new source\n' > extra.txt`
		verify := `test "$(cat source.txt)" = 'unstaged source'
test "$(git show :source.txt)" = 'staged source'
test "$(git show HEAD:source.txt)" = 'unpublished source'
test "$(cat extra.txt)" = 'new source'`
		nodes := []domain.WorkflowNode{
			{ID: "implement", Type: "script", ScriptLanguage: "shell", ExecutionScope: domain.ExecutionScopeRepositories, Script: implement, MaxAttempts: 1},
			{ID: "gate1", Type: "approval"},
			{ID: "verify-running", Type: "script", ScriptLanguage: "shell", ExecutionScope: domain.ExecutionScopeRepositories, Script: "printf entered > .git/rebuild-entered\nsleep 45\n" + verify, MaxAttempts: 1},
			{ID: "gate2", Type: "approval"},
			{ID: "verify-again", Type: "script", ScriptLanguage: "shell", ExecutionScope: domain.ExecutionScopeRepositories, Script: verify, MaxAttempts: 1},
			{ID: "gate3", Type: "approval"},
			{ID: "must-not-run", Type: "script", ScriptLanguage: "shell", ExecutionScope: domain.ExecutionScopeRepositories, Script: "echo invalid > should-not-exist\n" + verify, MaxAttempts: 1},
		}
		wf := domain.WorkflowDefinition{ID: "container-rebuild-test", SandboxProfileID: profile.ID, SandboxSnapshot: domain.RunnerSandbox(profile), Nodes: nodes}
		run := domain.Run{ID: runID, WorkflowID: wf.ID, Status: "running", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
			Repository:       domain.RepositoryContext{RepositoryID: "isolated-source", Name: "source", WorkspaceDir: "source", LocalPath: origin, BaseBranch: "master", WorkBranch: "feature/rebuild"},
			ExecutionContext: domain.TelemetryContext{ExecutionMode: domain.ExecutionModeCloud}, Nodes: map[string]*domain.NodeRun{}}
		for i, n := range nodes {
			run.Nodes[n.ID] = &domain.NodeRun{NodeID: n.ID, Status: "pending"}
			if i > 0 {
				wf.Edges = append(wf.Edges, domain.WorkflowEdge{Source: nodes[i-1].ID, Target: n.ID, When: "success"})
			}
		}
		run.WorkflowSnapshot = wf
		if err := s.PutRun(run); err != nil {
			t.Fatal(err)
		}
	case "approve":
		host, err := runtime.WorkspaceStorageIdentity(context.Background(), root)
		if err != nil {
			t.Fatal(err)
		}
		e := New(s, runtime.NewManager(root))
		e.ConfigureExecution("isolated-test-controller", host, time.Minute, false)
		if err := e.Approve(runID, os.Getenv("AGENTFLOW_REBUILD_TEST_GATE"), "isolated rebuild acceptance"); err != nil {
			t.Fatal(err)
		}
	case "forensic":
		ws := filepath.Join(root, runID)
		if err := os.MkdirAll(ws, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, "forensic.txt"), []byte("preserve alternate volume"), 0600); err != nil {
			t.Fatal(err)
		}
	case "snapshot":
	default:
		t.Fatalf("unknown fixture mode %q", mode)
	}
	run, ok := s.RunState(runID)
	if !ok {
		t.Fatal("test run missing")
	}
	ws := filepath.Join(root, runID, "source")
	result := map[string]any{"status": run.Status, "workspaceHost": run.WorkspaceHost, "workspaceRoot": run.WorkspaceRoot, "owner": run.OwnerInstanceID}
	nodes := map[string]any{}
	for id, node := range run.Nodes {
		nodes[id] = map[string]any{"status": node.Status, "attempt": node.Attempt, "error": node.Error}
	}
	result["nodes"] = nodes
	if b, err := os.ReadFile(filepath.Join(root, ".workspace-storage-id")); err == nil {
		result["storageIdentity"] = strings.TrimSpace(string(b))
	}
	if _, err := os.Stat(filepath.Join(ws, ".git")); err == nil && run.Nodes["implement"].Status == "succeeded" {
		head := restartGit(t, ws, "rev-parse", "HEAD")
		restartGit(t, ws, "cat-file", "-e", head+"^{commit}")
		result["head"], result["commitSource"], result["indexSource"] = head, restartGit(t, ws, "show", "HEAD:source.txt"), restartGit(t, ws, "show", ":source.txt")
		result["gitStatus"] = restartGit(t, ws, "status", "--porcelain")
		result["originHead"] = restartGit(t, filepath.Join(filepath.Dir(root), "origin"), "rev-parse", "HEAD")
		for _, name := range []string{"source.txt", "extra.txt"} {
			body, err := os.ReadFile(filepath.Join(ws, name))
			if err != nil {
				t.Fatal(err)
			}
			result[name] = string(body)
		}
		_, err := os.Stat(filepath.Join(ws, ".git", "rebuild-entered"))
		result["scriptEntered"] = err == nil
	}
	if b, err := os.ReadFile(filepath.Join(root, runID, "forensic.txt")); err == nil {
		result["forensic"] = string(b)
	}
	_, err = os.Stat(filepath.Join(ws, "should-not-exist"))
	result["invalidNodeWrote"] = err == nil
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("REBUILD_FIXTURE=%s\n", data)
}
