package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestRestoreRunWorkspaceHonorsSandboxFlockAndContent(t *testing.T) {
	m := NewManager(t.TempDir())
	sb, err := m.AcquireRun(context.Background(), "recover", domain.SandboxProfile{Driver: "local"}, SandboxRequirements{}, RunCredentials{}, SandboxResources{})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close(context.Background())
	called := false
	restore := func(root string) error {
		called = true
		return os.WriteFile(filepath.Join(root, "source.txt"), []byte("restored"), 0600)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := m.RestoreRunWorkspace(ctx, "recover", restore); !errors.Is(err, context.DeadlineExceeded) || called {
		t.Fatalf("locked sandbox restored: called=%v err=%v", called, err)
	}
	if err := sb.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := m.RestoreRunWorkspace(context.Background(), "recover", restore); err != nil || !called {
		t.Fatalf("unlocked restore: %v", err)
	}
	called = false
	if err := m.RestoreRunWorkspace(context.Background(), "recover", restore); err == nil || called {
		t.Fatalf("existing files overwritten: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(m.RunWorkspace("recover"), "source.txt")); err != nil || string(data) != "restored" {
		t.Fatalf("source = %q, %v", data, err)
	}
}
