package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const workspaceStorageIdentityFile = ".workspace-storage-id"

// WorkspaceStorageIdentity names the persistent storage, independently of a
// process/container hostname. The marker must travel with the workspace volume;
// a new volume at the same path gets a different identity. Missing/corrupt
// identity never authorizes adoption of a previously bound checkout.
func WorkspaceStorageIdentity(ctx context.Context, root string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", fmt.Errorf("workspace storage root is empty")
	}
	m := NewManager(root)
	lock, err := m.acquireLock(ctx, "storage-identity")
	if err != nil {
		return "", err
	}
	defer unlockFile(lock)
	path := filepath.Join(root, workspaceStorageIdentityFile)
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("workspace storage identity is not a regular file")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		id := strings.TrimSpace(string(data))
		raw, decodeErr := hex.DecodeString(strings.TrimPrefix(id, "workspace-v1-"))
		if !strings.HasPrefix(id, "workspace-v1-") || decodeErr != nil || len(raw) != 32 {
			return "", fmt.Errorf("invalid workspace storage identity; preserve the volume and inspect its marker")
		}
		return id, nil
	} else if !os.IsNotExist(err) {
		return "", err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	id := "workspace-v1-" + hex.EncodeToString(raw)
	f, err := os.CreateTemp(root, ".workspace-storage-id-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	if _, err = f.WriteString(id + "\n"); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return "", err
	}
	return id, nil
}
