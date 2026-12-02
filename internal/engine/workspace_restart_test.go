package engine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

func restartGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func restartStorageEngine(t *testing.T, s *repo.Store, root, instance string) *Engine {
	t.Helper()
	host, err := runtime.WorkspaceStorageIdentity(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	e := New(s, runtime.NewManager(root))
	e.ConfigureExecution(instance, host, time.Minute, true)
	return e
}

// This crosses actual Engine/Manager lifetimes and re-enters normal repository
// preparation. Assertions cover Git objects, staged/unstaged and untracked
// files, rather than treating persisted node states as proof of source.
func TestWorkspaceRestartSameStorageKeepsSource(t *testing.T) {
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	root := t.TempDir()
	first := restartStorageEngine(t, s, root, "container-hostname-before")
	origin := t.TempDir()
	gitInit(t, origin)
	gitCommitFile(t, origin, "README.md", "baseline\n")
	run := domain.Run{ID: "persistent-source", Status: "running",
		Repository: domain.RepositoryContext{RepositoryID: "source", LocalPath: origin, BaseBranch: "master", WorkBranch: "feature/work"},
		Nodes:      map[string]*domain.NodeRun{"implement": {NodeID: "implement", Status: "pending"}}}
	if err := s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	run, err = first.acquireLease(run)
	if err != nil {
		t.Fatal(err)
	}
	profile := domain.SandboxProfile{Driver: "local"}
	env, _, err := first.acquireRunEnvironment(context.Background(), run, profile, runtime.SandboxRequirements{})
	if err != nil {
		t.Fatal(err)
	}
	ws := env.Workspace()
	if err := prepareRepositories(context.Background(), ws, run.RepositoryContexts()); err != nil {
		t.Fatal(err)
	}
	gitCommitFile(t, ws, "source.go", "unpublished commit\n")
	head := restartGit(t, ws, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(ws, "source.go"), []byte("staged change\n"), 0600); err != nil {
		t.Fatal(err)
	}
	restartGit(t, ws, "add", "source.go")
	if err := os.WriteFile(filepath.Join(ws, "source.go"), []byte("unstaged change\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "new.txt"), []byte("untracked\n"), 0600); err != nil {
		t.Fatal(err)
	}
	status := restartGit(t, ws, "status", "--porcelain")
	run, _ = s.RunState(run.ID)
	run.Nodes["implement"].Status = "succeeded"
	if err := s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	first.detachAllRunEnvironments()
	if err := s.ReleaseRunLease(run.ID, first.instanceID, run.Generation); err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		next := restartStorageEngine(t, s, root, "container-hostname-after")
		if next.workspaceHost != first.workspaceHost || next.instanceID == first.instanceID {
			t.Fatal("instance/storage identity not separated")
		}
		run, err = next.acquireLease(run)
		if err != nil {
			t.Fatal(err)
		}
		if next.foreignWorkspaceBind(run) || next.workspaceLost(run) {
			t.Fatal("persistent volume became foreign")
		}
		env, _, err := next.acquireRunEnvironment(context.Background(), run, profile, runtime.SandboxRequirements{})
		if err != nil {
			t.Fatal(err)
		}
		if err := env.prepareRepositoriesOnce(func() error { return prepareRepositories(context.Background(), ws, run.RepositoryContexts()) }); err != nil {
			t.Fatal(err)
		}
		if got := restartGit(t, ws, "rev-parse", "HEAD"); got != head {
			t.Fatalf("HEAD = %s, want %s", got, head)
		}
		restartGit(t, ws, "cat-file", "-e", head+"^{commit}")
		if got := restartGit(t, ws, "show", "HEAD:source.go"); got != "unpublished commit" {
			t.Fatal(got)
		}
		if got := restartGit(t, ws, "show", ":source.go"); got != "staged change" {
			t.Fatal(got)
		}
		if got := restartGit(t, ws, "status", "--porcelain"); got != status {
			t.Fatalf("dirty state = %q, want %q", got, status)
		}
		for name, want := range map[string]string{"source.go": "unstaged change\n", "new.txt": "untracked\n"} {
			if got, err := os.ReadFile(filepath.Join(ws, name)); err != nil || string(got) != want {
				t.Fatalf("%s = %q, %v", name, got, err)
			}
		}
		// A child with no binding yet must follow its parent's persistent volume.
		child := domain.Run{ID: "child", Status: "running", ExecutionContext: domain.TelemetryContext{WorkspaceRunID: run.ID}, Nodes: map[string]*domain.NodeRun{}}
		if attempt == 0 {
			if err := s.PutRun(child); err != nil {
				t.Fatal(err)
			}
			child, err = next.acquireLease(child)
			if err != nil {
				t.Fatal(err)
			}
			childEnv, _, err := next.acquireRunEnvironment(context.Background(), child, profile, runtime.SandboxRequirements{})
			if err != nil || childEnv.Workspace() != ws {
				t.Fatalf("child workspace: %v", err)
			}
			if err := s.ReleaseRunLease(child.ID, next.instanceID, child.Generation); err != nil {
				t.Fatal(err)
			}
			child.Status = "waiting"
			if err := s.PutRun(child); err != nil {
				t.Fatal(err)
			}
		}
		next.detachAllRunEnvironments()
		if err := s.ReleaseRunLease(run.ID, next.instanceID, run.Generation); err != nil {
			t.Fatal(err)
		}
	}
	run, _ = s.RunState(run.ID)
	run.WorkflowSnapshot = domain.WorkflowDefinition{ID: "restart-workflow", SandboxProfileID: "test-native",
		Nodes: []domain.WorkflowNode{
			{ID: "implement", Type: "script", ScriptLanguage: "shell", Script: "false", MaxAttempts: 1},
			{ID: "verify", Type: "script", ScriptLanguage: "shell", Script: "test \"$(git rev-parse HEAD)\" = " + head + " && test \"$(cat source.go)\" = 'unstaged change' && test \"$(git show :source.go)\" = 'staged change' && test \"$(cat new.txt)\" = untracked", MaxAttempts: 1},
			{ID: "gate", Type: "approval"},
		}, Edges: []domain.WorkflowEdge{{Source: "implement", Target: "verify", When: "success"}, {Source: "verify", Target: "gate", When: "success"}}}
	run.Nodes["verify"] = &domain.NodeRun{NodeID: "verify", Status: "pending"}
	run.Nodes["gate"] = &domain.NodeRun{NodeID: "gate", Status: "pending"}
	if err := s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	recovered := restartStorageEngine(t, s, root, "scheduler-after-restart")
	t.Cleanup(recovered.detachAllRunEnvironments)
	if resumed := recovered.ResumeInterruptedRuns(); len(resumed) != 1 {
		t.Fatalf("resumed = %v", resumed)
	}
	got := waitRun(t, s, run.ID, 5*time.Second, func(r domain.Run) bool { return r.Status == "waiting" || r.Status == "failed" })
	if got.Status != "waiting" || got.Nodes["verify"].Status != "succeeded" {
		t.Fatalf("recovery did not execute on preserved source: %s, %+v", got.Status, got.Nodes["verify"])
	}
	if got := restartGit(t, ws, "rev-parse", "HEAD"); got != head {
		t.Fatalf("recovered HEAD = %s", got)
	}
	// Normal artifact inventory intent-adds untracked source. Check the
	// contents/index independently; that metadata change is not source loss.
	if got := restartGit(t, ws, "status", "--porcelain"); !strings.Contains(got, "MM source.go") || !strings.Contains(got, "new.txt") {
		t.Fatalf("recovered dirty state = %q", got)
	}
	if got := restartGit(t, ws, "show", ":source.go"); got != "staged change" {
		t.Fatal(got)
	}
	if got, err := os.ReadFile(filepath.Join(ws, "new.txt")); err != nil || string(got) != "untracked\n" {
		t.Fatalf("new file = %q, %v", got, err)
	}
}

func TestWorkspaceRestartRespectsLeaseAndFlock(t *testing.T) {
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	root := t.TempDir()
	first := restartStorageEngine(t, s, root, "old-container")
	next := restartStorageEngine(t, s, root, "new-container")
	run := leaseRun(t, s, "locked-source", "running", "pending")
	run, err = first.acquireLease(run)
	if err != nil {
		t.Fatal(err)
	}
	profile := domain.SandboxProfile{Driver: "local"}
	env, _, err := first.acquireRunEnvironment(context.Background(), run, profile, runtime.SandboxRequirements{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(first.detachAllRunEnvironments)
	file := filepath.Join(env.Workspace(), "source.txt")
	if err := os.WriteFile(file, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := next.acquireLease(run); !errors.Is(err, repo.ErrRunLeaseHeld) {
		t.Fatalf("live owner lease stolen: %v", err)
	}
	// Even a released DB lease does not override an open sandbox's flock.
	if err := s.ReleaseRunLease(run.ID, first.instanceID, run.Generation); err != nil {
		t.Fatal(err)
	}
	run, err = next.acquireLease(run)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, _, err := next.acquireRunEnvironment(ctx, run, profile, runtime.SandboxRequirements{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("flock bypassed: %v", err)
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != "keep" {
		t.Fatalf("locked file = %q, %v", got, err)
	}
}

func TestWorkspaceRestartMissingCheckoutBlocksHistoricalSuccess(t *testing.T) {
	for _, tc := range []struct {
		name                               string
		sameStorage, replacement, inFlight bool
	}{
		{"same-storage-missing-checkout", true, false, false},
		{"same-storage-replacement-clone", true, true, false},
		{"different-storage-same-path", false, true, false},
		{"in-flight-source-without-git", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sameStorage := tc.sameStorage
			s, err := repo.OpenTest()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(s.Close)
			root := filepath.Join(t.TempDir(), "workspaces")
			first := restartStorageEngine(t, s, root, "old")
			nodeStatus := "succeeded"
			if tc.inFlight {
				nodeStatus = "running"
			}
			run := domain.Run{ID: "missing-source", Status: "running", WorkspaceHost: first.workspaceHost, WorkspaceRoot: root,
				Repository: domain.RepositoryContext{RepositoryID: "repo", BaseBranch: "master"},
				Nodes:      map[string]*domain.NodeRun{"implement": {NodeID: "implement", Status: nodeStatus}}}
			if err := s.PutRun(run); err != nil {
				t.Fatal(err)
			}
			if !sameStorage {
				if err := os.Rename(root, root+"-original-volume"); err != nil {
					t.Fatal(err)
				}
			}
			next := restartStorageEngine(t, s, root, "new")
			if next.foreignWorkspaceBind(run) == sameStorage {
				t.Fatal("different storage accepted by path")
			}
			ws := next.sandboxes.RunWorkspace(run.ID)
			if err := os.MkdirAll(ws, 0700); err != nil {
				t.Fatal(err)
			}
			// A replacement clone can have a valid HEAD and just a README.
			// It still must not inherit the old implementation's success.
			if tc.replacement {
				gitInit(t, ws)
				gitCommitFile(t, ws, "README.md", "baseline only\n")
			}
			file := filepath.Join(ws, "forensic.txt")
			if err := os.WriteFile(file, []byte("preserve"), 0600); err != nil {
				t.Fatal(err)
			}
			run, err = next.acquireLease(run)
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if _, _, err := next.acquireRunEnvironment(context.Background(), run, domain.SandboxProfile{Driver: "local"}, runtime.SandboxRequirements{}); err == nil {
					t.Fatal("missing source accepted")
				}
				if got, err := os.ReadFile(file); err != nil || string(got) != "preserve" {
					t.Fatalf("evidence lost: %q, %v", got, err)
				}
				stored, _ := s.RunState(run.ID)
				if stored.WorkspaceHost != first.workspaceHost || stored.Nodes["implement"].Status != nodeStatus {
					t.Fatal("binding/history rewritten")
				}
				if !tc.replacement {
					if _, err := os.Stat(filepath.Join(ws, ".git")); !os.IsNotExist(err) {
						t.Fatalf("replacement checkout created: %v", err)
					}
				}
			}
		})
	}
}

func TestWorkspaceRestartUnregisteredSourceIsPreserved(t *testing.T) {
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	e := leaseEngine(t, s, "replacement")
	run := domain.Run{ID: "new-project-source", Status: "running", WorkspaceHost: "old-host", WorkspaceRoot: e.sandboxes.Root(), Nodes: map[string]*domain.NodeRun{}}
	if err := s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	ws := e.sandboxes.RunWorkspace(run.ID)
	if err := os.MkdirAll(ws, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(ws, "app.py")
	if err := os.WriteFile(file, []byte("new project source"), 0600); err != nil {
		t.Fatal(err)
	}
	run, err = e.acquireLease(run)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.acquireRunEnvironment(context.Background(), run, domain.SandboxProfile{Driver: "local"}, runtime.SandboxRequirements{}); err == nil {
		t.Fatal("unregistered source was adopted by path")
	}
	stored, _ := s.RunState(run.ID)
	if stored.WorkspaceHost != "old-host" {
		t.Fatal("binding changed")
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "new project source" {
		t.Fatalf("source = %q, %v", data, err)
	}
}

func TestWorkspaceRestartDirtyNamesakeBranchIsNotReset(t *testing.T) {
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	origin := t.TempDir()
	gitInit(t, origin)
	gitCommitFile(t, origin, "source.txt", "baseline\n")
	root := t.TempDir()
	first := restartStorageEngine(t, s, root, "before")
	wf := domain.WorkflowDefinition{ID: "dirty-recovery", SandboxProfileID: "test-native", Nodes: []domain.WorkflowNode{
		{ID: "prepare", Type: "script", ScriptLanguage: "shell", Script: "false", MaxAttempts: 1},
		{ID: "verify", Type: "script", ScriptLanguage: "shell", Script: "test \"$(cat source.txt)\" = 'local dirty'", MaxAttempts: 1},
		{ID: "gate", Type: "approval"},
	}, Edges: []domain.WorkflowEdge{{Source: "prepare", Target: "verify", When: "success"}, {Source: "verify", Target: "gate", When: "success"}}}
	run := domain.Run{ID: "dirty-recovery", Status: "running", WorkflowSnapshot: wf,
		Repository: domain.RepositoryContext{RepositoryID: "source", LocalPath: origin, BaseBranch: "master", WorkBranch: "feature/work"},
		Nodes:      map[string]*domain.NodeRun{"prepare": {NodeID: "prepare", Status: "pending"}, "verify": {NodeID: "verify", Status: "pending"}, "gate": {NodeID: "gate", Status: "pending"}}}
	if err := s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	run, err = first.acquireLease(run)
	if err != nil {
		t.Fatal(err)
	}
	env, _, err := first.acquireRunEnvironment(context.Background(), run, domain.SandboxProfile{Driver: "local"}, runtime.SandboxRequirements{})
	if err != nil {
		t.Fatal(err)
	}
	ws := env.Workspace()
	if err := prepareRepositories(context.Background(), ws, run.RepositoryContexts()); err != nil {
		t.Fatal(err)
	}
	head := restartGit(t, ws, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(ws, "source.txt"), []byte("local dirty\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// The remote branch advances while the unpublished local branch still
	// points at its base. Legacy namesake repair used a forced reset here.
	restartGit(t, origin, "checkout", "-b", "feature/work")
	gitCommitFile(t, origin, "source.txt", "remote advanced\n")
	run, _ = s.RunState(run.ID)
	run.Nodes["prepare"].Status = "succeeded"
	if err := s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	first.detachAllRunEnvironments()
	if err := s.ReleaseRunLease(run.ID, first.instanceID, run.Generation); err != nil {
		t.Fatal(err)
	}
	next := restartStorageEngine(t, s, root, "after")
	t.Cleanup(next.detachAllRunEnvironments)
	if resumed := next.ResumeInterruptedRuns(); len(resumed) != 1 {
		t.Fatal(resumed)
	}
	got := waitRun(t, s, run.ID, 5*time.Second, func(r domain.Run) bool { return r.Status == "waiting" || r.Status == "failed" })
	if data, err := os.ReadFile(filepath.Join(ws, "source.txt")); err != nil || string(data) != "local dirty\n" {
		t.Fatalf("dirty source reset during restart: %q, %v", data, err)
	}
	if got.Status != "waiting" || got.Nodes["verify"].Status != "succeeded" {
		t.Fatalf("recovery = %s, %+v", got.Status, got.Nodes["verify"])
	}
	if got := restartGit(t, ws, "rev-parse", "HEAD"); got != head {
		t.Fatalf("local HEAD reset: %s, want %s", got, head)
	}
}

// Unknown ownership must leave real source evidence intact, even when a new
// container sees the same path and the previous hostname has stopped beating.
func TestWorkspaceRestartUnknownOwnerPreservesCheckout(t *testing.T) {
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	e := New(s, runtime.NewManager(t.TempDir()))
	e.ConfigureExecution("new-container", "new-host", time.Minute, true)
	run := domain.Run{ID: "restart-source", Status: "running", WorkspaceHost: "old-host", WorkspaceRoot: e.sandboxes.Root(),
		Repository: domain.RepositoryContext{RepositoryID: "source", BaseBranch: "master", WorkBranch: "feature/work"},
		Nodes:      map[string]*domain.NodeRun{"implement": {NodeID: "implement", Status: "succeeded"}}}
	if err := s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	run, err = e.acquireLease(run)
	if err != nil {
		t.Fatal(err)
	}
	ws := e.sandboxes.RunWorkspace(run.ID)
	if err := os.MkdirAll(ws, 0700); err != nil {
		t.Fatal(err)
	}
	gitInit(t, ws)
	gitCommitFile(t, ws, "source.go", "unpublished commit\n")
	head := restartGit(t, ws, "rev-parse", "HEAD")
	for name, content := range map[string]string{"source.go": "dirty source\n", "new.txt": "untracked source\n"} {
		if err := os.WriteFile(filepath.Join(ws, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	status := restartGit(t, ws, "status", "--porcelain")
	for attempt := 0; attempt < 2; attempt++ {
		_, _, err := e.acquireRunEnvironment(context.Background(), run, domain.SandboxProfile{Driver: "local"}, runtime.SandboxRequirements{})
		if err == nil {
			t.Fatal("unknown storage ownership was accepted")
		}
		if got, readErr := os.ReadFile(filepath.Join(ws, "source.go")); readErr != nil || string(got) != "dirty source\n" {
			t.Fatalf("source deleted during takeover: %q, %v (acquire: %v)", got, readErr, err)
		}
		if got := restartGit(t, ws, "rev-parse", "HEAD"); got != head {
			t.Fatalf("HEAD = %s, want %s", got, head)
		}
		restartGit(t, ws, "cat-file", "-e", head+"^{commit}")
		if got := restartGit(t, ws, "status", "--porcelain"); got != status {
			t.Fatalf("dirty state = %q, want %q", got, status)
		}
		stored, _ := s.RunState(run.ID)
		if stored.WorkspaceHost != "old-host" {
			t.Fatalf("unverified binding changed: %s", stored.WorkspaceHost)
		}
	}
}
