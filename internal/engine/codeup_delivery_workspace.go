package engine

import (
	"context"
	"errors"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/runtime"
)

type codeupWorkReader func(domain.Run, domain.RepositoryContext) (pushedWork, error)

// Read before terminal settlement, while normal cleanup cannot claim a live
// workspace. Never restore, prepare or clone here: absent execution state is
// an unverifiable delivery, not permission to replace a checkout.
func (e *Engine) captureCodeupDeliveryWork(run domain.Run) codeupWorkReader {
	check, node := latestCodeupMRVerification(run)
	if check == nil || !check.Passed || node.Status != "succeeded" || check.Attempt != node.Attempt || check.ResponsibleUserID != run.ExecutionContext.ResponsibleUserID {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	type observation struct {
		work pushedWork
		err  error
	}
	observations := map[string]observation{}
	runnerID := e.defaultExecutionRunner(run)
	var execute func(domain.RepositoryContext) (string, error)
	if runnerID != "" {
		if run.ExecutionContext.RunnerWorkspaceLayout != domain.RunnerWorkspaceLayoutShared {
			execute = func(domain.RepositoryContext) (string, error) {
				return "", errors.New("Codeup 交付复核需要共享布局的 Runner 工作区，未读取本地 staging")
			}
		} else {
			execute = func(rc domain.RepositoryContext) (string, error) {
				return e.dispatchRunnerCommand(ctx, runnerID, run.ID, node.NodeID, runnerWorkspaceRel(run, node.NodeID), bindExecutionTarget(codeupMRPendingCommand(rc), executionTarget{Scope: domain.ExecutionScopeRepositories, Repository: &rc}), nil)
			}
		}
	} else {
		e.runEnvMu.Lock()
		env := e.runEnvs[run.ID]
		e.runEnvMu.Unlock()
		if env == nil || e.foreignWorkspaceBind(run) {
			execute = func(domain.RepositoryContext) (string, error) {
				return "", errors.New("Codeup 交付缺少当前绑定的执行环境，请恢复原工作区后重新核验")
			}
		} else {
			// A node can publish its succeeded state just before its execution defer
			// releases the sandbox. Wait for that tail, without recreating anything.
			for env.activeExecutions.Load() > 0 && ctx.Err() == nil {
				select {
				case <-ctx.Done():
				case <-time.After(10 * time.Millisecond):
				}
			}
			for !env.nodeMu.TryLock() {
				select {
				case <-ctx.Done():
					return func(domain.Run, domain.RepositoryContext) (pushedWork, error) {
						return pushedWork{}, errors.New("Codeup 收尾等待工作区超时，未更新需求")
					}
				case <-time.After(10 * time.Millisecond):
				}
			}
			defer env.nodeMu.Unlock()
			credentials := runtime.RunCredentials{GitHTTPCredentials: e.repo.GitHTTPCredentialSecrets(ctx, run.ExecutionContext.ResponsibleUserID), GitSSHKeys: e.repo.GitSSHKeysForRemotes(run.ExecutionContext.ResponsibleUserID, sshRepositoryURLs(run.RepositoryContexts()))}
			// Bind to the existing driver with a command-local credential wrapper.
			// Refreshing the managed owner would alter credentials for other users;
			// using env.Exec would instead reuse its earlier token snapshot.
			sandbox := env.Unwrap()
			for {
				wrapper, ok := sandbox.(interface{ Unwrap() runtime.Sandbox })
				if !ok {
					break
				}
				next := wrapper.Unwrap()
				if next == nil || next == sandbox {
					break
				}
				sandbox = next
			}
			scoped := runtime.WithSandboxCredentials(sandbox, credentials)
			execute = func(rc domain.RepositoryContext) (string, error) {
				command := runtime.CommandSpec{Argv: []string{"sh", "-lc", bindExecutionTarget(codeupMRPendingCommand(rc), executionTarget{Scope: domain.ExecutionScopeRepositories, Repository: &rc})}, Provider: "verification", CredentialBindings: []runtime.CredentialBinding{runtime.BindGit}}
				return scoped.Exec(ctx, command, nil)
			}
		}
	}
	for _, rc := range run.RepositoryContexts() {
		if project, ok := e.codeupMRProject(run, rc); ok && writableWorkBranch(rc) != "" {
			raw, err := execute(rc)
			var work pushedWork
			if err == nil {
				work, err = parseCodeupMRPending(raw)
			}
			observations[rc.RepositoryID+"\x00"+project] = observation{work: work, err: err}
		}
	}
	return func(current domain.Run, rc domain.RepositoryContext) (pushedWork, error) {
		if !domain.SameCodeupDeliveryExecution(run, current) {
			return pushedWork{}, errors.New("Codeup Git 复核后运行或节点尝试已变化，未更新需求")
		}
		observation, ok := observations[rc.RepositoryID+"\x00"+codeupCloneMRProject(rc.CloneURL)]
		if !ok {
			return pushedWork{}, errors.New("Codeup 交付缺少本仓库的收尾 Git 证据")
		}
		return observation.work, observation.err
	}
}
