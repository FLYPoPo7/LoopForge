package engine

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
)

func codeupCloneMRProject(raw string) string {
	var host, path string
	if remote, err := gitwork.ParseSSHRemote(raw); err == nil {
		host, path = remote.Host, remote.Path
	} else if remote, _, err := gitwork.GitHTTPRepositoryURL(raw); err == nil {
		parsed, _ := url.Parse(remote)
		host, path = parsed.Host, parsed.Path
	}
	project := domain.MRProjectCodeup + host + "/" + strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	if _, _, ok := domain.CodeupMRProject(project); !ok {
		return ""
	}
	return project
}

// Do not assign a hosting identity to Git-only repository snapshots. The
// central host is recognizable even without credentials; private instances
// are identified by the responsible user's per-host Codeup credential, or
// by control-plane evidence already saved before that credential was revoked.
func (e *Engine) codeupMRProject(run domain.Run, rc domain.RepositoryContext) (string, bool) {
	// Existing hosting adapters retain their declared identity, even if a
	// user has mislabelled a credential for that host as Codeup.
	if rc.GongfengProjectID != "" || rc.Provider != "" && !domain.GitOnlyRepositoryProvider(rc.Provider) {
		return "", false
	}
	project := codeupCloneMRProject(rc.CloneURL)
	if project == "" {
		return "", false
	}
	host, _, _ := domain.CodeupMRProject(project)
	if host == "codeup.aliyun.com" {
		return project, true
	}
	if e.repo != nil {
		credential, found := e.repo.GitHTTPCredentialForHost(context.Background(), run.ExecutionContext.ResponsibleUserID, host)
		if found && credential.Platform == domain.GitPlatformCodeup && credential.Host == host {
			return project, true
		}
	}
	for _, nr := range run.Nodes {
		if nr == nil || nr.CodeupMRVerification == nil {
			continue
		}
		for _, entry := range nr.CodeupMRVerification.Repositories {
			if entry.RepositoryID == rc.RepositoryID && entry.Project == project {
				return project, true
			}
		}
	}
	return "", false
}

// Run via gateExec, including on a remote Runner. A staging checkout is never
// evidence. Compare origin in the shell without printing a possibly old URL
// credential. Read the raw config: remote get-url expands the existing SSH
// credential binding's insteadOf aliases. Git itself still applies that binding
// to ls-remote. The frozen baseline survives source-branch deletion.
func codeupMRPendingCommand(rc domain.RepositoryContext) string {
	return "expected=" + shellSingleQuote(domain.StripURLCredentials(rc.CloneURL)) + `
origin="$(git config --get-all remote.origin.url)" || exit 2
[ "$origin" = "$expected" ] || { echo 'Codeup MR origin 与运行仓库不符' >&2; exit 2; }
branch="$(git symbolic-ref --short HEAD)" || exit 2
[ "$branch" = "$AGENTFLOW_WORK_BRANCH" ] || { echo 'Codeup MR 当前分支与运行工作分支不符' >&2; exit 2; }
changes="$(git status --porcelain --untracked-files=all -- . ':(exclude).agentflow' ':(exclude,glob)**/node_modules/**')" || exit 2
[ -z "$changes" ] || { printf 'CODEUP_MR_DIRTY\n'; exit 0; }
local="$(git rev-parse --verify HEAD^{commit})" || exit 2
baseline="$(cat .git/agentflow-baseline)" || exit 2
git cat-file -e "$baseline^{commit}" || exit 2
ahead="$(git rev-list --count "$local" --not "$baseline")" || exit 2
refs="$(git ls-remote --heads origin "refs/heads/$AGENTFLOW_WORK_BRANCH")" || exit 2
tip="$(printf '%s\n' "$refs" | cut -f1)"
[ -n "$tip" ] || tip=-
printf '%s %s %s\n' "$tip" "$local" "$ahead"`
}

func parseCodeupMRPending(output string) (pushedWork, error) {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	fields := strings.Fields(lines[len(lines)-1])
	if len(fields) == 1 && fields[0] == "CODEUP_MR_DIRTY" {
		return pushedWork{}, errors.New("Codeup MR 源码含未提交修改，不能作为已推送交付")
	}
	if len(fields) != 3 {
		return pushedWork{}, errors.New("Codeup MR Git 证据格式无效")
	}
	ahead, err := strconv.Atoi(fields[2])
	if err != nil || ahead < 0 || !validCodeupCommit(fields[1]) || (fields[0] != "-" && !validCodeupCommit(fields[0])) {
		return pushedWork{}, errors.New("Codeup MR Git 提交或计数无效")
	}
	return pushedWork{Tip: fields[0], Ahead: ahead, LocalTip: fields[1]}, nil
}

func validCodeupCommit(sha string) bool {
	if len(sha) != 40 && len(sha) != 64 {
		return false
	}
	for _, c := range sha {
		if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			return false
		}
	}
	return true
}

func (e *Engine) verifyCodeupRepositoryMR(run domain.Run, rc domain.RepositoryContext, project string, pushed pushedWork) (domain.CodeupVerifiedRepository, error) {
	entry := domain.CodeupVerifiedRepository{RepositoryID: rc.RepositoryID, Project: project, SourceBranch: writableWorkBranch(rc), TargetBranch: repositoryBaseBranch(rc), LocalTip: pushed.LocalTip, PushedTip: pushed.Tip, Ahead: pushed.Ahead}
	if !validCodeupCommit(pushed.LocalTip) || pushed.Ahead < 0 || (pushed.Tip != "-" && !validCodeupCommit(pushed.Tip)) {
		return entry, errors.New("Codeup MR 缺少本仓库的本地/远端提交证据")
	}
	if pushed.Tip != "-" && pushed.Tip != pushed.LocalTip {
		return entry, errors.New("Codeup 工作分支尚未推送本轮提交，或远端提交已改变")
	}
	if pushed.Ahead == 0 {
		return entry, nil
	}
	if e.FindBranchMRsInto == nil {
		return entry, fmt.Errorf("%w：未配置 Codeup MR 查询", errMRUnverifiable)
	}
	mrs, err := e.FindBranchMRsInto(domain.BranchMRQuery{ProjectID: run.ExecutionContext.ProjectID, RemoteProject: project, SourceBranch: entry.SourceBranch, TargetBranch: entry.TargetBranch, ResponsibleUserID: run.ExecutionContext.ResponsibleUserID})
	if err != nil {
		return entry, fmt.Errorf("%w：Codeup MR 查询失败：%v", errMRUnverifiable, err)
	}
	mr, err := matchingCodeupMR(mrs, entry)
	if err != nil {
		return entry, err
	}
	entry.MR = mr
	return entry, nil
}

func matchingCodeupMR(mrs []domain.DeliveryMR, entry domain.CodeupVerifiedRepository) (domain.DeliveryMR, error) {
	var scoped []domain.DeliveryMR
	for _, mr := range mrs {
		project, iid, actual, ok := domain.ParseDeliveryMRURL(mr.URL)
		if !ok || project != entry.Project || mr.Project != entry.Project || iid != mr.IID || mr.SourceBranch != entry.SourceBranch || mr.TargetBranch != entry.TargetBranch {
			continue
		}
		state := deliveryMRState(mr)
		if state != "opened" && state != "closed" && state != "merged" {
			return domain.DeliveryMR{}, fmt.Errorf("%w：Codeup MR 状态无效", errMRUnverifiable)
		}
		if state != "closed" && !validCodeupCommit(mr.HeadSHA) {
			return domain.DeliveryMR{}, fmt.Errorf("%w：Codeup MR 缺少有效的源版本提交", errMRUnverifiable)
		}
		if state == "opened" && !validCodeupCommit(mr.SourceBranchHeadSHA) {
			return domain.DeliveryMR{}, fmt.Errorf("%w：Codeup MR 缺少同仓库源分支提交证据", errMRUnverifiable)
		}
		if state == "opened" && mr.SourceBranchHeadSHA != entry.LocalTip {
			scoped = append(scoped, domain.DeliveryMR{URL: mr.URL, State: "opened", HeadSHA: mr.SourceBranchHeadSHA})
			continue
		}
		// Codeup never uses the legacy open-MR-without-head allowance. The latest
		// source patch version must equal the run's tip, even for an open MR.
		if mr.HeadSHA == entry.LocalTip && (state == "merged" || state == "opened" && entry.PushedTip == entry.LocalTip) {
			mr.URL, mr.State, mr.GongfengState = actual, state, state
			mr.RepositoryID = entry.RepositoryID
			return mr, nil
		}
		scoped = append(scoped, mr)
	}
	if entry.PushedTip == "-" {
		return domain.DeliveryMR{}, errors.New("Codeup 工作分支未推送或已删除，且没有包含本轮提交的已合并 MR")
	}
	return domain.DeliveryMR{}, fmt.Errorf("Codeup %s → %s %s", entry.SourceBranch, entry.TargetBranch, mrCoverageProblem(scoped, entry.LocalTip))
}

func (e *Engine) beginCodeupMRVerification(runID, nodeID string, generation, attempt int, gates []verificationRun) error {
	hasMR := false
	for _, candidate := range gates {
		if strings.EqualFold(candidate.gate.Mode, domain.VerificationModeMR) {
			hasMR = true
		}
	}
	if !hasMR {
		return nil
	}
	run, ok := e.repo.RunProgress(runID)
	if !ok {
		return errors.New("Codeup MR 运行不存在")
	}
	entries := []domain.CodeupVerifiedRepository{}
	for _, rc := range run.RepositoryContexts() {
		if project, yes := e.codeupMRProject(run, rc); yes && writableWorkBranch(rc) != "" {
			entries = append(entries, domain.CodeupVerifiedRepository{RepositoryID: rc.RepositoryID, Project: project, SourceBranch: writableWorkBranch(rc), TargetBranch: repositoryBaseBranch(rc)})
		}
	}
	if len(entries) == 0 {
		return nil
	}
	stored := false
	err := e.updateRunErr(runID, func(r *domain.Run) {
		if nr := r.Nodes[nodeID]; shouldCommitNodeOutcome(*r, nr, generation, attempt, false) {
			stored = true
			nr.CodeupMRVerification = &domain.CodeupMRVerification{CheckedAt: time.Now().UTC(), ResponsibleUserID: r.ExecutionContext.ResponsibleUserID, Attempt: attempt, Repositories: entries}
		}
	})
	if err != nil {
		return err
	}
	if !stored {
		return errors.New("Codeup MR 节点尝试或执行归属已变化，未保存核验证据")
	}
	return nil
}

func (e *Engine) saveCodeupMRVerification(runID, nodeID string, generation, attempt int, entries []domain.CodeupVerifiedRepository) error {
	if len(entries) == 0 {
		return nil
	}
	stored := false
	err := e.updateRunErr(runID, func(r *domain.Run) {
		if nr := r.Nodes[nodeID]; shouldCommitNodeOutcome(*r, nr, generation, attempt, false) {
			stored = true
			nr.CodeupMRVerification = &domain.CodeupMRVerification{CheckedAt: time.Now().UTC(), ResponsibleUserID: r.ExecutionContext.ResponsibleUserID, Attempt: attempt, Passed: true, Repositories: entries}
		}
	})
	if err != nil {
		return err
	}
	if !stored {
		return errors.New("Codeup MR 节点尝试或执行归属已变化，未保存核验证据")
	}
	return nil
}

// Preserve only provider provenance across retries. Zero CheckedAt marks an
// ordinary node's provenance, not a successful or attempted MR gate.
func (e *Engine) initialCodeupMRVerification(run domain.Run, wf domain.WorkflowDefinition, node domain.WorkflowNode) *domain.CodeupMRVerification {
	entries := []domain.CodeupVerifiedRepository{}
	for _, rc := range run.RepositoryContexts() {
		if project, ok := e.codeupMRProject(run, rc); ok && writableWorkBranch(rc) != "" {
			entries = append(entries, domain.CodeupVerifiedRepository{RepositoryID: rc.RepositoryID, Project: project, SourceBranch: writableWorkBranch(rc), TargetBranch: repositoryBaseBranch(rc)})
		}
	}
	if len(entries) == 0 {
		return nil
	}
	check := &domain.CodeupMRVerification{Repositories: entries}
	hadGate := false
	if previous := run.Nodes[node.ID]; previous != nil && previous.CodeupMRVerification != nil {
		hadGate = !previous.CodeupMRVerification.CheckedAt.IsZero()
	}
	if agent, ok := workflowAgent(e.repo, wf, node.AgentID); ok {
		for _, gate := range agent.Verification {
			hadGate = hadGate || strings.EqualFold(gate.Mode, domain.VerificationModeMR)
		}
	}
	if hadGate {
		check.CheckedAt = time.Now().UTC()
	}
	return check
}
