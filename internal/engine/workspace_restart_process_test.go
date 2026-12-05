package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Reuse the test schema and Repo wiring with a file-backed SQLite database.
// Only this subprocess test opens it; production remains MySQL-only.
func restartProcessStore(t *testing.T, path string) *repo.Store {
	t.Helper()
	store, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if err := store.DB.Exec("VACUUM INTO ?", path).Error; err != nil {
			store.Close()
			t.Fatal(err)
		}
	} else if err != nil {
		store.Close()
		t.Fatal(err)
	}
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{TranslateError: true, Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		store.Close()
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		store.Close()
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	store.Close()
	store.DB = db // All domain Repos share this deps pointer.
	t.Cleanup(store.Close)
	return store
}

type restartProcessEvidence struct {
	PID     int        `json:"pid"`
	Storage string     `json:"storage"`
	Run     domain.Run `json:"run"`
}

// Each phase is a new OS process, connection pool, Engine and Manager. Real
// native sandbox scripts create the unpublished commit and dirty index, cross
// human gates, and resume after the same Drain used by the backend on SIGTERM.
// Docker/container acceptance is deliberately separate from this regression.
func TestWorkspaceRestartAcrossProcesses(t *testing.T) {
	if phase := os.Getenv("AGENTFLOW_TEST_RESTART_PHASE"); phase != "" {
		restartProcessPhase(t, os.Getenv("AGENTFLOW_TEST_RESTART_ROOT"), phase)
		return
	}
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, ".restart-test-owned"), []byte("workspace-restart-process-fixture-v1"), 0600); err != nil {
		t.Fatal(err)
	}
	var original restartProcessEvidence
	var head, index, status string
	seen := map[int]bool{}
	for _, phase := range []string{"seed", "observe", "interrupt", "recover", "advance", "observe", "complete"} {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWorkspaceRestartAcrossProcesses$", "-test.v")
		cmd.Dir = base
		cmd.Env = append(os.Environ(), "AGENTFLOW_TEST_RESTART_ROOT="+base, "AGENTFLOW_TEST_RESTART_PHASE="+phase)
		output, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("phase %s: %v\n%s", phase, err, output)
		}
		var evidence restartProcessEvidence
		found := false
		for _, line := range strings.Split(string(output), "\n") {
			if body, ok := strings.CutPrefix(line, "RESTART_EVIDENCE="); ok {
				if found {
					t.Fatal("duplicate phase evidence")
				}
				if err := json.Unmarshal([]byte(body), &evidence); err != nil {
					t.Fatal(err)
				}
				found = true
			}
		}
		if !found || evidence.PID == os.Getpid() || seen[evidence.PID] {
			t.Fatalf("phase %s did not use a distinct process: %s", phase, output)
		}
		seen[evidence.PID] = true
		if phase == "seed" {
			original = evidence
		}
		run := evidence.Run
		if evidence.Storage != original.Storage || run.WorkspaceHost != original.Storage || run.WorkspaceRoot != filepath.Join(base, "workspaces") {
			t.Fatalf("phase %s changed storage binding: %+v", phase, evidence)
		}
		if node := run.Nodes["implement"]; node.Status != "succeeded" || node.Attempt != 1 {
			t.Fatalf("phase %s replayed successful business node: %+v", phase, node)
		}
		ws := filepath.Join(run.WorkspaceRoot, run.ID, "source")
		if phase == "seed" {
			head = restartGit(t, ws, "rev-parse", "HEAD")
			index = restartGit(t, ws, "show", ":source.txt")
			status = restartGit(t, ws, "status", "--porcelain")
			if head == restartGit(t, filepath.Join(base, "origin"), "rev-parse", "HEAD") {
				t.Fatal("implementation did not create an unpublished commit")
			}
		}
		if got := restartGit(t, ws, "rev-parse", "HEAD"); got != head {
			t.Fatalf("phase %s lost HEAD: %s", phase, got)
		}
		restartGit(t, ws, "cat-file", "-e", head+"^{commit}")
		if got := restartGit(t, ws, "show", "HEAD:source.txt"); got != "unpublished source" {
			t.Fatalf("phase %s lost commit source: %q", phase, got)
		}
		if got := restartGit(t, ws, "show", ":source.txt"); got != index || index != "staged source" {
			t.Fatalf("phase %s lost staged source: %q", phase, got)
		}
		if got := restartGit(t, ws, "status", "--porcelain"); got != status {
			t.Fatalf("phase %s changed dirty state: %q, want %q", phase, got, status)
		}
		for name, want := range map[string]string{"source.txt": "unstaged source\n", "extra.txt": "new source\n"} {
			if got, err := os.ReadFile(filepath.Join(ws, name)); err != nil || string(got) != want {
				t.Fatalf("phase %s lost %s: %q %v", phase, name, got, err)
			}
		}
		if phase == "interrupt" && (run.Status != "running" || run.Nodes["in-flight"].Status != "pending" || run.Nodes["in-flight"].Attempt != 1) {
			t.Fatalf("interrupted node was not parked: %+v", run.Nodes["in-flight"])
		}
		if phase == "recover" && (run.Nodes["in-flight"].Status != "succeeded" || run.Nodes["in-flight"].Attempt != 1) {
			t.Fatalf("in-flight recovery changed the attempt or failed: %+v", run.Nodes["in-flight"])
		}
		if phase == "advance" && run.Nodes["verify"].Status != "succeeded" {
			t.Fatalf("approved LOOP did not advance: %+v", run.Nodes["verify"])
		}
		if phase == "complete" && run.Status != "succeeded" {
			t.Fatalf("LOOP did not complete: %s", run.Status)
		}
		t.Logf("phase=%s pid=%d storage=%s status=%s implement_attempt=%d head=%s", phase, evidence.PID, evidence.Storage, run.Status, run.Nodes["implement"].Attempt, head)
	}
}

func restartProcessPhase(t *testing.T, base, phase string) {
	t.Helper()
	if !filepath.IsAbs(base) {
		t.Fatal("subprocess requires the parent's absolute temporary directory")
	}
	if marker, err := os.ReadFile(filepath.Join(base, ".restart-test-owned")); err != nil || string(marker) != "workspace-restart-process-fixture-v1" {
		t.Fatal("subprocess directory is not owned by this test")
	}
	store := restartProcessStore(t, filepath.Join(base, "restart.sqlite"))
	engine := restartStorageEngine(t, store, filepath.Join(base, "workspaces"), fmt.Sprintf("restart-process-%d", os.Getpid()))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := engine.Drain(ctx); err != nil {
			t.Error(err)
		}
	})
	const id = "process-restart-source"
	const verify = `test "$(git show HEAD:source.txt)" = 'unpublished source'
test "$(git show :source.txt)" = 'staged source'
test "$(cat source.txt)" = 'unstaged source'
test "$(cat extra.txt)" = 'new source'`
	waitGate := func(gate string) {
		run := waitRun(t, store, id, 10*time.Second, func(run domain.Run) bool {
			return run.Status == "failed" || run.Status == "waiting" && run.Nodes[gate].Status == "waiting_approval"
		})
		if run.Status != "waiting" {
			t.Fatalf("phase %s did not reach %s: %+v", phase, gate, run.Nodes)
		}
	}
	switch phase {
	case "seed":
		origin := filepath.Join(base, "origin")
		if err := os.Mkdir(origin, 0700); err != nil {
			t.Fatal(err)
		}
		gitInit(t, origin)
		gitCommitFile(t, origin, "README.md", "original baseline\n")
		nodes := []domain.WorkflowNode{
			{ID: "implement", Type: "script", ScriptLanguage: "shell", ExecutionScope: domain.ExecutionScopeRepositories, MaxAttempts: 1, Script: `git config user.name 'Restart Test'
git config user.email restart@example.invalid
printf 'unpublished source\n' > source.txt
git add source.txt && git commit -qm unpublished
printf 'staged source\n' > source.txt && git add source.txt
printf 'unstaged source\n' > source.txt
printf 'new source\n' > extra.txt`},
			{ID: "gate1", Type: "approval"},
			{ID: "in-flight", Type: "script", ScriptLanguage: "shell", ExecutionScope: domain.ExecutionScopeRepositories, MaxAttempts: 1, Script: `if [ ! -f .git/restart-entered ]; then
  printf entered > .git/restart-entered
  sleep 30
fi
` + verify},
			{ID: "gate2", Type: "approval"},
			{ID: "verify", Type: "script", ScriptLanguage: "shell", ExecutionScope: domain.ExecutionScopeRepositories, MaxAttempts: 1, Script: verify},
			{ID: "gate3", Type: "approval"},
			{ID: "finish", Type: "script", ScriptLanguage: "shell", ExecutionScope: domain.ExecutionScopeRepositories, MaxAttempts: 1, Script: verify},
		}
		wf := domain.WorkflowDefinition{ID: "restart-process-workflow", SandboxProfileID: repo.TestNativeSandboxID, Nodes: nodes}
		run := domain.Run{ID: id, WorkflowID: wf.ID, WorkflowSnapshot: wf, Status: "running", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
			Repository: domain.RepositoryContext{RepositoryID: "isolated-source", Name: "source", WorkspaceDir: "source", LocalPath: origin, BaseBranch: "master", WorkBranch: "feature/restart"},
			Nodes:      map[string]*domain.NodeRun{}}
		for i, node := range nodes {
			run.Nodes[node.ID] = &domain.NodeRun{NodeID: node.ID, Status: "pending"}
			if i > 0 {
				wf.Edges = append(wf.Edges, domain.WorkflowEdge{Source: nodes[i-1].ID, Target: node.ID, When: "success"})
			}
		}
		run.WorkflowSnapshot = wf
		if err := store.PutRun(run); err != nil {
			t.Fatal(err)
		}
		if resumed := engine.ResumeInterruptedRuns(); len(resumed) != 1 {
			t.Fatalf("initial resume: %v", resumed)
		}
		waitGate("gate1")
	case "observe":
		before, _ := store.RunState(id)
		if resumed := engine.ResumeInterruptedRuns(); len(resumed) != 0 {
			t.Fatalf("replayed gated run: %v", resumed)
		}
		after, _ := store.RunState(id)
		if after.Revision != before.Revision {
			t.Fatal("restart changed waiting LOOP history")
		}
	case "interrupt":
		if err := engine.Approve(id, "gate1", "isolated process restart test"); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(base, "workspaces", id, "source", ".git", "restart-entered")
		waitRun(t, store, id, 10*time.Second, func(run domain.Run) bool {
			_, err := os.Stat(marker)
			return run.Nodes["in-flight"].Status == "running" && err == nil
		})
	case "recover":
		if resumed := engine.ResumeInterruptedRuns(); len(resumed) != 1 {
			t.Fatalf("interrupted resume: %v", resumed)
		}
		waitGate("gate2")
	case "advance":
		if err := engine.Approve(id, "gate2", "isolated process restart test"); err != nil {
			t.Fatal(err)
		}
		waitGate("gate3")
	case "complete":
		if err := engine.Approve(id, "gate3", "isolated process restart test"); err != nil {
			t.Fatal(err)
		}
		run := waitRun(t, store, id, 10*time.Second, func(run domain.Run) bool { return run.Status == "succeeded" || run.Status == "failed" })
		if run.Status != "succeeded" {
			t.Fatalf("final script: %+v", run.Nodes["finish"])
		}
	default:
		t.Fatal("unknown subprocess phase")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := engine.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if phase == "complete" {
		// Terminal cleanup saves before removing the checkout. Reopen that
		// checkpoint through the normal preflight, then verify its Git state
		// in the parent process too.
		engine.reconcileTerminalWorkspaceCleanup()
		cleaned, _ := store.RunState(id)
		saved, ok := store.WorkspaceCheckpoint(id)
		if !ok || saved.SavedAt == nil || cleaned.WorkspaceCleanedAt.IsZero() {
			t.Fatal("completed LOOP was not saved and reclaimed")
		}
		if _, err := os.Stat(filepath.Join(base, "workspaces", id)); !os.IsNotExist(err) {
			t.Fatalf("checkout was not reclaimed before checkpoint restore: %v", err)
		}
		if err := engine.RestoreConversationWorkspaceIfNeeded(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	run, _ := store.RunState(id)
	data, err := json.Marshal(restartProcessEvidence{PID: os.Getpid(), Storage: engine.workspaceHost, Run: run})
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("RESTART_EVIDENCE=%s\n", data)
}
