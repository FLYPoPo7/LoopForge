package httpapi

// An isolated real HTTP boundary around the production handlers and Codeup
// adapter. No request can reach Codeup: the client rewrites only the expected
// API host to a test-owned HTTP server. The optional browser fixture uses the
// same database, handlers, embedded UI and upstream confirmation component.
import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentflow/internal/codeup"
	"agentflow/internal/domain"
	"agentflow/internal/gitegress"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

type codeupWireFixture struct {
	*uiHTTPFixture
	mu                 sync.Mutex
	source             string
	blocked, uncertain bool
	writes, reads      int
	remote             *httptest.Server
}

func newCodeupWireFixture(t *testing.T) *codeupWireFixture {
	t.Helper()
	f := &codeupWireFixture{uiHTTPFixture: newUIHTTPFixture(t), source: uiTestSource}
	project, _ := f.s.Project("p")
	project.Name = "Codeup isolated acceptance"
	project.Key = "CU"
	if err := f.s.PutProject(project); err != nil {
		t.Fatal(err)
	}
	issue, _ := f.s.Issue("i")
	issue.Title = "Codeup isolated review"
	issue.ConversationSessionID = "fixture-conversation"
	other := f.mr
	other.RepositoryID = "r-other"
	other.Project = "codeup:codeup.aliyun.com/0123456789abcdef01234567/other/repo"
	other.URL = "https://codeup.aliyun.com/0123456789abcdef01234567/other/repo/change/7"
	issue.SetDeliveryMRs([]domain.DeliveryMR{other, f.mr})
	if err := f.s.PutIssue(issue); err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutRepository(domain.Repository{ID: "r-other", ProjectID: "p", Name: "repo", CloneURL: "https://codeup.aliyun.com/0123456789abcdef01234567/other/repo.git", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.EnsureMRDeliveryState(other.Project, 7, other.URL, "i"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetMRDeliveryRegisteredBy(other.Project, 7, f.users["owner"].ID); err != nil {
		t.Fatal(err)
	}
	if err := f.s.UpdateMRDeliveryState(other.Project, 7, "opened", "main", time.Time{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	f.remote = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("x-yunxiao-token") != "member-token" {
			http.Error(w, "fixture actor rejected", 403)
			return
		}
		reply := func(v any) { w.Header().Set("Content-Type", "application/json"); json.NewEncoder(w).Encode(v) }
		path := r.URL.Path
		repoID := int64(21)
		repoPath := uiTestPath
		if strings.Contains(path, "/other/repo") || strings.Contains(path, "/repositories/22/") {
			repoID = 22
			repoPath = "0123456789abcdef01234567/other/repo"
		}
		if r.Method == http.MethodPost {
			if repoID != 21 || !strings.HasSuffix(path, "/changeRequests/7/merge") {
				t.Errorf("wrong merge target %s", path)
				http.Error(w, "target rejected", 400)
				return
			}
			var in struct {
				Remove bool `json:"removeSourceBranch"`
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Remove {
				t.Error("source branch was not preserved")
			}
			f.writes++
			f.merged = true
			if f.uncertain {
				c, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
				} else {
					c.Close()
				}
				return
			}
		} else {
			f.reads++
		}
		switch {
		case strings.HasSuffix(path, "/diffs/patches"):
			reply([]any{map[string]any{"commitId": f.source, "relatedMergeItemType": "MERGE_SOURCE", "versionNo": 1}})
		case strings.Contains(path, "/branches/"):
			name := strings.SplitN(path, "/branches/", 2)[1]
			sha := f.source
			if name == "main" {
				sha = uiTestTarget
			}
			reply(map[string]any{"name": name, "commit": map[string]string{"id": sha}})
		case strings.HasSuffix(path, "/compares"):
			reply(map[string]any{"commits": []any{map[string]string{"id": f.source, "title": "默认"}}, "diffs": []any{map[string]string{"newPath": "保存", "oldPath": "保存", "diff": "+默认"}}})
		case strings.HasSuffix(path, "/changeRequests/7") || r.Method == http.MethodPost:
			state := "TO_BE_MERGED"
			if f.merged && repoID == 21 {
				state = "MERGED"
			}
			pass := !f.blocked
			reply(codeup.MergeRequest{LocalID: 7, Title: "默认", Description: "保存", DetailURL: "https://codeup.aliyun.com/" + repoPath + "/change/7", SourceProjectID: repoID, TargetProjectID: repoID, SourceBranch: "feature/fix", TargetBranch: "main", Status: state, AllRequirementsPass: &pass, ConflictCheckStatus: "NO_CONFLICT"})
		default:
			reply(map[string]any{"id": repoID, "pathWithNamespace": repoPath})
		}
	}))
	t.Cleanup(f.remote.Close)
	target, _ := url.Parse(f.remote.URL)
	issueCodeupMRClient = func(lookup gitegress.HTTPSHostLookup) *http.Client {
		if lookup == nil {
			t.Fatal("missing egress lookup")
		}
		return &http.Client{Transport: codeupMRTransport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Scheme != "https" || r.URL.Host != "openapi-rdc.aliyuncs.com" {
				return nil, fmt.Errorf("test forbids external host")
			}
			clone := r.Clone(r.Context())
			u := *r.URL
			u.Scheme, u.Host = target.Scheme, target.Host
			clone.URL = &u
			return f.remote.Client().Transport.RoundTrip(clone)
		})}
	}
	return f
}

func TestIssueCodeupHTTPReviewRecovery(t *testing.T) {
	f := newCodeupWireFixture(t)
	// Both the fixed MR route and the upstream dispatch preflight are live.
	if w := f.call("member", "POST", "/api/issues/i/dispatch-preflight", nil); w.Code == 404 || w.Code == 405 {
		t.Fatalf("dispatch preflight route missing: %d", w.Code)
	}
	expected := f.preview(t, "1")
	f.source = strings.Repeat("c", 40)
	if w := f.call("member", "POST", "/api/issues/i/codeup-mrs/1", expected); w.Code != 409 || f.writes != 0 {
		t.Fatalf("stale commits merged: %d %s", w.Code, w.Body.String())
	}
	expected = f.preview(t, "1")
	f.blocked = true
	if w := f.call("member", "POST", "/api/issues/i/codeup-mrs/1", expected); w.Code != 409 || f.writes != 0 {
		t.Fatal("blocked merge wrote")
	}
	f.blocked = false
	expected = f.preview(t, "1")
	f.uncertain = true
	if w := f.call("member", "POST", "/api/issues/i/codeup-mrs/1", expected); w.Code != 502 || f.writes != 1 {
		t.Fatalf("uncertain result %d %s", w.Code, w.Body.String())
	}
	if w := f.call("member", "GET", "/api/issues/i/codeup-mrs/1", nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"deliverySynced":true`) || f.writes != 1 {
		t.Fatalf("GET did not recover: %d %s", w.Code, w.Body.String())
	}
	f.assertPersisted(t)
}

func (f *codeupWireFixture) assertPersisted(t *testing.T) {
	t.Helper()
	rows, err := f.s.ListMRDeliveryStates()
	if err != nil || len(rows) != 2 {
		t.Fatalf("registration count changed: %v %+v", err, rows)
	}
	for _, r := range rows {
		if r.RegisteredBy != f.users["owner"].ID {
			t.Fatal("registrar changed")
		}
		if r.MRProject == f.mr.Project && r.State != "merged" {
			t.Fatal("merged state not saved")
		}
		if r.MRProject != f.mr.Project && r.State == "merged" {
			t.Fatal("other MR changed")
		}
	}
	// Read a persisted SQLite snapshot through a separate connection, without
	// giving the browser a fake completion or relying only on its local state.
	snapshot := filepath.Join(t.TempDir(), "delivery.sqlite")
	if err := f.s.DB.Exec("VACUUM INTO ?", snapshot).Error; err != nil {
		t.Fatal(err)
	}
	db, err := gorm.Open(sqlite.Open(snapshot), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	defer sqlDB.Close()
	var got struct {
		State        string
		RegisteredBy int64
	}
	if err := db.Table("mr_delivery_states").Where("mr_project = ?", f.mr.Project).Take(&got).Error; err != nil || got.State != "merged" || got.RegisteredBy != f.users["owner"].ID {
		t.Fatalf("persisted MR: %v %+v", err, got)
	}
}

// Run with AGENTFLOW_CODEUP_BROWSER_FIXTURE=<output JSON path>, then finish via
// POST /__test/finish. Only this opt-in fixture exposes its test control routes.
func TestIssueCodeupBrowserFixture(t *testing.T) {
	output := os.Getenv("AGENTFLOW_CODEUP_BROWSER_FIXTURE")
	if output == "" {
		t.Skip("browser fixture is opt-in")
	}
	f := newCodeupWireFixture(t)
	done := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/__test/login/") {
			c := f.cookies[strings.TrimPrefix(r.URL.Path, "/__test/login/")]
			if c == nil {
				http.Error(w, "unknown fixture user", 400)
				return
			}
			http.SetCookie(w, c)
			http.Redirect(w, r, "/?projectId=p&issueId=i#/issues", 302)
			return
		}
		if r.URL.Path == "/__test/state" {
			f.mu.Lock()
			defer f.mu.Unlock()
			rows, _ := f.s.ListMRDeliveryStates()
			issue, _ := f.s.Issue("i")
			json.NewEncoder(w).Encode(map[string]any{"writes": f.writes, "reads": f.reads, "rows": rows, "issue": issue, "source": f.source, "registrar": f.users["owner"].ID})
			return
		}
		if r.URL.Path == "/__test/control" && r.Method == http.MethodPost {
			f.mu.Lock()
			defer f.mu.Unlock()
			var in struct {
				Source             string
				Blocked, Uncertain bool
			}
			if json.NewDecoder(r.Body).Decode(&in) != nil {
				http.Error(w, "invalid control", 400)
				return
			}
			if in.Source != "" {
				f.source = in.Source
			}
			f.blocked, f.uncertain = in.Blocked, in.Uncertain
			io.WriteString(w, `{"ok":true}`)
			return
		}
		if r.URL.Path == "/__test/finish" && r.Method == http.MethodPost {
			once.Do(func() { close(done) })
			io.WriteString(w, `{"ok":true}`)
			return
		}
		f.h.ServeHTTP(w, r)
	}))
	defer server.Close()
	if err := os.WriteFile(output, []byte(`{"url":"`+server.URL+`"}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Logf("isolated browser fixture %s", server.URL)
	select {
	case <-done:
		f.assertPersisted(t)
	case <-time.After(25 * time.Minute):
		t.Fatal("browser fixture was not completed")
	}
}
