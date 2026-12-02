package engine

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"
)

// A local binding proves storage ownership, not the continued presence of the
// source. Once upstream nodes succeeded, a missing checkout must not silently
// fall through to clone while keeping their successful history. Checkpoints
// are restored by the existing preflight before reaching this check.
func (e *Engine) verifyWorkspaceContinuity(ctx context.Context, run domain.Run) error {
	if e.defaultExecutionRunner(run) != "" {
		return nil // Runner's checkout is authoritative; this is only staging.
	}
	owner := run
	if sharesWorkspace(run) {
		var ok bool
		owner, ok = e.repo.RunState(workspaceRunID(run))
		if !ok {
			return fmt.Errorf("父流程工作区记录不存在，已保留现场，请恢复后重试")
		}
	}
	if owner.WorkspaceRoot == "" {
		return nil
	}
	progress := hasWorkspaceProgress(owner, "")
	ws := e.sandboxes.RunWorkspace(owner.ID)
	for _, rc := range owner.RepositoryContexts() {
		if rc.RepositoryID == "" {
			continue
		}
		dir := repositoryWorkspacePath(ws, rc)
		if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
			// An initial checkout may have failed before creating source. It
			// can be retried only if there is no prior success and no user data.
			content, contentErr := runtime.WorkspaceDirHasContent(dir)
			if os.IsNotExist(err) && contentErr == nil && !content && !progress {
				continue
			}
			return fmt.Errorf("工作区源码缺失或不可读，已保留现场；请恢复原工作区或有效快照后重试（repository=%s）", rc.Name)
		}
		if _, err := gitC(ctx, dir, "rev-parse", "--verify", "HEAD^{commit}"); err != nil {
			return fmt.Errorf("工作区提交不可验证，已保留现场；请恢复原工作区或有效快照后重试（repository=%s）", rc.Name)
		}
		if !progress {
			continue
		}
		// Normal preparation freezes this marker before any node executes.
		// A newly cloned README-only checkout lacks it; validating only HEAD
		// would accept that empty replacement alongside old successful nodes.
		marker := filepath.Join(dir, ".git", "agentflow-baseline")
		info, err := os.Lstat(marker)
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("工作区缺少原检出基线，已保留现场；请恢复原工作区或有效快照后重试（repository=%s）", rc.Name)
		}
		data, err := os.ReadFile(marker)
		sha := strings.TrimSpace(string(data))
		objectID, decodeErr := hex.DecodeString(sha)
		if err != nil || decodeErr != nil || (len(objectID) != 20 && len(objectID) != 32) {
			return fmt.Errorf("工作区原检出基线不可验证，已保留现场（repository=%s）", rc.Name)
		}
		if _, err := gitC(ctx, dir, "cat-file", "-e", sha+"^{commit}"); err != nil {
			return fmt.Errorf("工作区原检出提交缺失，已保留现场（repository=%s）", rc.Name)
		}
	}
	return nil
}

func existingRunCheckout(workspace string, repositories []domain.RepositoryContext) bool {
	for _, rc := range repositories {
		if rc.RepositoryID == "" {
			continue
		}
		if info, err := os.Stat(filepath.Join(repositoryWorkspacePath(workspace, rc), ".git")); err == nil && info.IsDir() {
			return true
		}
	}
	return false
}

// A foreign path with user content is evidence to preserve, never evidence of
// shared storage. Restore only into an empty destination, from a saved archive.
func (e *Engine) restoreForeignWorkspaceCheckpoint(ctx context.Context, id, token string, run domain.Run) error {
	local := e.sandboxes.RunWorkspace(id)
	content, err := runtime.WorkspaceDirHasContent(local)
	if err != nil {
		return err
	}
	if content {
		return fmt.Errorf("工作区归属无法验证，已保留现有文件及绑定，请恢复原工作区后重试")
	}
	if !e.hasSavedWorkspaceCheckpoint(id) {
		return ErrConversationWorkspaceLost
	}
	if err := e.releaseRunEnvironment(id, false); err != nil {
		return err
	}
	if err := e.sandboxes.RestoreRunWorkspace(ctx, id, func(root string) error {
		return e.restoreConversationCheckpoint(ctx, run, root)
	}); err != nil {
		return err
	}
	if err := e.repo.RestoreCheckpointWorkspaceBinding(id, token, e.workspaceHost, e.sandboxes.Root(), time.Now().UTC()); err != nil {
		return err
	}
	e.noteConversationWorkspaceRebound(id, "原工作区实例已下线，已从最近一次快照恢复；快照之后的改动无法确认")
	return nil
}
