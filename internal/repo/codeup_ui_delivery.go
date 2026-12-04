package repo

import (
	"errors"
	"strings"
	"time"

	"agentflow/internal/domain"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Observe a Codeup merge without registering or reassigning MRs.
// The remote write and this transaction are separate: a storage error must be
// reported as pending local sync, never as an unmerged remote MR.
func (r *DeliveryRepo) ApplyCodeupIssueMRMerge(issueID, projectID string, mr domain.DeliveryMR, at time.Time) error {
	project, iid, _, valid := domain.ParseDeliveryMRURL(mr.URL)
	if !valid || !strings.HasPrefix(project, domain.MRProjectCodeup) || project != mr.Project || iid != mr.IID || mr.TargetBranch == "" {
		return errors.New("Codeup 合入观察标识无效")
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	return r.DB.Transaction(func(tx *gorm.DB) error {
		d := newStore(tx).DeliveryRepo
		d.issues = d.issues.withCodeupDeliveryIssueLock()
		issue, err := d.issues.codeupDeliveryIssue(issueID)
		if err != nil {
			return err
		}
		if issue.ProjectID != projectID || !issue.HasDeliveryMR(mr.URL) {
			return errors.New("需求的 MR 关联已变化，未更新交付")
		}
		for _, entry := range issue.DeliveryMRList() {
			if domain.SameGongfengMR(entry.URL, mr.URL) && (entry.Project != mr.Project || entry.IID != mr.IID || entry.RepositoryID != "" && entry.RepositoryID != mr.RepositoryID || entry.SourceBranch != "" && entry.SourceBranch != mr.SourceBranch || entry.TargetBranch != "" && entry.TargetBranch != mr.TargetBranch) {
				return errors.New("需求的 MR 仓库或分支关联已变化，未更新交付")
			}
		}
		var row mrDeliveryStateRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("mr_project = ? AND mr_iid = ?", mr.Project, mr.IID).Take(&row).Error; err != nil {
			return err
		}
		if row.IssueID != issueID || !domain.SameGongfengMR(row.MRURL, mr.URL) {
			return errors.New("MR 已关联其他需求，未改挂交付")
		}
		if _, _, ok := d.codeupDeliveryBranchesForIssue(mr.Project, issueID, mr.IID); !ok {
			return errors.New("需求仓库配置已变化或不唯一，未更新交付")
		}
		classified := d.classifyMRDelivery(domain.MRDeliveryState{MRIID: mr.IID, IssueID: issueID, MRProject: mr.Project, State: "merged", TargetBranch: mr.TargetBranch})
		if classified == "unknown" {
			return errors.New("需求仓库的交付分支配置无效，未更新交付")
		}
		if row.State == "merged" && domain.SameGitBranch(row.TargetBranch, mr.TargetBranch) {
			for _, entry := range issue.DeliveryMRList() {
				if domain.SameGongfengMR(entry.URL, mr.URL) && (entry.State == classified || domain.KeepMainlineDeliveryLabel(entry.State, classified)) {
					return d.recordMRState(mr.Project, mr.IID, "merged", mr.TargetBranch, time.Time{}, at)
				}
			}
		}
		if err := d.updateMRDeliveryState(mr.Project, mr.IID, "merged", mr.TargetBranch, time.Time{}, at); err != nil {
			return err
		}
		current, err := d.issues.codeupDeliveryIssue(issueID)
		if err != nil {
			return err
		}
		// Manual close/reopen protection belongs to the existing issue rules.
		if !issue.ManuallyClosed() && !strings.EqualFold(issue.DeliveryState, "reopened") {
			expected := d.classifyMRDelivery(domain.MRDeliveryState{MRIID: mr.IID, IssueID: issueID, MRProject: mr.Project, State: "merged", TargetBranch: mr.TargetBranch})
			for _, entry := range current.DeliveryMRList() {
				if domain.SameGongfengMR(entry.URL, mr.URL) && entry.State == expected {
					return nil
				}
			}
			return errors.New("合入状态未保存，已回滚本地观察")
		}
		return nil
	})
}
