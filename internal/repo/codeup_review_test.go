package repo

import (
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestCodeupReviewBackgroundRepairCannotBypassRejectedDelivery(t *testing.T) {
	for _, host := range []string{"codeup.aliyun.com", "private.example.com:8443"} {
		t.Run(host, func(t *testing.T) {
			s, err := OpenTest()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(s.Close)
			issue := domain.Issue{ID: "review", ProjectID: "platform", Status: "in_progress", LatestTaskID: "review-task"}
			if err := s.PutIssue(issue); err != nil {
				t.Fatal(err)
			}
			if err := s.PutTask(domain.Task{ID: issue.LatestTaskID, IssueID: issue.ID, RunID: "review-run", Status: "completed"}); err != nil {
				t.Fatal(err)
			}
			project := "codeup:" + host + "/org/repo"
			run := domain.Run{ID: "review-run", Status: "succeeded", UpdatedAt: time.Now().UTC(), ExecutionContext: domain.TelemetryContext{ProjectID: "platform", IssueID: issue.ID}, Repositories: []domain.RepositoryContext{{RepositoryID: "repo", Provider: "https", CloneURL: "https://" + host + "/org/repo.git", WorkBranch: "work"}}, Nodes: map[string]*domain.NodeRun{"mr": {Status: "succeeded", CodeupMRVerification: &domain.CodeupMRVerification{Passed: false, Repositories: []domain.CodeupVerifiedRepository{{RepositoryID: "repo", Project: project}}}}}}
			if err := s.PutRun(run); err != nil {
				t.Fatal(err)
			}
			if err := s.ReconcileCompletedDeliveries(); err != nil {
				t.Fatal(err)
			}
			got, _ := s.Issue(issue.ID)
			if got.Completed() || got.DeliveryLocked() {
				t.Fatal("background repair completed an unverified Codeup LOOP")
			}
		})
	}
}

func TestCodeupReviewArtifactDiscoveryCannotRegisterUnverifiedMR(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	run := domain.Run{ID: "review-artifact", Status: "succeeded", ExecutionContext: domain.TelemetryContext{IssueID: "review"}, Artifacts: []domain.Artifact{{ID: "report", Name: "mr-body", NodeID: "mr", Content: "https://codeup.aliyun.com/org/repo/change/7\nhttps://git.example.com/team/repo/merge_requests/3"}}}
	if err := s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	if err := s.DiscoverMRDeliveryStatesFromArtifacts(); err != nil {
		t.Fatal(err)
	}
	keys := []domain.MRDeliveryKey{{Project: "codeup:codeup.aliyun.com/org/repo", IID: 7}, {Project: "team/repo", IID: 3}}
	rows := s.MRDeliveryStatesMap(keys)
	if _, found := rows[keys[0]]; found {
		t.Fatal("an untrusted report registered a Codeup MR")
	}
	if _, found := rows[keys[1]]; !found {
		t.Fatal("legacy Gongfeng discovery changed")
	}
}
