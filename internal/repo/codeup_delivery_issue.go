package repo

import (
	"agentflow/internal/domain"
	"gorm.io/gorm"
)

// Use current locked issue reads throughout CU-04's transaction, including the
// existing SOP completion and PutIssue preparation. Under MySQL REPEATABLE READ,
// locking only the first read is insufficient: a later plain read would return
// the older run_nodes snapshot and could overwrite a close/edit or resurrect a
// deleted issue. The scoped Repo keeps this behavior out of other providers.
func (r *IssuesRepo) withCodeupDeliveryIssueLock() *IssuesRepo {
	return &IssuesRepo{
		deps:     &deps{DB: r.locking(r.DB).Session(&gorm.Session{})},
		projects: r.projects,
		users:    r.users,
		tasks:    r.tasks,
	}
}

// Keep database and payload errors distinct from a missing issue. The existing
// bool-returning Issue API is retained for legacy callers.
func (r *IssuesRepo) codeupDeliveryIssue(id string) (domain.Issue, error) {
	var row issueRow
	if err := r.DB.Where("id = ?", id).Take(&row).Error; err != nil {
		return domain.Issue{}, err
	}
	var issue domain.Issue
	if err := jsonUnmarshal(row.Payload, &issue); err != nil {
		return domain.Issue{}, err
	}
	if row.AssigneeUserID != nil {
		issue.AssigneeUserID = *row.AssigneeUserID
	} else {
		issue.AssigneeUserID = 0
	}
	return issue, nil
}
