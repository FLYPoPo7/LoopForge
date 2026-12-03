package engine

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"agentflow/internal/domain"
)

// Complete Codeup deliveries through the existing SOP delivery contract. Never
// fall back to an Agent report, telemetry URL, decision.md or owner credential.
// Workflow success and remote MR verification remain distinct facts: manual
// approval may finish the run, but missing evidence leaves the issue unchanged.
func (e *Engine) completeCodeupRunDelivery(run domain.Run, at time.Time, fresh codeupWorkReader) (bool, error) {
	repositories := []domain.RepositoryContext{}
	for _, rc := range run.RepositoryContexts() {
		if _, ok := e.codeupMRProject(run, rc); ok && writableWorkBranch(rc) != "" {
			repositories = append(repositories, rc)
		}
	}
	if len(repositories) == 0 {
		return false, nil
	}
	issue, ok := e.repo.Issue(run.ExecutionContext.IssueID)
	if !ok || issue.ProjectID != run.ExecutionContext.ProjectID {
		return true, errors.New("Codeup LOOP 交付需求与运行项目不符")
	}
	latest, node := latestCodeupMRVerification(run)
	if latest == nil || !latest.Passed || latest.CheckedAt.IsZero() || node.Status != "succeeded" || latest.Attempt != node.Attempt || latest.ResponsibleUserID != run.ExecutionContext.ResponsibleUserID {
		return true, errors.New("Codeup LOOP 未完成远端 MR 核验，未登记交付或更新需求；人工通过不代表远端核验成功，请在专用运行中重新核验")
	}
	verified := []domain.DeliveryMR{}
	for _, rc := range repositories {
		project, _ := e.codeupMRProject(run, rc)
		var entry *domain.CodeupVerifiedRepository
		for i := range latest.Repositories {
			candidate := &latest.Repositories[i]
			if candidate.RepositoryID == rc.RepositoryID && candidate.Project == project && candidate.SourceBranch == writableWorkBranch(rc) && candidate.TargetBranch == repositoryBaseBranch(rc) {
				entry = candidate
				break
			}
		}
		if entry == nil || !validCodeupCommit(entry.LocalTip) || entry.Ahead < 0 {
			return true, fmt.Errorf("Codeup 仓库 %s 缺少本轮 MR 核验证据", rc.RepositoryID)
		}
		if fresh == nil {
			return true, errors.New("Codeup 交付缺少收尾 Git 复核，未更新需求")
		}
		work, err := fresh(run, rc)
		if err != nil {
			return true, fmt.Errorf("Codeup 收尾 Git 复核失败，未更新需求：%w", err)
		}
		if work.LocalTip != entry.LocalTip || work.Ahead != entry.Ahead || (work.Tip != "-" && work.Tip != work.LocalTip) {
			return true, errors.New("Codeup 门禁后的源码或远端提交已变化，请重新核验 MR，未更新需求")
		}
		if entry.Ahead == 0 {
			continue
		}
		if e.FindBranchMRsInto == nil || entry.MR.IID <= 0 {
			return true, errors.New("Codeup LOOP 缺少已核验 MR 查询入口或编号")
		}
		mrs, err := e.FindBranchMRsInto(domain.BranchMRQuery{ProjectID: run.ExecutionContext.ProjectID, RemoteProject: project, SourceBranch: entry.SourceBranch, TargetBranch: entry.TargetBranch, ResponsibleUserID: run.ExecutionContext.ResponsibleUserID})
		if err != nil {
			return true, fmt.Errorf("Codeup LOOP 交付复核失败，未更新需求：%w", err)
		}
		same := []domain.DeliveryMR{}
		for _, mr := range mrs {
			if mr.IID == entry.MR.IID {
				same = append(same, mr)
			}
		}
		currentEntry := *entry
		currentEntry.PushedTip = work.Tip
		mr, err := matchingCodeupMR(same, currentEntry)
		if err != nil {
			return true, fmt.Errorf("Codeup LOOP 交付复核失败，未更新需求：%w", err)
		}
		mr.Repository = rc.Name
		verified = append(verified, mr)
	}
	// Keep GitHub/GitLab/Gongfeng resolution and issue status semantics intact.
	mrs := []domain.DeliveryMR{}
	for _, mr := range e.deliveryMRsFromRun(run) {
		if !strings.HasPrefix(mr.Project, domain.MRProjectCodeup) {
			mrs = append(mrs, mr)
		}
	}
	mrs = append(mrs, verified...)
	return true, e.repo.MarkIssueDeliveredFromSOPCodeupMRs(run, mrs, at)
}

func latestCodeupMRVerification(run domain.Run) (*domain.CodeupMRVerification, *domain.NodeRun) {
	var latest *domain.CodeupMRVerification
	var node *domain.NodeRun
	for _, nr := range run.Nodes {
		if nr == nil || nr.CodeupMRVerification == nil || nr.CodeupMRVerification.CheckedAt.IsZero() {
			continue
		}
		check := nr.CodeupMRVerification
		if latest == nil || check.CheckedAt.After(latest.CheckedAt) {
			latest, node = check, nr
		}
	}
	return latest, node
}
