package repo

import (
	"net/url"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
	"gorm.io/gorm"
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
					if domain.SameGongfengMR(mr.URL, previous.MRURL) && mr.State == delivery.classifyMRDelivery(domain.MRDeliveryState{MRProject: project, State: state, TargetBranch: target}) {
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
	host, path, valid := domain.CodeupMRProject(project)
	if !valid {
		return "", "", false
	}
	for _, repository := range r.catalog.Repositories() {
		var remoteHost, remotePath string
		if remote, err := gitwork.ParseSSHRemote(repository.CloneURL); err == nil {
			remoteHost, remotePath = remote.Host, remote.Path
		} else if remote, _, err := gitwork.GitHTTPRepositoryURL(repository.CloneURL); err == nil {
			parsed, _ := url.Parse(remote)
			remoteHost, remotePath = parsed.Host, parsed.Path
		}
		remotePath = strings.TrimSuffix(strings.Trim(remotePath, "/"), ".git")
		if remoteHost == host && remotePath == path {
			return strings.TrimSpace(repository.DefaultBranch), strings.TrimSpace(repository.IntegrateBranch), true
		}
	}
	return "", "", false
}
