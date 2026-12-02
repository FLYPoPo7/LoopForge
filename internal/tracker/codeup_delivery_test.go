package tracker

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"agentflow/internal/codeup"
	"agentflow/internal/domain"
	"agentflow/internal/gitegress"
	"agentflow/internal/repo"
	"gorm.io/gorm"
)

const pollCodeupPath = "0123456789abcdef01234567/team/repo"

type codeupPollTransport func(*http.Request) (*http.Response, error)

func (f codeupPollTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type codeupPollFixture struct {
	service  *Service
	store    *repo.Store
	row      domain.MRDeliveryState
	mr       codeup.MergeRequest
	requests int
	failure  string
}

func newCodeupPollFixture(t *testing.T) *codeupPollFixture {
	t.Helper()
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	for _, login := range []string{"registering-user", "project-owner"} {
		if err := st.PutUser(domain.User{LoginName: login}); err != nil {
			t.Fatal(err)
		}
		user, _ := st.UserByLoginName(login)
		if err := st.SaveGitHTTPCredential(user.ID, "", domain.GitHTTPCredentialSecret{
			GitHTTPCredential: domain.GitHTTPCredential{Name: login, Platform: domain.GitPlatformCodeup, Host: "codeup.aliyun.com"}, Token: login + "-token",
		}); err != nil {
			t.Fatal(err)
		}
	}
	user, _ := st.UserByLoginName("registering-user")
	project := domain.MRProjectCodeup + "codeup.aliyun.com/" + pollCodeupPath
	link := "https://codeup.aliyun.com/" + pollCodeupPath + "/change/7"
	// Custom default branch makes accidental main/master fallback observable.
	if err := st.PutRepository(domain.Repository{ID: "codeup-repo", ProjectID: "platform", Name: "repo", Provider: "https", CloneURL: "https://codeup.aliyun.com/" + pollCodeupPath + ".git", DefaultBranch: "release", IntegrateBranch: "integration"}); err != nil {
		t.Fatal(err)
	}
	issue := domain.Issue{ID: "CU-3", ProjectID: "platform", Status: "in_review", RepositoryID: "codeup-repo"}
	issue.SetDeliveryMRs([]domain.DeliveryMR{{Project: project, IID: 7, URL: link, State: "opened", TargetBranch: "release", SourceBranch: "feature/work", RepositoryID: "codeup-repo"}})
	if err := st.PutIssue(issue); err != nil {
		t.Fatal(err)
	}
	if err := st.EnsureMRDeliveryState(project, 7, link, issue.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.SetMRDeliveryRegisteredBy(project, 7, user.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateMRDeliveryState(project, 7, "opened", "release", time.Time{}, time.Now().Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	f := &codeupPollFixture{store: st, service: NewService(), row: domain.MRDeliveryState{MRProject: project, MRIID: 7, MRURL: link, RegisteredBy: user.ID, IssueID: issue.ID}, mr: codeup.MergeRequest{LocalID: 7, Title: "Delivery", SourceBranch: "feature/work", TargetBranch: "release", SourceProjectID: 21, TargetProjectID: 21, Status: "MERGED", DetailURL: link, WebURL: "https://codeup.aliyun.com/" + pollCodeupPath}}
	f.service.ConfigureWithStore(domain.SyncConfig{}, st)
	old := codeupDeliveryClient
	t.Cleanup(func() { codeupDeliveryClient = old })
	codeupDeliveryClient = func(lookup gitegress.HTTPSHostLookup) *http.Client {
		if lookup == nil {
			t.Fatal("controlled host lookup missing")
		}
		return &http.Client{Transport: codeupPollTransport(func(r *http.Request) (*http.Response, error) {
			f.requests++
			if r.Method != "GET" || r.Header.Get("x-yunxiao-token") != "registering-user-token" || r.URL.Host != "openapi-rdc.aliyuncs.com" {
				t.Fatalf("wrong request method, identity or API host")
			}
			response := func(status int, body string) (*http.Response, error) {
				return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
			}
			base := "/oapi/v1/codeup/organizations/0123456789abcdef01234567/repositories/"
			switch r.URL.EscapedPath() {
			case base + "0123456789abcdef01234567%2Fteam%2Frepo":
				return response(200, `{"id":21,"pathWithNamespace":"`+pollCodeupPath+`"}`)
			case base + "0123456789abcdef01234567%2Fteam%2Frepo/changeRequests/7":
				switch f.failure {
				case "401":
					return response(401, "registering-user-token")
				case "403":
					return response(403, "registering-user-token")
				case "404":
					return response(404, "registering-user-token")
				case "500":
					return response(500, "registering-user-token")
				case "network":
					return nil, errors.New("registering-user-token network")
				case "invalid":
					return response(200, `{"status":"MERGED"`)
				}
				raw, _ := json.Marshal(f.mr)
				return response(200, string(raw))
			default:
				t.Fatalf("unexpected Codeup endpoint %s", r.URL.EscapedPath())
				return response(500, "")
			}
		})}
	}
	return f
}

func (f *codeupPollFixture) storedRow() domain.MRDeliveryState {
	key := domain.MRDeliveryKey{Project: f.row.MRProject, IID: f.row.MRIID}
	return f.store.MRDeliveryStatesMap([]domain.MRDeliveryKey{key})[key]
}

func TestCodeupSyncPersistsStatesAndUsesExistingIssueRules(t *testing.T) {
	for _, tc := range []struct{ remote, target, state, status, delivery string }{
		{"UNDER_DEV", "release", "opened", "in_review", ""},
		{"UNDER_REVIEW", "release", "opened", "in_review", ""},
		{"TO_BE_MERGED", "release", "opened", "in_review", ""},
		{"CLOSED", "release", "closed", "in_review", ""},
		{"MERGED", "release", "merged", "done", "merged"},
		{"MERGED", "main", "integrated", "in_review", ""},
		{"MERGED", "integration", "integrated", "in_review", ""},
	} {
		t.Run(tc.remote+"/"+tc.target, func(t *testing.T) {
			f := newCodeupPollFixture(t)
			f.mr.Status, f.mr.TargetBranch = tc.remote, tc.target
			f.service.SyncMRDeliveryStatesOnce(f.store)
			row := f.storedRow()
			issue, _ := f.store.Issue(f.row.IssueID)
			if row.State != strings.ToLower(map[string]string{"UNDER_DEV": "opened", "UNDER_REVIEW": "opened", "TO_BE_MERGED": "opened", "CLOSED": "closed", "MERGED": "merged"}[tc.remote]) || row.TargetBranch != tc.target || row.CheckedAt.IsZero() || !row.MergedAt.IsZero() || row.RegisteredBy != f.row.RegisteredBy || row.MRURL != f.row.MRURL {
				t.Fatalf("row=%+v", row)
			}
			if issue.Status != tc.status || issue.DeliveryState != tc.delivery || issue.DeliveryMRState != tc.state || len(issue.DeliveryMRList()) != 1 || issue.DeliveryMRList()[0].SourceBranch != "feature/work" {
				t.Fatalf("issue=%+v", issue)
			}
			checked, deliveryAt, requests := row.CheckedAt, issue.DeliveryUpdatedAt, f.requests
			f.service.SyncMRDeliveryStatesOnce(f.store)
			if f.requests != requests || !f.storedRow().CheckedAt.Equal(checked) {
				t.Fatal("fresh/terminal row polled again")
			}
			// Even an explicit repeated observation keeps issue completion time.
			if err := f.store.UpdateMRDeliveryState(row.MRProject, row.MRIID, row.State, row.TargetBranch, time.Time{}, time.Now().Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			again, _ := f.store.Issue(f.row.IssueID)
			if len(again.DeliveryMRList()) != 1 || !again.DeliveryUpdatedAt.Equal(deliveryAt) {
				t.Fatalf("repeat changed delivery: %+v", again)
			}
			rows, err := f.store.ListMRDeliveryStates()
			if err != nil || len(rows) != 1 {
				t.Fatalf("rows=%+v err=%v", rows, err)
			}
		})
	}
}

func TestCodeupSyncFailurePreservesObservationAndRetries(t *testing.T) {
	for _, failure := range []string{"401", "403", "404", "500", "network", "invalid", "unknown-state", "wrong-id", "wrong-repo", "wrong-link", "missing-credential", "missing-registrar", "wrong-platform"} {
		t.Run(failure, func(t *testing.T) {
			f := newCodeupPollFixture(t)
			f.failure = failure
			switch failure {
			case "unknown-state":
				f.mr.Status = "UNKNOWN"
			case "wrong-id":
				f.mr.LocalID++
			case "wrong-repo":
				f.mr.TargetProjectID++
			case "wrong-link":
				f.mr.DetailURL = "https://evil.example.com/o/r/change/7"
			case "missing-credential":
				f.row.RegisteredBy = 99999
			case "missing-registrar":
				f.row.RegisteredBy = 0
			case "wrong-platform":
				credentials, err := f.store.GitHTTPCredentials(f.row.RegisteredBy)
				if err != nil || len(credentials) != 1 {
					t.Fatalf("credentials: %v", err)
				}
				if err := f.store.SaveGitHTTPCredential(f.row.RegisteredBy, credentials[0].ID, domain.GitHTTPCredentialSecret{GitHTTPCredential: domain.GitHTTPCredential{Name: "Other", Host: "codeup.aliyun.com", Platform: domain.GitPlatformOther}, Token: "wrong-platform"}); err != nil {
					t.Fatal(err)
				}
			}
			before := f.storedRow()
			err := f.service.refreshCodeupDelivery(f.store, f.row)
			after := f.storedRow()
			issue, _ := f.store.Issue(f.row.IssueID)
			if err == nil || strings.Contains(err.Error(), "registering-user-token") || after != before || issue.Status != "in_review" || issue.DeliveryMRState != "opened" {
				t.Fatalf("err=%v before=%+v after=%+v issue=%+v", err, before, after, issue)
			}
			pending, err := f.store.MRDeliveryStatesNeedingRefresh(time.Now())
			if err != nil || len(pending) != 1 {
				t.Fatalf("failed row not retryable: %+v %v", pending, err)
			}
		})
	}
}

func TestCodeupSyncRollsBackIssueWriteFailure(t *testing.T) {
	f := newCodeupPollFixture(t)
	before := f.storedRow()
	if err := f.store.DB.Callback().Create().Before("gorm:create").Register("fail-codeup-delivery-issue", func(db *gorm.DB) {
		if db.Statement.Table == "issues" {
			db.AddError(errors.New("issue write unavailable"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	err := f.service.refreshCodeupDelivery(f.store, f.row)
	f.store.DB.Callback().Create().Remove("fail-codeup-delivery-issue")
	if err == nil || f.storedRow() != before {
		t.Fatalf("failed issue write committed observation: err=%v row=%+v", err, f.storedRow())
	}
	f.service.SyncMRDeliveryStatesOnce(f.store)
	issue, _ := f.store.Issue(f.row.IssueID)
	if f.storedRow().State != "merged" || issue.Status != "done" {
		t.Fatalf("retry did not recover: %+v", issue)
	}
}

func TestCodeupSyncRespectsHumanAndCurrentDeliveryBoundaries(t *testing.T) {
	for _, mode := range []string{"manually-closed", "human-reopened", "old-delivery"} {
		t.Run(mode, func(t *testing.T) {
			f := newCodeupPollFixture(t)
			issue, _ := f.store.Issue(f.row.IssueID)
			switch mode {
			case "manually-closed":
				issue.Status, issue.CloseSource = "closed", "manual"
			case "human-reopened":
				issue.Status, issue.DeliveryState = "todo", "reopened"
			case "old-delivery":
				issue.SetDeliveryMRs([]domain.DeliveryMR{{URL: "https://codeup.aliyun.com/" + pollCodeupPath + "/change/8", State: "opened"}})
			}
			if err := f.store.PutIssue(issue); err != nil {
				t.Fatal(err)
			}
			f.service.SyncMRDeliveryStatesOnce(f.store)
			got, _ := f.store.Issue(issue.ID)
			if f.storedRow().State != "merged" || got.Status != issue.Status || got.DeliveryState != issue.DeliveryState || got.DeliveryMRURL != issue.DeliveryMRURL {
				t.Fatalf("boundary changed: %+v", got)
			}
		})
	}
}

func TestCodeupRegistrationDoesNotUseGongfengStateSync(t *testing.T) {
	project := "codeup:codeup.aliyun.com/org/repo"
	store := &fakeMRDeliveryStore{pending: []domain.MRDeliveryState{{MRProject: project, MRIID: 7, State: "opened"}}}
	svc := NewService()
	svc.mrCache.Store(project+"#7", mrCacheEntry{state: "merged", at: time.Now()})
	svc.syncMRDeliveryStates(store)
	if len(store.updates) != 0 {
		t.Fatalf("Codeup row changed without credentials: %+v", store.updates)
	}
}

// Compile-time check: production credentials remain on the configured auth store.
var _ GitHTTPCredentialStore = (*repo.Store)(nil)
