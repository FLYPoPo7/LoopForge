package repo

import (
	"errors"
	"net/url"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Apply a Codeup observation and the existing issue delivery rules atomically.
// Terminal rows leave the refresh queue, so an issue write failure must roll
// back the observation as well, allowing the next scheduled sync to retry.
func (r *DeliveryRepo) updateCodeupMRDeliveryState(project string, iid int, state, target string, mergedAt, checkedAt time.Time) error {
	return r.DB.Transaction(func(tx *gorm.DB) error {
		delivery := newStore(tx).DeliveryRepo
		previous, found := delivery.mrDeliveryState(project, iid)
		if found && state == "merged" && previous.State == state && domain.SameGitBranch(previous.TargetBranch, target) {
			issue, ok := delivery.issues.Issue(previous.IssueID)
			if ok && issue.DeliveryState == "merged" {
				for _, mr := range issue.DeliveryMRList() {
					if domain.SameGongfengMR(mr.URL, previous.MRURL) && mr.State == delivery.classifyMRDelivery(domain.MRDeliveryState{MRIID: iid, IssueID: previous.IssueID, MRProject: project, State: state, TargetBranch: target}) {
						return delivery.recordMRState(project, iid, state, target, mergedAt, checkedAt)
					}
				}
			}
		}
		return delivery.updateMRDeliveryState(project, iid, state, target, mergedAt, checkedAt)
	})
}

// Codeup repositories retain their Git-only transport identity. Match their
// clone host/path rather than assigning a Gongfeng/GitLab project identity.
func (r *DeliveryRepo) codeupDeliveryBranches(project string) (defaultBranch, integrate string, ok bool) {
	return r.codeupDeliveryBranchesForIssue(project, "", 0)
}

func (r *DeliveryRepo) codeupDeliveryBranchesForIssue(project, issueID string, iid int) (defaultBranch, integrate string, ok bool) {
	host, path, valid := domain.CodeupMRProject(project)
	if !valid {
		return "", "", false
	}
	var issue domain.Issue
	repositoryID := ""
	if issueID != "" {
		var found bool
		issue, found = r.issues.Issue(issueID)
		if !found {
			return "", "", false
		}
		for _, mr := range issue.DeliveryMRList() {
			if mr.Project == project && (iid <= 0 || mr.IID == iid) {
				repositoryID = mr.RepositoryID
				break
			}
		}
	}
	matches := 0
	for _, repository := range r.catalog.Repositories() {
		if issueID != "" && (repository.ProjectID != issue.ProjectID || repositoryID != "" && repository.ID != repositoryID) {
			continue
		}
		var remoteHost, remotePath string
		if remote, err := gitwork.ParseSSHRemote(repository.CloneURL); err == nil {
			remoteHost, remotePath = remote.Host, remote.Path
		} else if remote, _, err := gitwork.GitHTTPRepositoryURL(repository.CloneURL); err == nil {
			parsed, _ := url.Parse(remote)
			remoteHost, remotePath = parsed.Host, parsed.Path
		}
		remotePath = strings.TrimSuffix(strings.Trim(remotePath, "/"), ".git")
		if remoteHost == host && remotePath == path {
			defaultBranch, integrate = strings.TrimSpace(repository.DefaultBranch), strings.TrimSpace(repository.IntegrateBranch)
			matches++
			if issueID == "" {
				return defaultBranch, integrate, true
			}
		}
	}
	return defaultBranch, integrate, matches == 1
}

// MarkIssueDeliveredFromSOPCodeupMRs reuses SOP completion and MR state rows.
// Codeup needs the run responsible user for later CU-03 reads. Keep all writes
// atomic: a failed row/issue write must not leave terminal polling state or a
// completed issue. Existing rows belonging to other issues are never reassigned.
func (r *DeliveryRepo) MarkIssueDeliveredFromSOPCodeupMRs(run domain.Run, mrs []domain.DeliveryMR, at time.Time) error {
	issueID, userID := run.ExecutionContext.IssueID, run.ExecutionContext.ResponsibleUserID
	if run.ID == "" || run.Status != "succeeded" {
		return errors.New("Codeup LOOP 尚未完成受控收尾，未登记交付")
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	return r.DB.Transaction(func(tx *gorm.DB) error {
		delivery := newStore(tx).DeliveryRepo
		row, err := delivery.runs.takeRunForUpdate(tx, run.ID)
		if err != nil {
			return err
		}
		current := runFromRow(row)
		if err := delivery.runs.loadRunNodesFrom(tx, &current); err != nil {
			return err
		}
		if current.Status != "succeeded" || !domain.SameCodeupDeliveryExecution(run, current) {
			return errors.New("Codeup LOOP 在复核期间已重跑或执行归属变化，未登记交付")
		}
		delivery.issues = delivery.issues.withCodeupDeliveryIssueLock()
		issue, err := delivery.issues.codeupDeliveryIssue(issueID)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errors.New("Codeup LOOP 交付需求不存在")
		}
		if err != nil {
			return err
		}
		if issue.ProjectID != run.ExecutionContext.ProjectID {
			return errors.New("Codeup LOOP 交付需求项目已变化，未登记交付")
		}
		if issueDeliverySkipped(issue, mrs, at, true) {
			return nil
		}
		for _, mr := range mrs {
			if !strings.HasPrefix(mr.Project, domain.MRProjectCodeup) {
				continue
			}
			project, iid, _, valid := domain.ParseDeliveryMRURL(mr.URL)
			if !valid || project != mr.Project || iid != mr.IID || userID <= 0 || (mr.GongfengState != "opened" && mr.GongfengState != "merged") || mr.SourceBranch == "" || mr.TargetBranch == "" {
				return errors.New("Codeup LOOP 交付标识、状态或责任人无效")
			}
			// Reserve without reassigning, then use a current locked read. A plain
			// preflight read can miss a concurrent registration under MySQL's default
			// repeatable-read isolation; EnsureMRDeliveryState may reassign that row.
			if _, err := insertIgnore(tx, "mr_delivery_states", mrDeliveryRowValues(domain.MRDeliveryState{MRProject: project, MRIID: iid, MRURL: mr.URL, State: "unknown", IssueID: issueID}, at)); err != nil {
				return err
			}
			var previous mrDeliveryStateRow
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("mr_project = ? AND mr_iid = ?", project, iid).Take(&previous).Error; err != nil {
				return err
			}
			if previous.IssueID != "" && previous.IssueID != issueID {
				return errors.New("Codeup MR 已登记到其他需求，未改挂交付")
			}
			if err := tx.Model(&mrDeliveryStateRow{}).Where("mr_project = ? AND mr_iid = ?", project, iid).Updates(map[string]any{"issue_id": issueID, "mr_url": mr.URL}).Error; err != nil {
				return err
			}
			if err := delivery.SetMRDeliveryRegisteredBy(project, iid, userID); err != nil {
				return err
			}
			if err := delivery.recordMRState(project, iid, mr.GongfengState, mr.TargetBranch, time.Time{}, at); err != nil {
				return err
			}
		}
		if err := delivery.MarkIssueDeliveredFromSOPMRs(issueID, mrs, at); err != nil {
			return err
		}
		// The legacy SOP helper may return nil when its bool-returning issue
		// lookup fails. Do not commit MR rows unless completion was persisted.
		completed, err := delivery.issues.codeupDeliveryIssue(issueID)
		if err != nil {
			return err
		}
		if !completed.Completed() || completed.DeliveryState != "merged" || !completed.DeliveryUpdatedAt.Equal(at) {
			return errors.New("Codeup LOOP 需求交付未保存，已回滚 MR 登记")
		}
		return nil
	})
}

// Compatibility reconciliation has no live execution/Git evidence. Even a
// succeeded run (including a human pass) cannot replace CU-04 completion.
func codeupRunNeedsVerifiedDelivery(run domain.Run) bool {
	for _, node := range run.Nodes {
		if node != nil && node.CodeupMRVerification != nil && len(node.CodeupMRVerification.Repositories) > 0 {
			return true
		}
	}
	for _, rc := range run.RepositoryContexts() {
		if rc.ReadOnly || rc.AlignOnly || rc.GongfengProjectID != "" {
			continue
		}
		if remote, err := gitwork.ParseSSHRemote(rc.CloneURL); err == nil && remote.Host == "codeup.aliyun.com" {
			return true
		}
		if remote, _, err := gitwork.GitHTTPRepositoryURL(rc.CloneURL); err == nil {
			parsed, _ := url.Parse(remote)
			if parsed.Host == "codeup.aliyun.com" {
				return true
			}
		}
	}
	return false
}
