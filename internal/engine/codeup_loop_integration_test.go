package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/codeup"
	"agentflow/internal/domain"
)

// Real smart-HTTPS Git + the node execution loop + the Codeup read adapter.
// Only the Codeup API is simulated. No model, real account or remote write is
// used. All Git writes go to this test's private bare repository.
func TestCodeupLOOPGateAndDeliveryWithRealGit(t *testing.T) {
	for _, scenario := range []string{"verified", "conditional-route", "no-mr", "permission-denied", "unpushed", "changed-after-gate", "dirty-after-gate", "no-work-then-change", "rotate-token-after-gate", "root-checkout", "uncommitted-before-gate", "api-branch-mismatch", "manual-no-mr"} {
		t.Run(scenario, func(t *testing.T) { runCodeupLOOPIntegration(t, scenario) })
	}
}

func runCodeupLOOPIntegration(t *testing.T, scenario string) {
	t.Setenv("GIT_CONFIG_COUNT", "0")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_PARAMETERS", "")
	t.Setenv("GIT_SSL_NO_VERIFY", "true") // this fixture's self-signed loopback TLS
	t.Setenv("NO_PROXY", "*")
	t.Setenv("no_proxy", "*")
	root := t.TempDir()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git unavailable")
	}
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(gitPath, append([]string{"-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
		cmd.Dir = dir
		raw, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git fixture: %v %s", err, raw)
		}
		return strings.TrimSpace(string(raw))
	}
	bare := filepath.Join(root, "org", "repo.git")
	git(root, "init", "-q", "--bare", "--initial-branch=main", bare)
	git(root, "--git-dir="+bare, "config", "http.receivepack", "true")
	seed := filepath.Join(root, "seed")
	git(root, "clone", "-q", bare, seed)
	git(seed, "commit", "--allow-empty", "-qm", "baseline")
	git(seed, "push", "-q", "origin", "main")
	successful := scenario == "conditional-route" || scenario == "verified" || scenario == "rotate-token-after-gate" || scenario == "root-checkout"
	var expectedGitToken atomic.Value
	expectedGitToken.Store("fake-loop-token")
	var rotated atomic.Bool
	var rotatedGitReads atomic.Int32
	backend := &cgi.Handler{Path: gitPath, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_COUNT=0"}, InheritEnv: []string{"PATH"}}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, token, ok := r.BasicAuth()
		if !ok || user != "fixture-user" || token != expectedGitToken.Load().(string) {
			w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
			w.WriteHeader(401)
			return
		}
		if rotated.Load() {
			rotatedGitReads.Add(1)
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	parsed, _ := url.Parse(server.URL)
	server.URL = "https://localhost:" + parsed.Port()
	parsed, _ = url.Parse(server.URL)
	e, st, _, _ := newCodeupDeliveryEngine(t)
	if err := st.PutUser(domain.User{LoginName: "loop-responsible"}); err != nil {
		t.Fatal(err)
	}
	user, _ := st.UserByLoginName("loop-responsible")
	if err := st.SaveGitHTTPCredential(user.ID, "", domain.GitHTTPCredentialSecret{GitHTTPCredential: domain.GitHTTPCredential{Name: "fixture", Platform: domain.GitPlatformCodeup, Host: parsed.Host, Username: "fixture-user"}, Token: "fake-loop-token"}); err != nil {
		t.Fatal(err)
	}
	rc := domain.RepositoryContext{RepositoryID: "https-loop", Name: "repo", Provider: "https", CloneURL: server.URL + "/org/repo.git", WorkspaceDir: "repo", DefaultBranch: "main", BaseBranch: "main", WorkBranch: "feature/cu04"}
	if scenario == "root-checkout" {
		rc.WorkspaceDir = ""
	}
	if err := st.PutRepository(domain.Repository{ID: rc.RepositoryID, ProjectID: "platform", Name: rc.Name, Provider: rc.Provider, CloneURL: rc.CloneURL, DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	putGateTestAgent(t, st, "codeup-mr", []domain.VerificationGate{{ID: "mr", Name: "MR", Mode: "mr", Required: true, OnFailure: "human"}})
	wf := domain.WorkflowDefinition{ID: "codeup-loop-integration", Name: "Codeup integration", SandboxProfileID: "test-native", Nodes: []domain.WorkflowNode{
		{ID: "implement", Name: "Implement", Type: "script", ScriptLanguage: "shell", ExecutionScope: domain.ExecutionScopeRepositories, Script: `git -c user.name=fixture -c user.email=fixture@example.invalid commit --allow-empty -m work && git push origin "HEAD:$AGENTFLOW_WORK_BRANCH"`, MaxAttempts: 1},
		{ID: "mr", Name: "MR", Type: "agent", AgentID: "codeup-mr", ExecutorID: "mock", MaxAttempts: 1},
	}, Edges: []domain.WorkflowEdge{{ID: "next", Source: "implement", Target: "mr", When: "success"}}}
	if scenario == "conditional-route" {
		role, _ := st.Agent("codeup-mr")
		role.Prompt += "\n[[mock:route=deliver]]"
		if err := st.PutAgent(role); err != nil {
			t.Fatal(err)
		}
		wf.Nodes = append(wf.Nodes, domain.WorkflowNode{ID: "deliver", Type: "script", Script: "echo delivered", MaxAttempts: 1}, domain.WorkflowNode{ID: "skip", Type: "script", Script: "exit 99", MaxAttempts: 1})
		wf.Edges = append(wf.Edges, domain.WorkflowEdge{ID: "deliver", Source: "mr", Target: "deliver", Condition: &domain.WorkflowCondition{Type: "route", Values: []string{"deliver"}}}, domain.WorkflowEdge{ID: "skip", Source: "mr", Target: "skip", Condition: &domain.WorkflowCondition{Type: "route", Values: []string{"skip"}}})
	}
	if scenario == "root-checkout" {
		wf.Nodes[0].Script += ` && mkdir -p .agentflow && printf '{}' > .agentflow/fixture-control.json`
	}
	if scenario == "unpushed" {
		wf.Nodes[0].Script = `git -c user.name=fixture -c user.email=fixture@example.invalid commit --allow-empty -m work`
	}
	if scenario == "uncommitted-before-gate" {
		wf.Nodes[0].Script = `printf uncommitted > source.txt`
	}
	lateChange := scenario == "changed-after-gate" || scenario == "dirty-after-gate" || scenario == "no-work-then-change"
	if lateChange {
		script := `git -c user.name=fixture -c user.email=fixture@example.invalid commit --allow-empty -m later-unpushed`
		if scenario == "dirty-after-gate" {
			script = `printf 'late source edit' > late-source.txt`
		}
		if scenario == "no-work-then-change" {
			wf.Nodes[0].Script = `printf 'no work yet'`
		}
		wf.Nodes = append(wf.Nodes, domain.WorkflowNode{ID: "later", Name: "Later", Type: "script", ScriptLanguage: "shell", ExecutionScope: domain.ExecutionScopeRepositories, Script: script, MaxAttempts: 1})
		wf.Edges = append(wf.Edges, domain.WorkflowEdge{ID: "after-mr", Source: "mr", Target: "later", When: "success"})
	}
	if err := st.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	// The controlled API client is supplied directly; separate tracker tests
	// verify responsible-user credential selection and the production egress client.
	var apiReads atomic.Int32
	api := &http.Client{Transport: codeupIntegrationTransport(func(r *http.Request) (*http.Response, error) {
		apiReads.Add(1)
		if r.Method != "GET" || r.Header.Get("x-yunxiao-token") != expectedGitToken.Load().(string) || r.URL.Host != parsed.Host {
			t.Errorf("unexpected API request identity/method")
		}
		if scenario == "permission-denied" {
			return &http.Response{StatusCode: 403, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("private error"))}, nil
		}
		head := codeupGateTip
		if successful || scenario == "changed-after-gate" || scenario == "dirty-after-gate" || scenario == "api-branch-mismatch" {
			head = git(root, "--git-dir="+bare, "rev-parse", "refs/heads/feature/cu04")
		}
		mr := codeup.MergeRequest{LocalID: 7, Title: "Delivery", SourceBranch: rc.WorkBranch, TargetBranch: "main", SourceProjectID: 21, TargetProjectID: 21, Status: "UNDER_REVIEW", DetailURL: server.URL + "/org/repo/change/7", WebURL: server.URL + "/org/repo"}
		var body any
		switch {
		case strings.Contains(r.URL.Path, "/branches/"):
			branchHead := head
			if scenario == "api-branch-mismatch" {
				branchHead = codeupGateOld
			}
			body = map[string]any{"name": rc.WorkBranch, "commit": map[string]any{"id": branchHead}}
		case strings.HasSuffix(r.URL.Path, "/diffs/patches"):
			body = []map[string]any{{"commitId": head, "relatedMergeItemType": "MERGE_SOURCE", "versionNo": 1}}
		case strings.HasSuffix(r.URL.Path, "/changeRequests/7"):
			body = mr
		case strings.HasSuffix(r.URL.Path, "/changeRequests"):
			body = []codeup.MergeRequest{mr}
			if scenario == "no-mr" || scenario == "unpushed" || scenario == "manual-no-mr" {
				body = []codeup.MergeRequest{}
			}
		default:
			body = map[string]any{"id": 21, "pathWithNamespace": "org/repo"}
		}
		raw, _ := json.Marshal(body)
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
	})}
	e.FindBranchMRsInto = func(q domain.BranchMRQuery) ([]domain.DeliveryMR, error) {
		if q.ResponsibleUserID != user.ID || q.GitToken != "" {
			return nil, fmt.Errorf("wrong LOOP identity")
		}
		credential, found := st.GitHTTPCredentialForHost(context.Background(), user.ID, parsed.Host)
		if !found {
			return nil, fmt.Errorf("fixture responsible credential missing")
		}
		list, err := codeup.BranchMRs(context.Background(), api, parsed.Host, "org/repo", credential.Token, q.SourceBranch, q.TargetBranch)
		if err == nil && scenario == "rotate-token-after-gate" && !rotated.Load() {
			if err := st.SaveGitHTTPCredential(user.ID, credential.ID, domain.GitHTTPCredentialSecret{GitHTTPCredential: credential.GitHTTPCredential, Token: "fake-rotated-loop-token"}); err != nil {
				return nil, err
			}
			expectedGitToken.Store("fake-rotated-loop-token")
			rotated.Store(true)
		}
		out := []domain.DeliveryMR{}
		for _, mr := range list {
			state, _ := codeup.MRStatus(mr.Status)
			out = append(out, domain.DeliveryMR{Project: q.RemoteProject, IID: mr.LocalID, URL: mr.WebURL, SourceBranch: mr.SourceBranch, TargetBranch: mr.TargetBranch, HeadSHA: mr.SourceHeadSHA, SourceBranchHeadSHA: mr.SourceBranchHeadSHA, State: state, GongfengState: state})
		}
		return out, err
	}
	started, err := e.StartWithRepositoriesContext(wf.ID, "fixture", []domain.RepositoryContext{rc}, domain.TelemetryContext{ProjectID: "platform", IssueID: "CU-04", ResponsibleUserID: user.ID})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(45 * time.Second)
	var run domain.Run
	for time.Now().Before(deadline) {
		run, _ = st.Run(started.ID)
		if run.Status == "waiting" && scenario == "manual-no-mr" {
			if err := e.Approve(run.ID, "mr", "fixture approval without remote MR"); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if run.Status == "failed" || run.Status == "waiting" {
			break
		}
		if run.Status == "succeeded" {
			issue, _ := st.Issue("CU-04")
			if len(issue.DeliveryMRList()) == 1 {
				break
			}
			deliveryFailed := false
			for _, event := range run.Events {
				if event.Type == "delivery.codeup.failed" {
					deliveryFailed = true
				}
			}
			if deliveryFailed {
				break
			}

		}
		time.Sleep(25 * time.Millisecond)
	}
	if lateChange || scenario == "manual-no-mr" {
		issue, _ := st.Issue("CU-04")
		failed := false
		for _, event := range run.Events {
			if event.Type == "delivery.codeup.failed" {
				failed = true
			}
		}
		if run.Status != "succeeded" || issue.Completed() || len(issue.DeliveryMRList()) != 0 || !failed {
			t.Fatalf("unverified completion accepted: scenario=%s status=%s completed=%v MRs=%d diagnostic=%v", scenario, run.Status, issue.Completed(), len(issue.DeliveryMRList()), failed)
		}
		if scenario == "manual-no-mr" {
			if check := run.Nodes["mr"].CodeupMRVerification; check == nil || check.Passed {
				t.Fatal("manual approval generated verified MR evidence")
			}
			for _, event := range run.Telemetry {
				if event.Name == "gate.mr.passed" {
					t.Fatal("manual approval emitted remote verification success")
				}
			}
			if err := st.ReconcileCompletedDeliveries(); err != nil {
				t.Fatal(err)
			}
			issue, _ = st.Issue("CU-04")
			if issue.Completed() {
				t.Fatal("background reconciliation bypassed manual completion boundary")
			}
		}
		return
	}
	if !successful {
		issue, _ := st.Issue("CU-04")
		check := run.Nodes["mr"].CodeupMRVerification
		if run.Status != "waiting" || check == nil || check.Passed || issue.Completed() || len(issue.DeliveryMRList()) != 0 {
			t.Fatalf("failed gate leaked success: scenario=%s status=%s check=%+v issue=%+v nodes=%+v", scenario, run.Status, check, issue, run.Nodes)
		}
		return
	}
	if run.Status != "succeeded" {
		t.Fatalf("LOOP status=%s nodes=%+v events=%+v", run.Status, run.Nodes, run.Events)
	}
	issue, _ := st.Issue("CU-04")
	if len(issue.DeliveryMRList()) != 1 || issue.DeliveryMRList()[0].SourceBranch != rc.WorkBranch {
		t.Fatalf("LOOP delivery missing: %+v", issue)
	}
	if scenario == "conditional-route" {
		nr := run.Nodes["mr"]
		if nr.RouteDecision == nil || !routeEdgeSelected(nr.RouteDecision, wf.Edges[1], 1) || nr.CodeupMRVerification == nil || !nr.CodeupMRVerification.Passed || run.Nodes["deliver"].Status != "succeeded" || run.Nodes["skip"].Status != "skipped" || run.Nodes["skip"].SkipReason == "" || run.Nodes["skip"].Attempt != 0 {
			t.Fatalf("routing overwrote Codeup evidence or executed skipped branch: %+v", run.Nodes)
		}
	}
	if scenario == "rotate-token-after-gate" && rotatedGitReads.Load() == 0 {
		t.Fatal("completion never read Git with the refreshed credential")
	}
	if apiReads.Load() < 8 || run.Nodes["mr"].CodeupMRVerification == nil || !run.Nodes["mr"].CodeupMRVerification.Passed {
		t.Fatal("gate/settlement did not run real read adapter")
	}
}

type codeupIntegrationTransport func(*http.Request) (*http.Response, error)

func (f codeupIntegrationTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
