package runtime

import (
	"context"
	"fmt"
)

// RestoreRunWorkspace fences checkpoint publication against an older sandbox
// still holding the run's flock. A stale heartbeat/DB lease cannot remove its
// container or replace files underneath it. No user content is overwritten.
func (m *Manager) RestoreRunWorkspace(ctx context.Context, runID string, restore func(string) error) error {
	lock, err := m.acquireLock(ctx, safeID(runID))
	if err != nil {
		return err
	}
	defer unlockFile(lock)
	root := m.RunWorkspace(runID)
	content, err := WorkspaceDirHasContent(root)
	if err != nil {
		return err
	}
	if content {
		return fmt.Errorf("workspace contains files; preserve them before restoring")
	}
	m.DiscardRunContainer(ctx, runID)
	return restore(root)
}
