package runtime

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestWorkspaceStorageIdentityPersistsAndSeparatesVolumes(t *testing.T) {
	root := filepath.Join(t.TempDir(), "workspaces")
	id, err := WorkspaceStorageIdentity(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			got, err := WorkspaceStorageIdentity(context.Background(), root)
			if err != nil || got != id {
				t.Errorf("reopened identity = %q, %v", got, err)
			}
		})
	}
	wg.Wait()
	// Same configured path, different backing directory. No hostname or path
	// hash may make a replacement volume impersonate the original one.
	if err := os.Rename(root, root+"-old"); err != nil {
		t.Fatal(err)
	}
	other, err := WorkspaceStorageIdentity(context.Background(), root)
	if err != nil || other == id {
		t.Fatalf("replacement volume identity = %q, %v", other, err)
	}
	old, err := WorkspaceStorageIdentity(context.Background(), root+"-old")
	if err != nil || old != id {
		t.Fatalf("original volume identity = %q, %v", old, err)
	}
}

func TestWorkspaceStorageIdentityConcurrentCreation(t *testing.T) {
	root := filepath.Join(t.TempDir(), "new-volume")
	ids := make(chan string, 12)
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			id, err := WorkspaceStorageIdentity(context.Background(), root)
			if err != nil {
				t.Error(err)
			}
			ids <- id
		})
	}
	wg.Wait()
	close(ids)
	first := <-ids
	for id := range ids {
		if id == "" || id != first {
			t.Fatalf("concurrent identities differ: %q / %q", first, id)
		}
	}
}

func TestWorkspaceStorageIdentityRefusesCorruption(t *testing.T) {
	for _, kind := range []string{"empty", "invalid", "symlink", "directory"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, workspaceStorageIdentityFile)
			switch kind {
			case "symlink":
				if err := os.Symlink("missing", path); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			default:
				data := []byte{}
				if kind == "invalid" {
					data = []byte("old-host")
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if id, err := WorkspaceStorageIdentity(context.Background(), root); err == nil || id != "" {
				t.Fatalf("corrupt identity accepted/replaced: %q, %v", id, err)
			}
		})
	}
}
