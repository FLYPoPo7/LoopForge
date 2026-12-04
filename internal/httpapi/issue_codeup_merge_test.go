package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agentflow/internal/codeup"
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/gitegress"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"

	"gorm.io/gorm"
)

const uiTestPath = "0123456789abcdef01234567/team/repo"
const uiTestSource = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const uiTestTarget = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

type uiHTTPFixture struct {
	s            *repo.Store
	h            http.Handler
	cookies      map[string]*http.Cookie
	users        map[string]domain.User
	mr           domain.DeliveryMR
	posts, reads int
	merged       bool
	failure      string
}

func newUIHTTPFixture(t *testing.T) *uiHTTPFixture {
	t.Helper()
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	t.Setenv("AGENTFLOW_SCHEDULER_ENABLED", "false")
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	f := &uiHTTPFixture{s: s, cookies: map[string]*http.Cookie{}, users: map[string]domain.User{}}
	f.h = New(s, engine.New(s, runtime.NewManager(t.TempDir())), nil, "", "")
	for _, login := range []string{"admin", "owner", "member", "viewer", "other"} {
		r := httptest.NewRequest("POST", "http://localhost/api/auth/register", strings.NewReader(`{"login":"`+login+`","password":"secret1"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://localhost")
		r.RemoteAddr = "192.0.2.10:1234"
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, r)
		if w.Code != 200 || len(w.Result().Cookies()) != 1 {
			t.Fatalf("register %s: %d", login, w.Code)
		}
		f.cookies[login] = w.Result().Cookies()[0]
		f.users[login], _ = s.UserByLoginName(login)
	}
	if err := s.PutProject(domain.Project{ID: "p", OwnerID: f.users["owner"].ID, Members: []domain.ProjectMember{{UserID: f.users["member"].ID, Role: "member"}, {UserID: f.users["viewer"].ID, Role: "viewer"}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutRepository(domain.Repository{ID: "r", ProjectID: "p", Name: "repo", CloneURL: "https://codeup.aliyun.com/" + uiTestPath + ".git", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	f.mr = domain.DeliveryMR{RepositoryID: "r", Project: "codeup:codeup.aliyun.com/" + uiTestPath, IID: 7, URL: "https://codeup.aliyun.com/" + uiTestPath + "/change/7", State: "opened", SourceBranch: "feature/fix", TargetBranch: "main"}
	if err := s.PutIssue(domain.Issue{ID: "i", ProjectID: "p", Status: "in_review", DeliveryMRs: []domain.DeliveryMR{f.mr}}); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureMRDeliveryState(f.mr.Project, 7, f.mr.URL, "i"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMRDeliveryRegisteredBy(f.mr.Project, 7, f.users["owner"].ID); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateMRDeliveryState(f.mr.Project, 7, "opened", "main", time.Time{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, login := range []string{"owner", "member"} {
		f.credential(t, login, "codeup.aliyun.com")
	}
	old := issueCodeupMRClient
	t.Cleanup(func() { issueCodeupMRClient = old })
	issueCodeupMRClient = func(lookup gitegress.HTTPSHostLookup) *http.Client {
		if lookup == nil {
			t.Fatal("missing controlled egress")
		}
		return &http.Client{Transport: codeupMRTransport(func(r *http.Request) (*http.Response, error) {
			if r.Header.Get("x-yunxiao-token") != "member-token" || r.URL.Host != "openapi-rdc.aliyuncs.com" {
				t.Error("borrowed credential or wrong API host")
			}
			reply := func(status int, v any) *http.Response {
				b, _ := json.Marshal(v)
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(b))}
			}
			if r.Method == "POST" {
				f.posts++
				if !strings.HasSuffix(r.URL.Path, "/repositories/21/changeRequests/7/merge") {
					t.Error("wrong merge target")
				}
				var in map[string]any
				if json.NewDecoder(r.Body).Decode(&in) != nil || in["removeSourceBranch"] != false {
					t.Error("source branch deletion requested")
				}
				if f.failure == "permission" {
					return reply(403, map[string]string{"error": "member-token private error"}), nil
				}
				f.merged = true
			} else {
				f.reads++
			}
			if strings.HasSuffix(r.URL.Path, "/diffs/patches") {
				return reply(200, []any{map[string]any{"commitId": uiTestSource, "relatedMergeItemType": "MERGE_SOURCE", "versionNo": 1}}), nil
			}
			if strings.Contains(r.URL.Path, "/branches/") {
				name := strings.SplitN(r.URL.Path, "/branches/", 2)[1]
				sha := uiTestSource
				if name == "main" {
					sha = uiTestTarget
				}
				return reply(200, map[string]any{"name": name, "commit": map[string]string{"id": sha}}), nil
			}
			if strings.HasSuffix(r.URL.Path, "/compares") {
				return reply(200, map[string]any{"commits": []any{map[string]string{"id": uiTestSource, "title": "fix"}}, "diffs": []any{map[string]string{"oldPath": "a.txt", "newPath": "a.txt", "diff": "+fix"}}}), nil
			}
			if strings.HasSuffix(r.URL.Path, "/changeRequests/7") || r.Method == "POST" {
				state := "TO_BE_MERGED"
				if f.merged {
					state = "MERGED"
				}
				pass := true
				return reply(200, codeup.MergeRequest{LocalID: 7, Title: "Review", DetailURL: f.mr.URL, SourceProjectID: 21, TargetProjectID: 21, SourceBranch: f.mr.SourceBranch, TargetBranch: "main", Status: state, AllRequirementsPass: &pass, ConflictCheckStatus: "NO_CONFLICT"}), nil
			}
			if !strings.Contains(r.URL.Path, uiTestPath) {
				t.Errorf("wrong repository read %s", r.URL.Path)
			}
			return reply(200, map[string]any{"id": 21, "pathWithNamespace": uiTestPath}), nil
		})}
	}
	return f
}
func (f *uiHTTPFixture) credential(t *testing.T, login, host string) {
	t.Helper()
	if err := f.s.SaveGitHTTPCredential(f.users[login].ID, "", domain.GitHTTPCredentialSecret{GitHTTPCredential: domain.GitHTTPCredential{Platform: domain.GitPlatformCodeup, Host: host, Username: login}, Token: login + "-token"}); err != nil {
		t.Fatal(err)
	}
}
func (f *uiHTTPFixture) call(login, method, path string, in any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(in)
	r := httptest.NewRequest(method, "http://localhost"+path, bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://localhost")
	if c := f.cookies[login]; c != nil {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}
func (f *uiHTTPFixture) preview(t *testing.T, index string) map[string]any {
	t.Helper()
	w := f.call("member", "GET", "/api/issues/i/codeup-mrs/"+index, nil)
	if w.Code != 200 {
		t.Fatalf("preview %d: %s", w.Code, w.Body.String())
	}
	var out struct {
		Review  codeup.MRReview `json:"review"`
		ActorID int64           `json:"actorId"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Review.CanMerge || f.posts != 0 || out.ActorID != f.users["member"].ID {
		t.Fatal("invalid actor/review")
	}
	return map[string]any{"expected": out.Review.ReviewIdentity, "confirmed": true, "mergeType": "no-fast-forward", "actorId": out.ActorID}
}
func TestIssueCodeupUIMergeUsesActorAndExistingDelivery(t *testing.T) {
	f := newUIHTTPFixture(t)
	in := f.preview(t, "0")
	for n := 0; n < 2; n++ {
		w := f.call("member", "POST", "/api/issues/i/codeup-mrs/0", in)
		var out map[string]any
		json.Unmarshal(w.Body.Bytes(), &out)
		if w.Code != 200 || out["merged"] != true || out["deliverySynced"] != true || f.posts != 1 {
			t.Fatalf("merge %d: %d %s", n, w.Code, w.Body.String())
		}
	}
	rows, err := f.s.ListMRDeliveryStates()
	if err != nil || len(rows) != 1 || rows[0].RegisteredBy != f.users["owner"].ID || rows[0].State != "merged" {
		t.Fatal("registration changed")
	}
	i, _ := f.s.Issue("i")
	if i.Status != "done" || i.DeliveryMRList()[0].State != "merged" || i.DeliveryMRList()[0].SourceBranch != "feature/fix" {
		t.Fatal("delivery not synchronized")
	}
}
func TestIssueCodeupUIMergeRequiresOwnPermissionAndConfirmation(t *testing.T) {
	for _, mode := range []string{"viewer", "other", "anonymous", "missing-own-key", "wrong-host-key", "changed-actor", "unconfirmed", "unsupported-merge", "wrong-index", "wrong-mr", "wrong-branch", "missing-registration", "reassigned", "remote-permission"} {
		t.Run(mode, func(t *testing.T) {
			f := newUIHTTPFixture(t)
			in := f.preview(t, "0")
			login, path := "member", "/api/issues/i/codeup-mrs/0"
			switch mode {
			case "viewer", "other":
				login = mode
			case "anonymous":
				login = ""
				t.Setenv("AGENTFLOW_AUTH_REQUIRED", "false")
				f.h = New(f.s, engine.New(f.s, runtime.NewManager(t.TempDir())), nil, "", "")
			case "missing-own-key", "wrong-host-key":
				f.s.DB.Table("user_git_http_credentials").Where("user_id = ?", f.users["member"].ID).Delete(nil)
				if mode == "wrong-host-key" {
					f.credential(t, "member", "codeup.example.invalid")
				}
			case "unconfirmed":
				in["confirmed"] = false
			case "unsupported-merge":
				in["mergeType"] = "force"
			case "changed-actor":
				in["actorId"] = f.users["owner"].ID
			case "wrong-index":
				path = "/api/issues/i/codeup-mrs/9"
			case "wrong-mr":
				expected := in["expected"].(codeup.ReviewIdentity)
				expected.IID = 8
				in["expected"] = expected
			case "wrong-branch":
				expected := in["expected"].(codeup.ReviewIdentity)
				expected.SourceBranch = "other"
				in["expected"] = expected
			case "missing-registration":
				f.s.DB.Exec("DELETE FROM mr_delivery_states")
			case "reassigned":
				f.s.DB.Table("mr_delivery_states").Where("mr_project = ? AND mr_iid = ?", f.mr.Project, 7).Update("issue_id", "other")
			case "remote-permission":
				f.failure = "permission"
			}
			before := f.reads
			w := f.call(login, "POST", path, in)
			if w.Code < 400 || strings.Contains(w.Body.String(), "member-token") {
				t.Fatalf("accepted/leaked %d %s", w.Code, w.Body.String())
			}
			if (mode == "unconfirmed" || mode == "unsupported-merge") && w.Code != 400 {
				t.Fatalf("invalid input returned %d", w.Code)
			}
			if mode == "remote-permission" {
				if f.posts != 1 {
					t.Fatal("permission test missed write")
				}
			} else if f.posts != 0 || f.reads != before {
				t.Fatal("unauthorized input contacted Codeup")
			}
			i, _ := f.s.Issue("i")
			if i.Status == "done" {
				t.Fatal("failure completed issue")
			}
			if mode == "missing-registration" {
				got := f.call(login, "GET", path, nil)
				var body struct {
					Review codeup.MRReview `json:"review"`
				}
				json.Unmarshal(got.Body.Bytes(), &body)
				if got.Code != 200 || body.Review.CanMerge || body.Review.BlockedReason == "" || f.posts != 0 {
					t.Fatal("missing registration offered a merge")
				}
			}
			if mode == "viewer" || mode == "other" {
				if got := f.call(login, "GET", path, nil); got.Code != 403 {
					t.Fatal("read bypasses membership")
				}
			}
		})
	}
}
func TestIssueCodeupUIMergeReportsRemoteSuccessWhenLocalSyncFails(t *testing.T) {
	f := newUIHTTPFixture(t)
	in := f.preview(t, "0")
	if err := f.s.DB.Callback().Create().Before("gorm:create").Register("ui:fail", func(tx *gorm.DB) {
		if tx.Statement.Table == "issues" {
			tx.AddError(errors.New("injected storage failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer f.s.DB.Callback().Create().Remove("ui:fail")
	w := f.call("member", "POST", "/api/issues/i/codeup-mrs/0", in)
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 200 || out["merged"] != true || out["deliverySynced"] != false || f.posts != 1 {
		t.Fatalf("lost remote/local boundary: %d %s", w.Code, w.Body.String())
	}
	rows, _ := f.s.ListMRDeliveryStates()
	if rows[0].State != "opened" {
		t.Fatal("local observation escaped rollback")
	}
	f.s.DB.Callback().Create().Remove("ui:fail")
	refreshed := f.call("member", "GET", "/api/issues/i/codeup-mrs/0", nil)
	var recovered map[string]any
	json.Unmarshal(refreshed.Body.Bytes(), &recovered)
	if refreshed.Code != 200 || recovered["deliverySynced"] != true || f.posts != 1 {
		t.Fatalf("refresh failed to recover without another remote write: %d %s", refreshed.Code, refreshed.Body.String())
	}
	rows, _ = f.s.ListMRDeliveryStates()
	if rows[0].State != "merged" || rows[0].RegisteredBy != f.users["owner"].ID {
		t.Fatal("refresh re-registered MR")
	}

}
func TestIssueCodeupUISelectsExactRepositoryAmongMultipleMRs(t *testing.T) {
	f := newUIHTTPFixture(t)
	if err := f.s.PutProject(domain.Project{ID: "elsewhere", Name: "elsewhere"}); err != nil {
		t.Fatal(err)
	}
	i, _ := f.s.Issue("i")
	other := f.mr
	other.RepositoryID = "other"
	other.Project = "codeup:codeup.aliyun.com/0123456789abcdef01234567/other/repo"
	other.URL = "https://codeup.aliyun.com/0123456789abcdef01234567/other/repo/change/7"
	i.SetDeliveryMRs([]domain.DeliveryMR{other, f.mr})
	if err := f.s.PutIssue(i); err != nil {
		t.Fatal(err)
	}
	for _, r := range []domain.Repository{{ID: "other", ProjectID: "p", Name: "repo", CloneURL: "https://codeup.aliyun.com/0123456789abcdef01234567/other/repo.git", DefaultBranch: "main"}, {ID: "other-project", ProjectID: "elsewhere", Name: "repo", CloneURL: "https://codeup.aliyun.com/" + uiTestPath + ".git", DefaultBranch: "elsewhere"}} {
		if err := f.s.PutRepository(r); err != nil {
			t.Fatal(err)
		}
	}
	in := f.preview(t, "1")
	w := f.call("member", "POST", "/api/issues/i/codeup-mrs/1", in)
	if w.Code != 200 || f.posts != 1 {
		t.Fatalf("wrong repository selected %d %s", w.Code, w.Body.String())
	}
	i, _ = f.s.Issue("i")
	if i.DeliveryMRList()[0].State != "opened" || i.DeliveryMRList()[1].State != "merged" {
		t.Fatal("other MR changed")
	}
}

func TestIssueCodeupUISameRemoteAliasesUseSelectedMRRepository(t *testing.T) {
	f := newUIHTTPFixture(t)
	if err := f.s.PutRepository(domain.Repository{ID: "alias", ProjectID: "p", Name: "aaa", CloneURL: "https://codeup.aliyun.com/" + uiTestPath + ".git", DefaultBranch: "release"}); err != nil {
		t.Fatal(err)
	}
	i, _ := f.s.Issue("i")
	other := f.mr
	other.RepositoryID = "alias"
	other.IID = 8
	other.URL = "https://codeup.aliyun.com/" + uiTestPath + "/change/8"
	i.SetDeliveryMRs([]domain.DeliveryMR{other, f.mr})
	if err := f.s.PutIssue(i); err != nil {
		t.Fatal(err)
	}
	in := f.preview(t, "1")
	w := f.call("member", "POST", "/api/issues/i/codeup-mrs/1", in)
	if w.Code != 200 || f.posts != 1 {
		t.Fatalf("merge %d %s", w.Code, w.Body.String())
	}
	i, _ = f.s.Issue("i")
	list := i.DeliveryMRList()
	if len(list) != 2 || list[0].State != "opened" || list[1].State != "merged" {
		t.Fatalf("aliased branch configuration leaked: %+v", list)
	}
}
func TestIssueCodeupUILegacyBranchMetadataComesFromReviewedRemote(t *testing.T) {
	f := newUIHTTPFixture(t)
	i, _ := f.s.Issue("i")
	list := i.DeliveryMRList()
	list[0].SourceBranch = ""
	list[0].TargetBranch = ""
	i.SetDeliveryMRs(list)
	if err := f.s.PutIssue(i); err != nil {
		t.Fatal(err)
	}
	in := f.preview(t, "0")
	w := f.call("member", "POST", "/api/issues/i/codeup-mrs/0", in)
	if w.Code != 200 || f.posts != 1 {
		t.Fatalf("legacy review %d %s", w.Code, w.Body.String())
	}
}
