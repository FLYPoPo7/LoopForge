package engine

import (
	"context"
	"os"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestCodeupReviewRetryKeepsPrivateInstanceProvenance(t *testing.T) {
	e, st, run, _ := newCodeupDeliveryEngine(t)
	if err := st.PutUser(domain.User{LoginName: "review-private"}); err != nil {
		t.Fatal(err)
	}
	user, _ := st.UserByLoginName("review-private")
	run.ExecutionContext.ResponsibleUserID = user.ID
	run.Repositories[0].CloneURL = "https://private.example.com/org/repo.git"
	project := "codeup:private.example.com/org/repo"
	run.Nodes["mr"].Status = "pending"
	run.Nodes["mr"].CodeupMRVerification = &domain.CodeupMRVerification{Passed: true, CheckedAt: time.Now().UTC(), Repositories: []domain.CodeupVerifiedRepository{{RepositoryID: "repo", Project: project}}}
	if err := st.PutRun(run); err != nil {
		t.Fatal(err)
	}
	if _, err := e.acquireLease(run); err != nil {
		t.Fatal(err)
	}
	wf := domain.WorkflowDefinition{ID: "review", SandboxProfileID: "missing-review-profile"}
	e.executeNode(context.Background(), run.ID, wf, domain.WorkflowNode{ID: "mr", Type: "agent", MaxAttempts: 1})
	stored, _ := st.RunProgress(run.ID)
	if _, ok := e.codeupMRProject(stored, stored.Repositories[0]); !ok {
		t.Fatal("retry erased the last Codeup provenance after credentials were revoked")
	}
	if stored.Nodes["mr"].CodeupMRVerification == nil || stored.Nodes["mr"].CodeupMRVerification.Passed {
		t.Fatal("retry preserved old verification success")
	}
}

func TestCodeupReviewStaleCompletionCannotDeliverAfterRunChanges(t *testing.T) {
	for _, change := range []string{"rerun", "responsible-user", "node-attempt", "issue-project"} {
		t.Run(change, func(t *testing.T) {
			e, st, run, mr := newCodeupDeliveryEngine(t)
			entry := domain.CodeupVerifiedRepository{RepositoryID: "repo", Project: mr.Project, SourceBranch: mr.SourceBranch, TargetBranch: mr.TargetBranch, LocalTip: codeupGateTip, PushedTip: codeupGateTip, Ahead: 1, MR: mr}
			if err := e.saveCodeupMRVerification(run.ID, "mr", 0, 1, []domain.CodeupVerifiedRepository{entry}); err != nil {
				t.Fatal(err)
			}
			snapshot, _ := st.RunProgress(run.ID)
			snapshot.Status = "succeeded"
			snapshot.Nodes["mr"].Status = "succeeded"
			if err := st.PutRun(snapshot); err != nil {
				t.Fatal(err)
			}
			e.FindBranchMRsInto = func(domain.BranchMRQuery) ([]domain.DeliveryMR, error) {
				changed, _ := st.RunProgress(run.ID)
				switch change {
				case "rerun":
					changed.Status = "running"
					changed.Nodes["mr"].Status = "pending"
				case "responsible-user":
					changed.ExecutionContext.ResponsibleUserID++
				case "node-attempt":
					changed.Nodes["mr"].Attempt++
				case "issue-project":
					issue, _ := st.Issue("CU-04")
					issue.ProjectID = "other-project"
					if err := st.PutIssue(issue); err != nil {
						t.Fatal(err)
					}
				}
				if err := st.PutRun(changed); err != nil {
					t.Fatal(err)
				}
				return []domain.DeliveryMR{mr}, nil
			}
			handled, err := e.completeCodeupRunDelivery(snapshot, time.Now(), func(domain.Run, domain.RepositoryContext) (pushedWork, error) {
				return pushedWork{Tip: codeupGateTip, LocalTip: codeupGateTip, Ahead: 1}, nil
			})
			if !handled || err == nil {
				t.Fatalf("stale completion accepted: %v %v", handled, err)
			}
			issue, _ := st.Issue("CU-04")
			if issue.Completed() || len(issue.DeliveryMRList()) != 0 {
				t.Fatal("stale callback updated requirement")
			}
		})
	}
}

func TestCodeupReviewSkippedEvidenceWriteIsNotSuccess(t *testing.T) {
	e, _, run, mr := newCodeupDeliveryEngine(t)
	entry := domain.CodeupVerifiedRepository{RepositoryID: "repo", Project: mr.Project}
	if err := e.saveCodeupMRVerification(run.ID, "mr", 99, 1, []domain.CodeupVerifiedRepository{entry}); err == nil {
		t.Fatal("generation fence skip reported as saved evidence")
	}
	if err := e.beginCodeupMRVerification(run.ID, "mr", 0, 99, []verificationRun{{gate: domain.VerificationGate{Mode: "mr"}}}); err == nil {
		t.Fatal("attempt fence skip reported as successful reset")
	}
}

func TestCodeupReviewRunnerSourceObservationIsAttemptScoped(t *testing.T) {
	e, _ := cvETerminalEngine(t, domain.RunnerTaskSuccess, codeupGateTip+" "+codeupGateTip+" 1", "", nil)
	run := cvERunnerRun("review-runner-source", "runner-terminal")
	rc := codeupGateRepository()
	run.Repositories = []domain.RepositoryContext{rc}
	run.ExecutionContext.RunnerWorkspaceLayout = domain.RunnerWorkspaceLayoutShared
	run.Nodes = map[string]*domain.NodeRun{"mr": {NodeID: "mr", Status: "succeeded", Attempt: 1, CodeupMRVerification: &domain.CodeupMRVerification{CheckedAt: time.Now().UTC(), Passed: true, Attempt: 1, ResponsibleUserID: run.ExecutionContext.ResponsibleUserID, Repositories: []domain.CodeupVerifiedRepository{{RepositoryID: rc.RepositoryID, Project: codeupCloneMRProject(rc.CloneURL)}}}}}
	if err := e.repo.PutRun(run); err != nil {
		t.Fatal(err)
	}
	reader := e.captureCodeupDeliveryWork(run)
	if reader == nil {
		t.Fatal("no Runner source reader")
	}
	work, err := reader(run, rc)
	if err != nil || work.LocalTip != codeupGateTip {
		t.Fatalf("runner source=%+v %v", work, err)
	}
	changed := run
	changed.Nodes = map[string]*domain.NodeRun{"mr": {NodeID: "mr", Status: "succeeded", Attempt: 2}}
	if _, err := reader(changed, rc); err == nil {
		t.Fatal("source from an earlier node attempt was reused")
	}
}

func TestCodeupReviewMissingExecutionDoesNotPrepareNewCheckout(t *testing.T) {
	e, _, run, mr := newCodeupDeliveryEngine(t)
	run.Nodes["mr"].Status = "succeeded"
	run.Nodes["mr"].CodeupMRVerification = &domain.CodeupMRVerification{CheckedAt: time.Now().UTC(), Passed: true, Attempt: 1, ResponsibleUserID: run.ExecutionContext.ResponsibleUserID, Repositories: []domain.CodeupVerifiedRepository{{RepositoryID: "repo", Project: mr.Project}}}
	workspace := e.RunWorkspace(run.ID)
	if _, err := os.Stat(workspace); !os.IsNotExist(err) {
		t.Fatalf("fixture workspace unexpectedly exists: %v", err)
	}
	reader := e.captureCodeupDeliveryWork(run)
	if _, err := reader(run, run.Repositories[0]); err == nil {
		t.Fatal("missing authoritative execution was accepted")
	}
	if _, err := os.Stat(workspace); !os.IsNotExist(err) {
		t.Fatal("verification recreated a checkout")
	}
}

func TestCodeupReviewStaleMetadataDoesNotStartSourceProbe(t *testing.T) {
	// No new execution or credentials are needed to reject stale metadata.
	e, _, run, _ := newCodeupDeliveryEngine(t)
	run.Nodes["mr"].CodeupMRVerification = &domain.CodeupMRVerification{Passed: true, Attempt: 99, CheckedAt: time.Now().UTC(), ResponsibleUserID: run.ExecutionContext.ResponsibleUserID}
	if reader := e.captureCodeupDeliveryWork(run); reader != nil {
		t.Fatal("stale attempt started a source probe")
	}
}
