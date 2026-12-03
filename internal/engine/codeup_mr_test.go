package engine

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

const codeupGateTip = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const codeupGateOld = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

func codeupGateRepository() domain.RepositoryContext {
	return domain.RepositoryContext{RepositoryID: "repo", Name: "repo", Provider: "https", CloneURL: "https://codeup.aliyun.com/0123456789abcdef01234567/team/repo.git", WorkspaceDir: "repo", WorkBranch: "feature/work", BaseBranch: "release", DefaultBranch: "main"}
}

func codeupGateMR(rc domain.RepositoryContext, sha, state string) domain.DeliveryMR {
	project := codeupCloneMRProject(rc.CloneURL)
	return domain.DeliveryMR{Project: project, IID: 7, URL: strings.TrimSuffix(rc.CloneURL, ".git") + "/change/7", State: state, GongfengState: state, HeadSHA: sha, SourceBranchHeadSHA: sha, SourceBranch: rc.WorkBranch, TargetBranch: repositoryBaseBranch(rc)}
}

func TestCodeupMRGateRequiresThisRepositoryBranchAndPushedTip(t *testing.T) {
	t.Parallel()
	rc := codeupGateRepository()
	run := domain.Run{ExecutionContext: domain.TelemetryContext{ProjectID: "platform", ResponsibleUserID: 17}, Repositories: []domain.RepositoryContext{rc}}
	for _, tc := range []struct {
		name   string
		mutate func(*domain.DeliveryMR, *pushedWork)
		want   bool
	}{
		{"open", func(*domain.DeliveryMR, *pushedWork) {}, true},
		{"merged", func(m *domain.DeliveryMR, _ *pushedWork) { m.State, m.GongfengState = "merged", "merged" }, true},
		{"merged and deleted source", func(m *domain.DeliveryMR, p *pushedWork) { m.State, m.GongfengState, p.Tip = "merged", "merged", "-" }, true},
		{"unpublished", func(_ *domain.DeliveryMR, p *pushedWork) { p.Tip = "-" }, false},
		{"old pushed tip", func(_ *domain.DeliveryMR, p *pushedWork) { p.Tip = codeupGateOld }, false},
		{"stale open MR", func(m *domain.DeliveryMR, _ *pushedWork) { m.HeadSHA = codeupGateOld }, false},
		{"old merged MR", func(m *domain.DeliveryMR, _ *pushedWork) {
			m.State, m.GongfengState, m.HeadSHA = "merged", "merged", codeupGateOld
		}, false},
		{"closed", func(m *domain.DeliveryMR, _ *pushedWork) { m.State, m.GongfengState = "closed", "closed" }, false},
		{"branch tip from another remote", func(m *domain.DeliveryMR, _ *pushedWork) { m.SourceBranchHeadSHA = codeupGateOld }, false},
		{"missing head", func(m *domain.DeliveryMR, _ *pushedWork) { m.HeadSHA = "" }, false},
		{"other repo", func(m *domain.DeliveryMR, _ *pushedWork) {
			m.Project, m.URL = "codeup:codeup.aliyun.com/other/repo", "https://codeup.aliyun.com/other/repo/change/7"
		}, false},
		{"wrong source", func(m *domain.DeliveryMR, _ *pushedWork) { m.SourceBranch = "other" }, false},
		{"wrong target", func(m *domain.DeliveryMR, _ *pushedWork) { m.TargetBranch = "main" }, false},
		{"wrong link", func(m *domain.DeliveryMR, _ *pushedWork) { m.URL = "https://codeup.aliyun.com/other/repo/change/7" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mr := codeupGateMR(rc, codeupGateTip, "opened")
			proof := pushedWork{Tip: codeupGateTip, LocalTip: codeupGateTip, Ahead: 2}
			tc.mutate(&mr, &proof)
			e := &Engine{FindBranchMRsInto: func(q domain.BranchMRQuery) ([]domain.DeliveryMR, error) {
				if q.RemoteProject != codeupCloneMRProject(rc.CloneURL) || q.ResponsibleUserID != 17 || q.GitToken != "" || q.TargetBranch != "release" {
					t.Fatalf("wrong execution scope: %+v", q)
				}
				return []domain.DeliveryMR{mr}, nil
			}}
			evidence, err := e.verifyRunMRsWithEvidence(run, "legacy-github-token", func(domain.RepositoryContext) (pushedWork, error) { return proof, nil })
			if (err == nil) != tc.want || (!tc.want && len(evidence) != 0) {
				t.Fatalf("evidence=%+v err=%v", evidence, err)
			}
			if tc.want && (len(evidence) != 1 || evidence[0].MR.IID != 7 || evidence[0].LocalTip != codeupGateTip) {
				t.Fatalf("wrong evidence: %+v", evidence)
			}
		})
	}
	e := &Engine{FindBranchMRsInto: func(domain.BranchMRQuery) ([]domain.DeliveryMR, error) { return nil, errors.New("HTTP 403") }}
	if err := e.verifyRunMRs(run, "", func(domain.RepositoryContext) (pushedWork, error) {
		return pushedWork{Tip: codeupGateTip, LocalTip: codeupGateTip, Ahead: 1}, nil
	}); !errors.Is(err, errMRUnverifiable) || !strings.Contains(err.Error(), "403") {
		t.Fatalf("remote failure=%v", err)
	}
}

func TestCodeupMRGateDoesNotMixSameNamedRepositories(t *testing.T) {
	t.Parallel()
	first, second := codeupGateRepository(), codeupGateRepository()
	second.RepositoryID, second.CloneURL, second.WorkspaceDir = "other", "https://codeup.aliyun.com/0123456789abcdef01234567/other/repo.git", "other"
	ro := first
	ro.RepositoryID, ro.ReadOnly = "reference", true
	run := domain.Run{Repositories: []domain.RepositoryContext{first, second, ro}}
	queries := 0
	e := &Engine{FindBranchMRsInto: func(q domain.BranchMRQuery) ([]domain.DeliveryMR, error) {
		queries++
		return []domain.DeliveryMR{codeupGateMR(first, codeupGateTip, "opened")}, nil
	}}
	pending := func(rc domain.RepositoryContext) (pushedWork, error) {
		if rc.ReadOnly {
			t.Fatal("read-only repository probed")
		}
		tip := codeupGateTip
		if rc.RepositoryID == second.RepositoryID {
			tip = codeupGateOld
		}
		return pushedWork{Tip: tip, LocalTip: tip, Ahead: 1}, nil
	}
	if err := e.verifyRunMRs(run, "", pending); err == nil || queries != 2 {
		t.Fatalf("other repository borrowed MR/SHA: %v reads=%d", err, queries)
	}
	e.FindBranchMRsInto = func(q domain.BranchMRQuery) ([]domain.DeliveryMR, error) {
		if q.RemoteProject == codeupCloneMRProject(first.CloneURL) {
			return []domain.DeliveryMR{codeupGateMR(first, codeupGateTip, "opened")}, nil
		}
		return []domain.DeliveryMR{codeupGateMR(second, codeupGateOld, "merged")}, nil
	}
	if err := e.verifyRunMRs(run, "", pending); err != nil {
		t.Fatal(err)
	}
}

func TestCodeupMRPendingReadsRealGitIncludingUnpushedAndDeletedBranches(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	remote := filepath.Join(root, "remote.git")
	checkout := filepath.Join(root, "repo")
	git(root, "init", "-q", "--bare", "--initial-branch=main", remote)
	git(root, "clone", "-q", remote, checkout)
	git(checkout, "commit", "--allow-empty", "-qm", "baseline")
	git(checkout, "push", "-q", "origin", "HEAD:main")
	if err := gitwork.RecordBaseline(checkout, "main"); err != nil {
		t.Fatal(err)
	}
	git(checkout, "checkout", "-qb", "feature/work")
	rc := codeupGateRepository()
	rc.CloneURL, rc.BaseBranch = remote, "main"
	probe := func() (pushedWork, error) {
		cmd := exec.Command("sh", "-c", bindExecutionTarget(codeupMRPendingCommand(rc), executionTarget{Scope: domain.ExecutionScopeRepositories, Repository: &rc}))
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err != nil {
			return pushedWork{}, err
		}
		return parseCodeupMRPending(string(out))
	}
	initial, err := probe()
	if err != nil || initial.Ahead != 0 || initial.Tip != "-" {
		t.Fatalf("initial=%+v %v", initial, err)
	}
	git(checkout, "commit", "--allow-empty", "-qm", "work")
	unpushed, err := probe()
	if err != nil || unpushed.Ahead != 1 || unpushed.Tip != "-" {
		t.Fatalf("unpushed=%+v %v", unpushed, err)
	}
	git(checkout, "push", "-q", "origin", "HEAD:feature/work")
	pushed, err := probe()
	if err != nil || pushed.Tip != unpushed.LocalTip || pushed.Ahead != 1 {
		t.Fatalf("pushed=%+v %v", pushed, err)
	}
	// Existing SSH credential bindings use insteadOf aliases. Verify the raw
	// origin while allowing Git's established transport rewrite to do its work.
	rewritten := "ssh://git@codeup.example.com:2222/org/repo.git"
	git(checkout, "remote", "set-url", "origin", rewritten)
	git(checkout, "config", "url."+remote+".insteadOf", rewritten)
	rc.CloneURL = rewritten
	viaBinding, err := probe()
	if err != nil || viaBinding.Tip != pushed.Tip || viaBinding.LocalTip != pushed.LocalTip {
		t.Fatalf("credential URL rewrite was rejected: %+v %v", viaBinding, err)
	}
	git(checkout, "remote", "set-url", "origin", remote)
	git(checkout, "config", "--unset", "url."+remote+".insteadOf")
	rc.CloneURL = remote
	git(checkout, "push", "-q", "origin", "HEAD:main")
	git(checkout, "push", "-q", "origin", "--delete", "feature/work")
	git(checkout, "fetch", "-q", "origin")
	deleted, err := probe()
	if err != nil || deleted.Ahead != 1 || deleted.LocalTip != pushed.Tip || deleted.Tip != "-" {
		t.Fatalf("merged/deleted=%+v %v", deleted, err)
	}
	git(checkout, "remote", "set-url", "origin", filepath.Join(root, "other.git"))
	if _, err := probe(); err == nil {
		t.Fatal("foreign origin accepted")
	}
	for _, raw := range []string{"- short 1", codeupGateTip + " " + codeupGateTip + " -1", "fatal: network"} {
		if _, err := parseCodeupMRPending(raw); err == nil {
			t.Fatalf("invalid proof accepted: %s", raw)
		}
	}
}

func newCodeupDeliveryEngine(t *testing.T) (*Engine, *repo.Store, domain.Run, domain.DeliveryMR) {
	t.Helper()
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	rc := codeupGateRepository()
	if err := st.PutRepository(domain.Repository{ID: rc.RepositoryID, ProjectID: "platform", Name: rc.Name, Provider: rc.Provider, CloneURL: rc.CloneURL, DefaultBranch: rc.DefaultBranch}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutIssue(domain.Issue{ID: "CU-04", ProjectID: "platform", Status: "in_progress"}); err != nil {
		t.Fatal(err)
	}
	run := domain.Run{ID: "cu04-run", Status: "running", ExecutionContext: domain.TelemetryContext{ProjectID: "platform", IssueID: "CU-04", ResponsibleUserID: 17}, Repositories: []domain.RepositoryContext{rc}, Nodes: map[string]*domain.NodeRun{"mr": {NodeID: "mr", Status: "running", Attempt: 1, StartedAt: time.Now().UTC()}}, CreatedAt: time.Now().UTC()}
	if err := st.PutRun(run); err != nil {
		t.Fatal(err)
	}
	e := New(st, runtime.NewManager(t.TempDir()))
	mr := codeupGateMR(rc, codeupGateTip, "opened")
	e.FindBranchMRsInto = func(domain.BranchMRQuery) ([]domain.DeliveryMR, error) { return []domain.DeliveryMR{mr}, nil }
	return e, st, run, mr
}

func TestCodeupMRVerificationPersistsAndDrivesExistingSOPDelivery(t *testing.T) {
	e, st, run, mr := newCodeupDeliveryEngine(t)
	checks, err := e.verifyRunMRsWithEvidence(run, "", func(domain.RepositoryContext) (pushedWork, error) {
		return pushedWork{Tip: codeupGateTip, LocalTip: codeupGateTip, Ahead: 1}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.saveCodeupMRVerification(run.ID, "mr", 0, 1, checks); err != nil {
		t.Fatal(err)
	}
	stored, _ := st.RunProgress(run.ID)
	stored.Nodes["mr"].Status = "succeeded"
	stored.Status = "succeeded"
	if err := st.PutRun(stored); err != nil {
		t.Fatal(err)
	}
	// A new Engine must read durable node payloads, not an in-memory MR cache.
	e2 := New(st, runtime.NewManager(t.TempDir()))
	e2.FindBranchMRsInto = e.FindBranchMRsInto
	stored, _ = st.RunProgress(run.ID)
	if stored.Nodes["mr"].CodeupMRVerification == nil || !stored.Nodes["mr"].CodeupMRVerification.Passed {
		t.Fatal("evidence did not survive payload reload")
	}
	at := time.Now().UTC()
	for range 2 {
		if handled, err := e2.completeCodeupRunDelivery(stored, at, func(domain.Run, domain.RepositoryContext) (pushedWork, error) {
			return pushedWork{Tip: codeupGateTip, LocalTip: codeupGateTip, Ahead: 1}, nil
		}); !handled || err != nil {
			t.Fatalf("delivery=%v %v", handled, err)
		}
	}
	issue, _ := st.Issue("CU-04")
	list := issue.DeliveryMRList()
	if issue.Status != "done" || len(list) != 1 || list[0].SourceBranch != "feature/work" || list[0].State != "opened" {
		t.Fatalf("SOP contract changed: %+v", issue)
	}
	rows := st.MRDeliveryStatesMap([]domain.MRDeliveryKey{{Project: mr.Project, IID: 7}})
	row := rows[domain.MRDeliveryKey{Project: mr.Project, IID: 7}]
	if len(rows) != 1 || row.RegisteredBy != 17 || row.IssueID != "CU-04" || row.State != "opened" || row.TargetBranch != "release" || row.CheckedAt.IsZero() {
		t.Fatalf("registration=%+v", rows)
	}
}

func TestCodeupDeliveryDoesNotTreatManualApprovalOrOldEvidenceAsRemoteSuccess(t *testing.T) {
	for _, reason := range []string{"manual", "failed-next-gate", "old-attempt", "other-user", "wrong-repository", "remote-failure", "remote-head-changed", "different-mr"} {
		t.Run(reason, func(t *testing.T) {
			e, st, run, mr := newCodeupDeliveryEngine(t)
			entry := domain.CodeupVerifiedRepository{RepositoryID: "repo", Project: mr.Project, SourceBranch: mr.SourceBranch, TargetBranch: mr.TargetBranch, LocalTip: codeupGateTip, PushedTip: codeupGateTip, Ahead: 1, MR: mr}
			if reason != "manual" {
				if err := e.saveCodeupMRVerification(run.ID, "mr", 0, 1, []domain.CodeupVerifiedRepository{entry}); err != nil {
					t.Fatal(err)
				}
			}
			if reason == "failed-next-gate" {
				if err := e.beginCodeupMRVerification(run.ID, "mr", 0, 1, []verificationRun{{gate: domain.VerificationGate{Mode: "mr"}}}); err != nil {
					t.Fatal(err)
				}
			}
			stored, _ := st.RunProgress(run.ID)
			stored.Nodes["mr"].Status = "succeeded"
			switch reason {
			case "old-attempt":
				stored.Nodes["mr"].Attempt++
			case "other-user":
				stored.ExecutionContext.ResponsibleUserID++
			case "wrong-repository":
				stored.Repositories[0].CloneURL = "https://codeup.aliyun.com/another/repo.git"
			case "remote-failure":
				e.FindBranchMRsInto = func(domain.BranchMRQuery) ([]domain.DeliveryMR, error) { return nil, errors.New("HTTP 401") }
			case "different-mr":
				mr.IID, mr.URL = 8, strings.TrimSuffix(mr.URL, "7")+"8"
				e.FindBranchMRsInto = func(domain.BranchMRQuery) ([]domain.DeliveryMR, error) { return []domain.DeliveryMR{mr}, nil }
			case "remote-head-changed":
				mr.HeadSHA = codeupGateOld
				e.FindBranchMRsInto = func(domain.BranchMRQuery) ([]domain.DeliveryMR, error) { return []domain.DeliveryMR{mr}, nil }
			}
			stored.Artifacts = []domain.Artifact{{Name: "mr-body", Content: mr.URL}, {Name: "decision.md", Content: "pass"}}
			stored.Status = "succeeded"
			if err := st.PutRun(stored); err != nil {
				t.Fatal(err)
			}
			if handled, err := e.completeCodeupRunDelivery(stored, time.Now(), func(domain.Run, domain.RepositoryContext) (pushedWork, error) {
				return pushedWork{Tip: codeupGateTip, LocalTip: codeupGateTip, Ahead: 1}, nil
			}); !handled || err == nil {
				t.Fatalf("unverified delivery accepted: %v %v", handled, err)
			}
			issue, _ := st.Issue("CU-04")
			if issue.Completed() || len(issue.DeliveryMRList()) != 0 {
				t.Fatalf("issue was completed: %+v", issue)
			}
			if len(st.MRDeliveryStatesMap([]domain.MRDeliveryKey{{Project: mr.Project, IID: mr.IID}})) != 0 {
				t.Fatal("unverified MR registered")
			}
		})
	}
}

func TestCodeupManualCompletionRecordsDeliveryDiagnostic(t *testing.T) {
	e, st, run, mr := newCodeupDeliveryEngine(t)
	run.Nodes["mr"].Status = "succeeded"
	run.Artifacts = []domain.Artifact{{Name: "mr-body", Content: mr.URL}}
	if err := st.PutRun(run); err != nil {
		t.Fatal(err)
	}
	e.finish(run.ID, "succeeded", "manually approved")
	stored, _ := st.RunState(run.ID)
	found := false
	for _, event := range stored.Events {
		if event.Type == "delivery.codeup.failed" && strings.Contains(event.Message, "人工通过") {
			found = true
		}
	}
	issue, _ := st.Issue("CU-04")
	if stored.Status != "succeeded" || !found || issue.Completed() || len(issue.DeliveryMRList()) != 0 {
		t.Fatalf("manual approval boundary lost: run=%s diagnostic=%v issue=%+v", stored.Status, found, issue)
	}
}

func TestCodeupMRGateReadsRunnerEvidenceWithoutLocalCheckout(t *testing.T) {
	for _, result := range []string{codeupGateTip + " " + codeupGateTip + " 1", "- " + codeupGateTip + " 1", "invalid"} {
		t.Run(result, func(t *testing.T) {
			e, _ := cvETerminalEngine(t, domain.RunnerTaskSuccess, result, "", nil)
			run := cvERunnerRun("codeup-runner", "runner-terminal")
			rc := codeupGateRepository()
			rc.WorkspaceDir = "only/on/the/runner"
			run.Repositories = []domain.RepositoryContext{rc}
			if err := e.repo.PutRun(run); err != nil {
				t.Fatal(err)
			}
			e.FindBranchMRsInto = func(domain.BranchMRQuery) ([]domain.DeliveryMR, error) {
				return []domain.DeliveryMR{codeupGateMR(rc, codeupGateTip, "opened")}, nil
			}
			err := e.verifyRunMRs(run, "", func(rc domain.RepositoryContext) (pushedWork, error) {
				command := bindExecutionTarget(codeupMRPendingCommand(rc), executionTarget{Scope: domain.ExecutionScopeRepositories, Repository: &rc})
				out, err := e.dispatchRunnerCommand(context.Background(), "runner-terminal", run.ID, "mr", "remote-workspace", command, nil)
				if err != nil {
					return pushedWork{}, err
				}
				return parseCodeupMRPending(out)
			})
			if (err == nil) != (strings.HasPrefix(result, codeupGateTip)) {
				t.Fatalf("runner proof=%q err=%v", result, err)
			}
			tasks := e.repo.RunnerTasks()
			if len(tasks) != 1 || !strings.Contains(tasks[0].Command, "only/on/the/runner") || tasks[0].Workspace != "remote-workspace" {
				t.Fatalf("wrong runner workspace: %+v", tasks)
			}
		})
	}
}

func TestCodeupMRIdentityKeepsHostingAdaptersAndRevokedInstanceEvidence(t *testing.T) {
	e, st, run, _ := newCodeupDeliveryEngine(t)
	user := domain.User{LoginName: "private-instance-user"}
	if err := st.PutUser(user); err != nil {
		t.Fatal(err)
	}
	user, _ = st.UserByLoginName(user.LoginName)
	run.ExecutionContext.ResponsibleUserID = user.ID
	credential := domain.GitHTTPCredentialSecret{GitHTTPCredential: domain.GitHTTPCredential{Name: "private", Platform: domain.GitPlatformCodeup, Host: "codeup.example.com:8443"}, Token: "fake-private-token"}
	if err := st.SaveGitHTTPCredential(user.ID, "", credential); err != nil {
		t.Fatal(err)
	}
	rc := run.Repositories[0]
	rc.CloneURL = "https://codeup.example.com:8443/team/repo.git"
	project, ok := e.codeupMRProject(run, rc)
	if !ok {
		t.Fatal("configured private instance not recognized")
	}
	declared := rc
	declared.GongfengProjectID = "gitlab:codeup.example.com:8443/team/repo"
	if _, ok := e.codeupMRProject(run, declared); ok {
		t.Fatal("Codeup stole declared GitLab/Gongfeng identity")
	}
	run.Repositories = []domain.RepositoryContext{rc}
	run.Nodes["mr"].CodeupMRVerification = &domain.CodeupMRVerification{Repositories: []domain.CodeupVerifiedRepository{{RepositoryID: rc.RepositoryID, Project: project}}}
	saved, _ := st.GitHTTPCredentials(user.ID)
	for _, cred := range saved {
		if cred.Host == credential.Host {
			if err := st.DeleteGitHTTPCredential(user.ID, cred.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got, ok := e.codeupMRProject(run, rc); !ok || got != project {
		t.Fatal("revoked instance fell back to generic delivery")
	}
	e.FindBranchMRsInto = nil
	run.Nodes["mr"].Status = "succeeded"
	if handled, err := e.completeCodeupRunDelivery(run, time.Now(), nil); !handled || err == nil {
		t.Fatal("revoked/missing evidence accepted")
	}
}

func TestCodeupMRIdentityRetainsSSHTransport(t *testing.T) {
	for _, clone := range []string{"git@codeup.aliyun.com:org/repo.git", "ssh://git@codeup.aliyun.com:2222/org/repo.git"} {
		rc := codeupGateRepository()
		rc.Provider, rc.CloneURL = "ssh", clone
		project, ok := (&Engine{}).codeupMRProject(domain.Run{}, rc)
		if !ok || project != "codeup:codeup.aliyun.com/org/repo" {
			t.Fatalf("SSH API identity=%s %v", project, ok)
		}
	}
}

func TestCodeupMRGateChoosesCurrentMRFromMultipleCandidates(t *testing.T) {
	t.Parallel()
	rc := codeupGateRepository()
	run := domain.Run{Repositories: []domain.RepositoryContext{rc}}
	current := codeupGateMR(rc, codeupGateTip, "opened")
	earlier := codeupGateMR(rc, codeupGateOld, "merged")
	earlier.IID, earlier.URL = 3, strings.TrimSuffix(earlier.URL, "7")+"3"
	other := current
	other.SourceBranch = "other-work"
	closed := current
	closed.IID, closed.URL, closed.State, closed.GongfengState = 4, strings.TrimSuffix(closed.URL, "7")+"4", "closed", "closed"
	e := &Engine{FindBranchMRsInto: func(domain.BranchMRQuery) ([]domain.DeliveryMR, error) {
		return []domain.DeliveryMR{earlier, other, closed, current}, nil
	}}
	evidence, err := e.verifyRunMRsWithEvidence(run, "", func(domain.RepositoryContext) (pushedWork, error) {
		return pushedWork{Tip: codeupGateTip, LocalTip: codeupGateTip, Ahead: 1}, nil
	})
	if err != nil || len(evidence) != 1 || evidence[0].MR.IID != current.IID || evidence[0].MR.SourceBranch != rc.WorkBranch {
		t.Fatalf("wrong MR selected: %+v %v", evidence, err)
	}
}
