package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/codeup"
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/gitegress"
	"agentflow/internal/gitwork"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type codeupMRTransport func(*http.Request) (*http.Response, error)

func (f codeupMRTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func codeupWorkspaceFixture(t *testing.T) (*agentToolGateway, *AgentToolSession, *repo.Store, map[string]any, *int, *string) {
	t.Helper()
	h, s, st := conversationIssueFixture(t)
	en := engine.New(st, runtime.NewManager(t.TempDir()))
	h.deps.engine = en
	s.RuntimeMode, s.workspaceRunID = domain.AssistantModeWorkspace, "ws-1"
	s.ExecMode = assistantExecModeForApproval(AssistantApprovalAuto)
	s.ExpiresAt = time.Now().Add(time.Minute)
	const path = "0123456789abcdef01234567/team/repo"
	if err := st.PutRepository(domain.Repository{ID: "repo-web", ProjectID: "p", Name: "web", CloneURL: "https://codeup.aliyun.com/" + path + ".git", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(en.RunWorkspace("ws-1"), "web")
	if err := os.MkdirAll(checkout, 0700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"commit", "-q", "--allow-empty", "-m", "fix"}, {"remote", "add", "origin", "git@codeup.aliyun.com:" + path + ".git"}} {
		if out, err := exec.Command("git", append([]string{"-C", checkout, "-c", "user.name=test", "-c", "user.email=test@example.com"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	headBytes, err := exec.Command("git", "-C", checkout, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	head := strings.TrimSpace(string(headBytes))
	if err := st.DB.Table("runs").Where("id = ?", "ws-1").Update("created_at", time.Now().Add(-time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.SaveGitHTTPCredential(s.UserID, "", domain.GitHTTPCredentialSecret{GitHTTPCredential: domain.GitHTTPCredential{Name: "Codeup", Platform: domain.GitPlatformCodeup, Host: "codeup.aliyun.com", Username: "clone-user"}, Token: "speaker-test-token"}); err != nil {
		t.Fatal(err)
	}
	posts, failure := new(int), new(string)
	client := func(lookup gitegress.HTTPSHostLookup) *http.Client {
		if lookup == nil {
			t.Fatal("controlled egress lookup missing")
		}
		return &http.Client{Transport: codeupMRTransport(func(req *http.Request) (*http.Response, error) {
			if req.Header.Get("x-yunxiao-token") != "speaker-test-token" || req.URL.Host != "openapi-rdc.aliyuncs.com" {
				t.Error("incorrect speaker or API host")
			}
			mr := codeup.MergeRequest{LocalID: 7, Title: "Codeup 修复", Description: "回归说明", WebURL: "https://codeup.aliyun.com/" + path, DetailURL: "https://codeup.aliyun.com/" + path + "/change/7", SourceBranch: "feature/fix", TargetBranch: "main", SourceProjectID: 21, TargetProjectID: 21, Status: "TO_BE_MERGED", CreatedAt: time.Now().UTC()}
			mr.Author.UserID = "speaker-codeup"
			switch *failure {
			case "author":
				mr.Author.UserID = "someone-else"
			case "old":
				mr.CreatedAt = time.Now().Add(-48 * time.Hour)
			case "foreignRepo":
				mr.TargetProjectID = 22
			case "foreignURL":
				mr.DetailURL = "https://other.example.org/o/r/change/7"
			case "closed":
				mr.Status = "CLOSED"
			case "missingTime":
				mr.CreatedAt = time.Time{}
			}
			raw, _ := json.Marshal(mr)
			body, status := string(raw), 200
			switch {
			case *failure == "403":
				status, body = 403, "speaker-test-token"
			case req.Method == "GET" && strings.HasSuffix(req.URL.Path, "/platform/user"):
				body = `{"id":"speaker-codeup"}`
				if *failure == "discovery403" {
					status, body = 403, "speaker-test-token"
				}
			case req.Method == "GET" && strings.Contains(req.URL.Path, "/branches/"):
				sha := head
				if *failure == "head" {
					sha = strings.Repeat("0", 40)
				}
				raw, _ := json.Marshal(map[string]any{"name": "feature/fix", "commit": map[string]string{"id": sha}})
				body = string(raw)
			case req.Method == "GET" && strings.HasSuffix(req.URL.Path, "/changeRequests/7"):
				if *failure == "existing404" {
					status, body = 404, "speaker-test-token"
				}
			case req.Method == "GET" && strings.Contains(req.URL.Path, "/repositories/"):
				body = `{"id":21,"pathWithNamespace":"` + path + `"}`
			case req.Method == "GET":
				body = "[]"
				if *posts > 0 || (*failure != "" && *failure != "url") {
					body = "[" + string(raw) + "]"
				}
			case req.Method == "POST":
				*posts++
				if *failure == "url" {
					body = `{"localId":7}`
				}
			default:
				t.Fatalf("unexpected API method %s", req.Method)
			}
			headers := make(http.Header)
			headers.Set("x-page", "1")
			headers.Set("x-next-page", "1")
			headers.Set("x-total-pages", "1")
			headers.Set("x-per-page", "100")
			return &http.Response{StatusCode: status, Header: headers, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}
	}
	oldCodeup, oldGit := codeupMRClient, gitHostClient
	codeupMRClient, gitHostClient = client, client
	t.Cleanup(func() { codeupMRClient, gitHostClient = oldCodeup, oldGit })
	run, _ := st.RunState("ws-1")
	run.Repositories = nil
	run.Repository = domain.RepositoryContext{}
	if err := st.PutRun(run); err != nil {
		t.Fatal(err)
	}
	return h, s, st, map[string]any{"action": "create", "repositoryId": "repo-web", "sourceBranch": "feature/fix", "targetBranch": "main", "title": "Codeup 修复", "description": "回归说明"}, posts, failure
}

func callCodeupTest(t *testing.T, h *agentToolGateway, s *AgentToolSession, args map[string]any) (string, error) {
	t.Helper()
	tool, ok := lookupAgentTool(h.buildCatalog(context.Background(), s), workspaceCodeupMRToolName)
	if !ok {
		t.Fatal("Codeup tool missing")
	}
	return h.dispatch(context.Background(), s, tool, args)
}

func assertNoCodeupDelivery(t *testing.T, st *repo.Store) {
	t.Helper()
	run, _ := st.RunState("ws-1")
	if run.ExecutionContext.IssueID != "" {
		t.Fatal("tool wrote a requirement")
	}
	var count int64
	st.DB.Table("mr_delivery_states").Count(&count)
	if count != 0 {
		t.Fatal("tool wrote delivery rows")
	}
}

func TestCodeupWorkspaceCreatesThenTurnEndRegisters(t *testing.T) {
	h, s, st, args, posts, _ := codeupWorkspaceFixture(t)
	if err := st.PutUser(domain.User{LoginName: "chat-owner"}); err != nil {
		t.Fatal(err)
	}
	owner, _ := st.UserByLoginName("chat-owner")
	s.ChatOwnerID = owner.ID
	run, _ := st.RunState("ws-1")
	run.ExecutionContext.ResponsibleUserID = owner.ID
	if err := st.PutRun(run); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		out, err := callCodeupTest(t, h, s, args)
		if err != nil || !strings.Contains(out, "/change/7") || strings.Contains(out, "registered") || strings.Contains(out, "speaker-test-token") {
			t.Fatalf("%s %v", out, err)
		}
	}
	assertNoCodeupDelivery(t, st)
	ah := &assistantHandlers{deps: h.deps}
	note := ah.registerTurnDeliveries(t.Context(), s)
	if !strings.Contains(note, "自动登记") || strings.Contains(note, "合入后需求自动完成") {
		t.Fatalf("%s", note)
	}
	run, _ = st.RunState("ws-1")
	issue, _ := st.Issue(run.ExecutionContext.IssueID)
	mrs := issue.DeliveryMRList()
	if len(mrs) != 1 || mrs[0].RepositoryID != "repo-web" || mrs[0].TargetBranch != "main" || mrs[0].SourceBranch != "feature/fix" || issue.Status != "in_review" {
		t.Fatalf("%+v", issue)
	}
	key := domain.MRDeliveryKey{Project: "codeup:codeup.aliyun.com/0123456789abcdef01234567/team/repo", IID: 7}
	row := st.MRDeliveryStatesMap([]domain.MRDeliveryKey{key})[key]
	if row.RegisteredBy != s.UserID || row.IssueID != issue.ID || row.State != "opened" || *posts != 1 {
		t.Fatalf("row=%+v posts=%d", row, *posts)
	}
	if note := ah.registerTurnDeliveries(t.Context(), s); note != "" {
		t.Fatalf("duplicate %s", note)
	}
}

func TestCodeupWorkspaceQueryNeverCreatesOrRegisters(t *testing.T) {
	for _, action := range []string{"get", "find"} {
		for _, mode := range []string{"confirm", "readonly"} {
			t.Run(action+mode, func(t *testing.T) {
				h, s, st, _, posts, failure := codeupWorkspaceFixture(t)
				*failure = "existing"
				s.ExecMode = assistantExecModeForApproval(AssistantApprovalConfirm)
				if mode == "readonly" {
					s.ExecMode = assistantReadOnlyExecMode()
				}
				s.approvalReviewer = func(context.Context, string, string, map[string]any) assistantApprovalReview {
					t.Fatal("query asked for write approval")
					return assistantApprovalReview{}
				}
				args := map[string]any{"action": action, "repositoryId": "repo-web"}
				if action == "get" {
					args["mrIid"] = json.Number("7")
				} else {
					args["sourceBranch"], args["targetBranch"] = "feature/fix", "main"
				}
				out, err := callCodeupTest(t, h, s, args)
				if err != nil || !strings.Contains(out, `"found":true`) || *posts != 0 {
					t.Fatalf("%s %v posts=%d", out, err, *posts)
				}
				assertNoCodeupDelivery(t, st)
				if mode == "readonly" {
					if note := (&assistantHandlers{deps: h.deps}).registerTurnDeliveries(t.Context(), s); note != "" {
						t.Fatalf("readonly registered: %s", note)
					}
					assertNoCodeupDelivery(t, st)
				}
			})
		}
	}
	h, s, st, _, posts, _ := codeupWorkspaceFixture(t)
	out, err := callCodeupTest(t, h, s, map[string]any{"action": "find", "repositoryId": "repo-web", "sourceBranch": "feature/fix", "targetBranch": "main"})
	if err != nil || !strings.Contains(out, `"found":false`) || *posts != 0 {
		t.Fatalf("absent query created: %s %v", out, err)
	}
	assertNoCodeupDelivery(t, st)
}

func TestCodeupWorkspaceQueryValidation(t *testing.T) {
	for _, args := range []map[string]any{
		{"repositoryId": "repo-web"}, {"action": "register", "repositoryId": "repo-web"},
		{"action": "get", "repositoryId": "repo-web", "mrIid": 7, "title": "must not create"},
		{"action": "find", "repositoryId": "repo-web", "sourceBranch": "main", "targetBranch": "main"},
		{"action": "create", "repositoryId": "repo-web", "mrIid": 7},
	} {
		h, s, st, _, posts, _ := codeupWorkspaceFixture(t)
		if out, err := callCodeupTest(t, h, s, args); err == nil || out != "" || *posts != 0 {
			t.Fatalf("invalid action accepted %v %s %v", args, out, err)
		}
		assertNoCodeupDelivery(t, st)
	}
	for _, iid := range []any{nil, 0, -1, 1.5, "7", true, json.Number("1.0")} {
		h, s, st, _, posts, _ := codeupWorkspaceFixture(t)
		if out, err := callCodeupTest(t, h, s, map[string]any{"action": "get", "repositoryId": "repo-web", "mrIid": iid}); err == nil || out != "" || *posts != 0 {
			t.Fatalf("bad iid %v %s %v", iid, out, err)
		}
		assertNoCodeupDelivery(t, st)
	}
}

func TestCodeupWorkspaceFailureDoesNotRegister(t *testing.T) {
	for _, failure := range []string{"403", "url", "credential", "project", "readonly", "platform", "run"} {
		t.Run(failure, func(t *testing.T) {
			h, s, st, args, posts, fail := codeupWorkspaceFixture(t)
			*fail = failure
			switch failure {
			case "credential":
				s.UserID += 100
				s.User.ID = s.UserID
			case "project":
				s.ProjectID = "other"
			case "readonly":
				s.ExecMode.ReadOnly = true
			case "platform":
				s.RuntimeMode = domain.AssistantModePlatform
			case "run":
				s.RunID = "sop-1"
			}
			run, _ := st.RunState("ws-1")
			out, err := h.callWorkspaceCodeupMR(t.Context(), s, run, args)
			if err == nil || out != "" || strings.Contains(err.Error(), "speaker-test-token") {
				t.Fatalf("%s %v", out, err)
			}
			assertNoCodeupDelivery(t, st)
			if failure != "url" && *posts != 0 {
				t.Fatal("unexpected Codeup write")
			}
		})
	}
}

func TestCodeupTurnEndDeliveryEvidence(t *testing.T) {
	for _, reason := range []string{"existing", "author", "old", "head", "foreignRepo", "foreignURL", "closed", "missingTime", "discovery403"} {
		t.Run(reason, func(t *testing.T) {
			h, s, st, _, posts, failure := codeupWorkspaceFixture(t)
			*failure = reason
			// A normal Git credential request also enables discovery; no Codeup tool
			// result, model-provided URL or extra registration call is required.
			s.rememberGitCredential("codeup.aliyun.com", domain.GitPlatformCodeup, "clone-user", "speaker-test-token")
			note := (&assistantHandlers{deps: h.deps}).registerTurnDeliveries(t.Context(), s)
			if *posts != 0 {
				t.Fatal("discovery wrote Codeup")
			}
			if reason == "existing" {
				if !strings.Contains(note, "自动登记") {
					t.Fatalf("not registered: %s", note)
				}
			} else {
				assertNoCodeupDelivery(t, st)
				if reason == "discovery403" && !strings.Contains(note, "核验失败") {
					t.Fatalf("hidden failure %s", note)
				}
			}
		})
	}
}

func TestCodeupWorkspaceNoCheckoutDoesNotRegister(t *testing.T) {
	h, s, st, args, posts, _ := codeupWorkspaceFixture(t)
	checkout := filepath.Join(h.engine.RunWorkspace("ws-1"), "web")
	if err := os.RemoveAll(checkout); err != nil {
		t.Fatal(err)
	}
	if _, err := callCodeupTest(t, h, s, args); err != nil || *posts != 1 {
		t.Fatalf("creation incorrectly requires delivery checkout: %v", err)
	}
	if note := (&assistantHandlers{deps: h.deps}).registerTurnDeliveries(t.Context(), s); note != "" {
		t.Fatalf("%s", note)
	}
	assertNoCodeupDelivery(t, st)
}

func TestCodeupTurnEndRepairsPartialRegistration(t *testing.T) {
	h, s, st, args, posts, _ := codeupWorkspaceFixture(t)
	if _, err := callCodeupTest(t, h, s, args); err != nil {
		t.Fatal(err)
	}
	if err := st.DB.Callback().Create().Before("gorm:create").Register("fail-codeup-issue", func(db *gorm.DB) {
		if db.Statement.Table == "issues" {
			db.AddError(errors.New("test storage failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	ah := &assistantHandlers{deps: h.deps}
	if note := ah.registerTurnDeliveries(t.Context(), s); !strings.Contains(note, "未完成") {
		t.Fatalf("hidden failure: %s", note)
	}
	st.DB.Callback().Create().Remove("fail-codeup-issue")
	// Retry uses only a query; it neither requests create approval nor posts.
	if _, err := callCodeupTest(t, h, s, map[string]any{"action": "get", "repositoryId": "repo-web", "mrIid": 7}); err != nil {
		t.Fatal(err)
	}
	if note := ah.registerTurnDeliveries(t.Context(), s); !strings.Contains(note, "自动登记") {
		t.Fatalf("retry %s", note)
	}
	run, _ := st.RunState("ws-1")
	issueID := run.ExecutionContext.IssueID
	if _, err := st.PatchIssue(issueID, func(i *domain.Issue) error { i.SetDeliveryMRs(nil); return nil }); err != nil {
		t.Fatal(err)
	}
	if note := ah.registerTurnDeliveries(t.Context(), s); !strings.Contains(note, "自动登记") {
		t.Fatalf("partial row not repaired %s", note)
	}
	issue, _ := st.Issue(issueID)
	if len(issue.DeliveryMRList()) != 1 || *posts != 1 {
		t.Fatalf("duplicate or lost registration %+v posts=%d", issue, *posts)
	}
}

func TestCodeupTurnEndReusesConversationRequirement(t *testing.T) {
	h, s, st, args, _, _ := codeupWorkspaceFixture(t)
	if err := st.PutIssue(domain.Issue{ID: "existing", ProjectID: s.ProjectID, Title: "已有需求", Status: "in_progress"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LinkAssistantSessionIssue(s.ChatOwnerID, s.ChatSessionID, "existing"); err != nil {
		t.Fatal(err)
	}
	if _, err := callCodeupTest(t, h, s, args); err != nil {
		t.Fatal(err)
	}
	(&assistantHandlers{deps: h.deps}).registerTurnDeliveries(t.Context(), s)
	run, _ := st.RunState("ws-1")
	issue, _ := st.Issue("existing")
	if run.ExecutionContext.IssueID != "existing" || len(issue.DeliveryMRList()) != 1 {
		t.Fatalf("%+v", issue)
	}
}

func TestCodeupWorkspaceApproval(t *testing.T) {
	for _, decision := range []string{"allow", "deny", "cancel"} {
		t.Run(decision, func(t *testing.T) {
			h, s, st, args, posts, _ := codeupWorkspaceFixture(t)
			s.ExecMode = assistantExecModeForApproval(AssistantApprovalConfirm)
			g := domain.AssistantGeneration{ID: "codeup-turn", SessionID: s.ChatSessionID, UserID: s.ChatOwnerID, ActorID: s.UserID, ProjectID: s.ProjectID, Status: "running"}
			if err := st.BeginAssistantGeneration(g); err != nil {
				t.Fatal(err)
			}
			s.ctx = context.WithValue(context.Background(), assistantControlScopeKey{}, assistantControlScope{GenerationID: g.ID})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				run, _ := st.RunState("ws-1")
				_, err := h.callWorkspaceCodeupMR(ctx, s, run, args)
				done <- err
			}()
			items := waitForMCPApprovalCount(t, st, s, 1)
			if *posts != 0 || items[0].ActorID != s.UserID || strings.Contains(string(items[0].Input), "speaker-test-token") {
				t.Fatal("approval bypass or unsafe card")
			}
			if decision == "cancel" {
				cancel()
			} else if err := st.DecideNativeApproval(s.ChatOwnerID, s.UserID, s.ChatSessionID, items[0].ID, decision); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if (err == nil) != (decision == "allow") {
					t.Fatalf("decision=%s err=%v", decision, err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("approval did not finish")
			}
			if decision != "allow" && *posts != 0 {
				t.Fatal("unapproved write")
			}
		})
	}
}

func TestCodeupWorkspaceAssistedReview(t *testing.T) {
	for _, outcome := range []string{"allow", "deny", "unavailable"} {
		t.Run(outcome, func(t *testing.T) {
			h, s, _, args, posts, _ := codeupWorkspaceFixture(t)
			s.ExecMode = assistantExecModeForApproval(AssistantApprovalAssisted)
			s.approvalReviewer = func(ctx context.Context, tool, description string, args map[string]any) assistantApprovalReview {
				if args["repository"] != "https://codeup.aliyun.com/0123456789abcdef01234567/team/repo" || args["apiBase"] != "https://openapi-rdc.aliyuncs.com/oapi/v1/codeup/organizations/0123456789abcdef01234567" || args["sourceBranch"] != "feature/fix" || args["action"] != "create" || strings.Contains(description, "登记") {
					t.Errorf("review lacks concrete destination: %+v", args)
				}
				return assistantApprovalReview{Outcome: outcome, RiskLevel: "medium", Rationale: "test verdict"}
			}
			_, err := callCodeupTest(t, h, s, args)
			if (err == nil) != (outcome == "allow") || (outcome != "allow" && *posts != 0) {
				t.Fatalf("review bypass: %v posts=%d", err, *posts)
			}
		})
	}
}

// Keep catalog exposure restricted to ordinary project workspace chats.
func TestCodeupWorkspaceCatalogScope(t *testing.T) {
	_, s, _, _, _, _ := codeupWorkspaceFixture(t)
	for _, scope := range []string{"project", "personal", "loop"} {
		s.ProjectID = "p"
		s.RunID = ""
		if scope == "personal" {
			s.ProjectID = ""
		}
		if scope == "loop" {
			s.RunID = "sop-1"
		}
		_, ok := lookupAgentTool(workspaceIntegrationCatalog(s), workspaceCodeupMRToolName)
		if ok != (scope == "project") {
			t.Fatalf("scope=%s exposed=%v", scope, ok)
		}
	}
}

func TestCodeupWorkspaceMCPGateway(t *testing.T) {
	for _, scenario := range []struct {
		name, failure string
		existingOnly  bool
	}{{"create", "", false}, {"create403", "403", false}, {"existing", "", true}, {"existing404", "existing404", true}} {
		t.Run(scenario.name, func(t *testing.T) {
			failure := scenario.failure
			h, s, st, args, posts, fail := codeupWorkspaceFixture(t)
			*fail = failure
			if scenario.existingOnly {
				args = map[string]any{"action": "get", "repositoryId": "repo-web", "mrIid": 7}
			}
			if err := agentToolSessions.create(s); err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			router := gin.New()
			router.POST("/mcp/:token", h.ServeHTTP)
			server := httptest.NewServer(router)
			defer server.Close()
			params, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": workspaceCodeupMRToolName, "arguments": args}})
			req, _ := http.NewRequestWithContext(t.Context(), "POST", server.URL+"/mcp/"+s.Token, strings.NewReader(string(params)))
			req.Header.Set("Accept", "application/json, text/event-stream")
			response, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatal(err)
			}
			payload := string(body)
			if strings.Contains(response.Header.Get("Content-Type"), "text/event-stream") {
				_, payload, _ = strings.Cut(payload, "data: ")
			}
			var rpc struct {
				Error  any `json:"error"`
				Result struct {
					IsError bool `json:"isError"`
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"result"`
			}
			if json.Unmarshal([]byte(payload), &rpc) != nil || rpc.Error != nil || len(rpc.Result.Content) != 1 || strings.Contains(string(body), "speaker-test-token") {
				t.Fatalf("invalid gateway response: %s", body)
			}
			text := rpc.Result.Content[0].Text
			if rpc.Result.IsError != (failure != "") {
				t.Fatalf("incorrect success result: %s", text)
			}
			run, _ := st.RunState("ws-1")
			if failure == "" {
				if !strings.Contains(text, `"found":true`) || strings.Contains(text, "registered") || run.ExecutionContext.IssueID != "" {
					t.Fatalf("gateway result has an unexpected delivery side effect: %s", text)
				}
			} else if !strings.Contains(text, "HTTP "+strings.TrimPrefix(failure, "existing")) || run.ExecutionContext.IssueID != "" {
				t.Fatalf("gateway failure registered: %s", text)
			}
			if scenario.existingOnly && *posts != 0 {
				t.Fatal("existing-ID gateway request created an MR")
			}
		})
	}
}

func TestCodeupTurnEndFillsLegacySourceWithoutChangingRunSnapshot(t *testing.T) {
	h, s, st, args, posts, _ := codeupWorkspaceFixture(t)
	if _, err := callCodeupTest(t, h, s, args); err != nil {
		t.Fatal(err)
	}
	ah := &assistantHandlers{deps: h.deps}
	ah.registerTurnDeliveries(t.Context(), s)
	run, _ := st.RunState("ws-1")
	issueID := run.ExecutionContext.IssueID
	if _, err := st.PatchIssue(issueID, func(i *domain.Issue) error {
		list := i.DeliveryMRList()
		list[0].SourceBranch = ""
		i.SetDeliveryMRs(list)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := callCodeupTest(t, h, s, map[string]any{"action": "get", "repositoryId": "repo-web", "mrIid": 7}); err != nil {
		t.Fatal(err)
	}
	if note := ah.registerTurnDeliveries(t.Context(), s); !strings.Contains(note, "自动登记") {
		t.Fatalf("missing backfill: %s", note)
	}
	issue, _ := st.Issue(issueID)
	list := issue.DeliveryMRList()
	if len(list) != 1 || list[0].SourceBranch != "feature/fix" || *posts != 1 {
		t.Fatalf("lost source or duplicated delivery: %+v posts=%d", list, *posts)
	}
	run, _ = st.RunState("ws-1")
	if len(run.Repositories) != 0 || run.Repository.Name != "" || len(issue.RepositoryBranches) != 0 {
		t.Fatal("source display changed execution branch selection or run snapshot")
	}
	if note := ah.registerTurnDeliveries(t.Context(), s); note != "" {
		t.Fatalf("complete metadata repeatedly backfilled: %s", note)
	}
}

func TestCodeupSourceBackfillPreservesRecordedHistory(t *testing.T) {
	list := []domain.DeliveryMR{{URL: "https://codeup.aliyun.com/o/r/change/1", SourceBranch: "original"}, {URL: "https://github.com/o/r/pull/1"}}
	fillCodeupDeliverySource(list, domain.DeliveryMR{Project: "codeup:codeup.aliyun.com/o/r", URL: list[0].URL, SourceBranch: "different"})
	fillCodeupDeliverySource(list, domain.DeliveryMR{Project: "github:o/r", URL: list[1].URL, SourceBranch: "unrequested"})
	if list[0].SourceBranch != "original" || list[1].SourceBranch != "" {
		t.Fatal("backfill overwrote history or changed another provider")
	}
}

func TestCodeupTurnEndDoesNotUseAnotherRepositoryHead(t *testing.T) {
	h, s, st, _, posts, failure := codeupWorkspaceFixture(t)
	*failure = "existing"
	headBytes, err := exec.Command("git", "-C", filepath.Join(h.engine.RunWorkspace("ws-1"), "web"), "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	const host = "codeup.aliyun.com"
	const path = "0123456789abcdef01234567/team/repo"
	head := strings.TrimSpace(string(headBytes))
	checkouts := []gitwork.Checkout{
		{Remotes: []string{"https://" + host + "/" + path + ".git"}, Heads: []string{strings.Repeat("0", 40)}},
		{Remotes: []string{"git@" + host + ":0123456789abcdef01234567/team/other.git"}, Heads: []string{head}},
		{Remotes: []string{"https://github.com/team/repo.git"}, Heads: []string{head}},
	}
	scoped := codeupCheckoutHeads(checkouts, host)
	if scoped[path][head] || !scoped["0123456789abcdef01234567/team/other"][head] {
		t.Fatal("heads crossed repository scope")
	}
	cred, ok := st.GitHTTPCredentialForHost(t.Context(), s.UserID, host)
	if !ok {
		t.Fatal("fixture credential missing")
	}
	pulls, err := (&assistantHandlers{deps: h.deps}).workspaceCodeupMRs(t.Context(), gitHostClient(st.PlatformGitHTTPSAddresses), s, cred, []string{path}, scoped, time.Now().Add(-time.Hour))
	if err != nil || len(pulls) != 0 || *posts != 0 {
		t.Fatalf("foreign checkout became delivery: pulls=%v err=%v posts=%d", pulls, err, *posts)
	}
	// The same remote may have multiple local checkouts. Their heads combine
	// without borrowing commits from other remotes.
	checkouts = append(checkouts, gitwork.Checkout{Remotes: []string{"https://" + host + "/" + path + ".git"}, Heads: []string{head}})
	pulls, err = (&assistantHandlers{deps: h.deps}).workspaceCodeupMRs(t.Context(), gitHostClient(st.PlatformGitHTTPSAddresses), s, cred, []string{path}, codeupCheckoutHeads(checkouts, host), time.Now().Add(-time.Hour))
	if err != nil || len(pulls) != 1 || *posts != 0 {
		t.Fatalf("same-repository evidence lost: pulls=%v err=%v", pulls, err)
	}
}
