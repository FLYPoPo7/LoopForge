package codeup

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"agentflow/internal/gitegress"
)

const testOrg = "0123456789abcdef01234567"
const testPath = testOrg + "/team/repo"

var testInput = CreateMRInput{SourceBranch: "feature/fix", TargetBranch: "main", Title: "修复", Description: "说明"}

type mrRoundTripper func(*http.Request) (*http.Response, error)

func (f mrRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func mrJSON(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}
func testMR() MergeRequest {
	return MergeRequest{LocalID: 7, WebURL: "https://codeup.aliyun.com/" + testPath + "/merge_request/7", SourceBranch: "feature/fix", TargetBranch: "main", SourceProjectID: 21, TargetProjectID: 21, Status: "UNDER_REVIEW"}
}
func TestCodeupRepositoryEndpoints(t *testing.T) {
	base, repo, err := RepositoryAPI("codeup.aliyun.com", testPath, "")
	if err != nil || base != "https://openapi-rdc.aliyuncs.com/oapi/v1/codeup/organizations/"+testOrg || repo != base+"/repositories/"+testOrg+"%2Fteam%2Frepo" {
		t.Fatalf("%s %s %v", base, repo, err)
	}
	if _, _, err := RepositoryAPI("codeup.aliyun.com", "alias/repo", ""); err == nil {
		t.Fatal("alias is not organization ID")
	}
	if _, _, err := RepositoryAPI("codeup.aliyun.com", "alias/repo", testOrg); err != nil {
		t.Fatal(err)
	}
	base, repo, err = RepositoryAPI("region.example.com:8443", "org/repo", "")
	if err != nil || repo != "https://region.example.com:8443/oapi/v1/codeup/repositories/org%2Frepo" || base != "https://region.example.com:8443/oapi/v1/codeup" {
		t.Fatalf("%s %s %v", base, repo, err)
	}
	if _, _, err := RepositoryAPI("region.example.com", "org/repo", testOrg); err == nil {
		t.Fatal("region should omit organization")
	}
}

func TestCodeupMRCreateAndReuse(t *testing.T) {
	for _, reuse := range []bool{false, true} {
		t.Run(fmt.Sprint(reuse), func(t *testing.T) {
			gets, posts := 0, 0
			client := &http.Client{Transport: mrRoundTripper(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host != "openapi-rdc.aliyuncs.com" || r.Header.Get("x-yunxiao-token") != "test-personal-token" || r.Header.Get("Authorization") != "" {
					t.Fatalf("wrong authentication or endpoint: %s", r.URL)
				}
				if strings.Contains(r.URL.EscapedPath(), "/repositories/") && r.Method == "GET" {
					if !strings.HasSuffix(r.URL.EscapedPath(), "/repositories/"+testOrg+"%2Fteam%2Frepo") {
						t.Fatal(r.URL)
					}
					return mrJSON(200, `{"id":21,"pathWithNamespace":"`+testPath+`"}`), nil
				}
				if r.Method == "GET" {
					gets++
					if q := r.URL.Query(); q.Get("projectIds") != "21" || q.Get("state") != "opened" {
						t.Fatal(q)
					}
					if gets == 1 {
						out := mrJSON(200, "[]")
						out.Header.Set("x-next-page", "2")
						return out, nil
					}
					if reuse {
						data, _ := json.Marshal([]MergeRequest{testMR()})
						return mrJSON(200, string(data)), nil
					}
					return mrJSON(200, "[]"), nil
				}
				posts++
				// Inspect JSON names explicitly: the API requires numeric IDs.
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Fatal(err)
				}
				if payload["sourceProjectId"] != float64(21) || payload["targetProjectId"] != float64(21) || payload["sourceBranch"] != "feature/fix" || payload["targetBranch"] != "main" || payload["title"] != "修复" || payload["description"] != "说明" {
					t.Fatalf("body = %+v", payload)
				}
				data, _ := json.Marshal(testMR())
				return mrJSON(201, string(data)), nil
			})}
			mr, reused, err := CreateOrFindMR(context.Background(), client, "codeup.aliyun.com", testPath, "", "test-personal-token", testInput)
			if err != nil || reused != reuse || mr.WebURL != testMR().WebURL || gets != 2 || posts != map[bool]int{false: 1, true: 0}[reuse] {
				t.Fatalf("mr=%+v reused=%v err=%v gets=%d posts=%d", mr, reused, err, gets, posts)
			}
		})
	}
}

func TestCodeupMRFailuresDoNotReturnSuccessOrSecrets(t *testing.T) {
	for _, failure := range []string{"401", "403", "429", "500", "transport", "malformed", "wrong-repo", "missing-url", "wrong-host", "wrong-branch", "wrong-id", "closed", "pagination"} {
		t.Run(failure, func(t *testing.T) {
			client := &http.Client{Transport: mrRoundTripper(func(r *http.Request) (*http.Response, error) {
				if r.Method == "GET" && strings.Contains(r.URL.Path, "/repositories/") {
					if failure == "wrong-repo" {
						return mrJSON(200, `{"id":21,"pathWithNamespace":"other/repo"}`), nil
					}
					return mrJSON(200, `{"id":21,"pathWithNamespace":"`+testPath+`"}`), nil
				}
				if r.Method == "GET" {
					res := mrJSON(200, "[]")
					if failure == "pagination" {
						res.Header.Set("x-next-page", "99")
					}
					return res, nil
				}
				switch failure {
				case "401", "403", "429", "500":
					var status int
					fmt.Sscan(failure, &status)
					return mrJSON(status, "test-secret-token"), nil
				case "transport":
					return nil, fmt.Errorf("test-secret-token")
				case "malformed":
					return mrJSON(201, `{"webUrl":`), nil
				}
				mr := testMR()
				switch failure {
				case "missing-url":
					mr.WebURL = ""
				case "wrong-host":
					mr.WebURL = "https://evil.example.com/" + testPath + "/change/7"
				case "wrong-branch":
					mr.TargetBranch = "release"
				case "wrong-id":
					mr.LocalID = 8
				case "closed":
					mr.Status = "CLOSED"
				}
				data, _ := json.Marshal(mr)
				return mrJSON(201, string(data)), nil
			})}
			mr, _, err := CreateOrFindMR(context.Background(), client, "codeup.aliyun.com", testPath, "", "test-secret-token", testInput)
			if err == nil || mr.WebURL != "" || strings.Contains(err.Error(), "test-secret-token") {
				t.Fatalf("unsafe success/error: %+v %v", mr, err)
			}
		})
	}
}

func TestCodeupMRDoesNotFollowRedirects(t *testing.T) {
	leaked := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked = true }))
	defer target.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 302) }))
	defer origin.Close()
	_, err := request(context.Background(), origin.Client(), "test-token", "GET", origin.URL, nil, &struct{}{})
	if err == nil || leaked {
		t.Fatalf("redirect followed=%v err=%v", leaked, err)
	}
}

func TestCodeupMRUsesControlledEgress(t *testing.T) {
	reached, checked := false, false
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true }))
	defer target.Close()
	client := gitegress.Client(func(context.Context, string) ([]netip.Addr, error) {
		checked = true
		return nil, gitegress.ErrHTTPSHostLookup
	})
	host := strings.Replace(strings.TrimPrefix(target.URL, "https://"), "127.0.0.1", "localhost", 1)
	mr, _, err := CreateOrFindMR(context.Background(), client, host, "org/repo", "", "egress-secret-token", testInput)
	if !checked || reached || err == nil || mr.WebURL != "" || strings.Contains(err.Error(), "egress-secret-token") {
		t.Fatalf("checked=%v reached=%v mr=%+v err=%v", checked, reached, mr, err)
	}
}

func TestCodeupMRPagination(t *testing.T) {
	for _, tc := range []struct {
		name          string
		headers       map[string]string
		page, count   int
		more, invalid bool
	}{
		{name: "observed empty last page", headers: map[string]string{"x-page": "1", "x-next-page": "1", "x-per-page": "100", "x-total": "0", "x-total-pages": "1"}, page: 1},
		{name: "last page repeats current", headers: map[string]string{"x-page": "2", "x-next-page": "2", "x-total-pages": "2"}, page: 2, count: 100},
		{name: "last page next points beyond total", headers: map[string]string{"x-next-page": "3", "x-total-pages": "2"}, page: 2, count: 100},
		{name: "zero total pages", headers: map[string]string{"x-total-pages": "0"}, page: 1},
		{name: "nonempty zero total pages", headers: map[string]string{"x-total-pages": "0"}, page: 1, count: 1, invalid: true},
		{name: "short middle page", headers: map[string]string{"x-next-page": "2", "x-total-pages": "2"}, page: 1, count: 2, more: true},
		{name: "middle page without next", headers: map[string]string{"x-total-pages": "2"}, page: 1, more: true},
		{name: "middle page cannot repeat", headers: map[string]string{"x-next-page": "1", "x-total-pages": "2"}, page: 1, invalid: true},
		{name: "middle page cannot say zero", headers: map[string]string{"x-next-page": "0", "x-total-pages": "2"}, page: 1, invalid: true},
		{name: "skip", headers: map[string]string{"x-next-page": "99"}, page: 1, invalid: true},
		{name: "backward", headers: map[string]string{"x-next-page": "1"}, page: 2, invalid: true},
		{name: "wrong current", headers: map[string]string{"x-page": "2", "x-total-pages": "1"}, page: 1, invalid: true},
		{name: "bad total", headers: map[string]string{"x-total-pages": "unknown"}, page: 1, invalid: true},
		{name: "negative total", headers: map[string]string{"x-total-pages": "-1"}, page: 1, invalid: true},
		{name: "outside total", headers: map[string]string{"x-total-pages": "1"}, page: 2, invalid: true},
		{name: "terminal zero without total", headers: map[string]string{"x-next-page": "0"}, page: 1, count: 100},
		{name: "empty fallback", page: 1},
		{name: "full fallback", page: 1, count: 100, more: true},
		{name: "server page size", headers: map[string]string{"x-per-page": "20"}, page: 1, count: 20, more: true},
		{name: "trim numeric whitespace", headers: map[string]string{"x-next-page": " 2 "}, page: 1, more: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers := make(http.Header)
			for key, value := range tc.headers {
				headers.Set(key, value)
			}
			more, err := mrListHasNext(headers, tc.page, tc.count)
			if more != tc.more || (err != nil) != tc.invalid {
				t.Fatalf("more=%v err=%v", more, err)
			}
		})
	}
}

func TestCodeupMRObservedEmptyLastPageAllowsCreate(t *testing.T) {
	lists, posts := 0, 0
	client := &http.Client{Transport: mrRoundTripper(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/repositories/"):
			return mrJSON(200, `{"id":21,"pathWithNamespace":"`+testPath+`"}`), nil
		case r.Method == "GET":
			lists++
			res := mrJSON(200, `[]`)
			res.Header.Set("x-page", "1")
			res.Header.Set("x-next-page", "1")
			res.Header.Set("x-total-pages", "1")
			res.Header.Set("x-total", "0")
			res.Header.Set("x-per-page", "100")
			return res, nil
		default:
			posts++
			raw, _ := json.Marshal(testMR())
			return mrJSON(201, string(raw)), nil
		}
	})}
	mr, reused, err := CreateOrFindMR(t.Context(), client, "codeup.aliyun.com", testPath, "", "test-token", testInput)
	if err != nil || reused || mr.WebURL != testMR().WebURL || lists != 1 || posts != 1 {
		t.Fatalf("mr=%+v reused=%v err=%v lists=%d posts=%d", mr, reused, err, lists, posts)
	}
}

func TestCodeupMRPaginationStillSearchesLaterPages(t *testing.T) {
	lists, posts := 0, 0
	client := &http.Client{Transport: mrRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Method == "POST" {
			posts++
			return mrJSON(500, `{}`), nil
		}
		if strings.Contains(r.URL.Path, "/repositories/") {
			return mrJSON(200, `{"id":21,"pathWithNamespace":"`+testPath+`"}`), nil
		}
		lists++
		body := `[]`
		if r.URL.Query().Get("page") == "2" {
			raw, _ := json.Marshal([]MergeRequest{testMR()})
			body = string(raw)
		}
		res := mrJSON(200, body)
		res.Header.Set("x-total-pages", "2")
		res.Header.Set("x-page", r.URL.Query().Get("page"))
		res.Header.Set("x-next-page", "2")
		return res, nil
	})}
	mr, reused, err := CreateOrFindMR(t.Context(), client, "codeup.aliyun.com", testPath, "", "test-token", testInput)
	if err != nil || !reused || mr.WebURL != testMR().WebURL || lists != 2 || posts != 0 {
		t.Fatalf("later MR missed: %+v %v %v lists=%d posts=%d", mr, reused, err, lists, posts)
	}
}

func TestCodeupMRPaginationLimitDoesNotCreate(t *testing.T) {
	lists, posts := 0, 0
	client := &http.Client{Transport: mrRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Method == "POST" {
			posts++
			return mrJSON(500, `{}`), nil
		}
		if strings.Contains(r.URL.Path, "/repositories/") {
			return mrJSON(200, `{"id":21,"pathWithNamespace":"`+testPath+`"}`), nil
		}
		lists++
		res := mrJSON(200, `[]`)
		res.Header.Set("x-total-pages", "11")
		return res, nil
	})}
	mr, _, err := CreateOrFindMR(t.Context(), client, "codeup.aliyun.com", testPath, "", "test-token", testInput)
	if err == nil || !strings.Contains(err.Error(), "超过上限") || lists != 10 || posts != 0 || mr.WebURL != "" {
		t.Fatalf("incomplete search created: %+v %v lists=%d posts=%d", mr, err, lists, posts)
	}
}

func TestCodeupMRDetailLinkSelection(t *testing.T) {
	detail := "https://codeup.aliyun.com/" + testPath + "/change/7"
	home := "https://codeup.aliyun.com/" + testPath
	for _, tc := range []struct{ name, web, details, want string }{
		{"observed repository web URL", home, detail, detail},
		{"detail only", "", detail, detail},
		{"prefer actual details", testMR().WebURL, detail, detail},
		{"legacy web URL", testMR().WebURL, "", testMR().WebURL},
		{"valid web fallback", testMR().WebURL, "https://other.example.com/" + testPath + "/change/7", testMR().WebURL},
		{"wrong detail host", home, "https://other.example.com/" + testPath + "/change/7", ""},
		{"wrong detail repository", home, "https://codeup.aliyun.com/" + testOrg + "/other/change/7", ""},
		{"wrong detail ID", home, "https://codeup.aliyun.com/" + testPath + "/change/8", ""},
		{"query credentials rejected", home, detail + "?token=fake", ""},
		{"non HTTPS details rejected", home, strings.Replace(detail, "https://", "http://", 1), ""},
		{"no MR links", home, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mr := testMR()
			mr.WebURL, mr.DetailURL = tc.web, tc.details
			got, ok := mr.validated("codeup.aliyun.com", testPath, 21, testInput)
			if ok != (tc.want != "") || got.WebURL != tc.want {
				t.Fatalf("got=%+v ok=%v", got, ok)
			}
		})
	}
}

func TestCodeupMRDetailLinksCreateAndReuse(t *testing.T) {
	for _, reuse := range []bool{false, true} {
		t.Run(fmt.Sprint(reuse), func(t *testing.T) {
			posts := 0
			mr := testMR()
			mr.WebURL = "https://codeup.aliyun.com/" + testPath
			mr.DetailURL = mr.WebURL + "/change/7"
			client := &http.Client{Transport: mrRoundTripper(func(r *http.Request) (*http.Response, error) {
				if r.Method == "GET" && strings.Contains(r.URL.Path, "/repositories/") {
					return mrJSON(200, `{"id":21,"pathWithNamespace":"`+testPath+`"}`), nil
				}
				if r.Method == "GET" {
					body := `[]`
					if reuse {
						raw, _ := json.Marshal([]MergeRequest{mr})
						body = string(raw)
					}
					res := mrJSON(200, body)
					res.Header.Set("x-next-page", "1")
					res.Header.Set("x-total-pages", "1")
					return res, nil
				}
				posts++
				raw, _ := json.Marshal(mr)
				return mrJSON(201, string(raw)), nil
			})}
			got, reused, err := CreateOrFindMR(t.Context(), client, "codeup.aliyun.com", testPath, "", "test-token", testInput)
			if err != nil || reused != reuse || got.WebURL != mr.DetailURL || posts != map[bool]int{true: 0, false: 1}[reuse] {
				t.Fatalf("got=%+v reused=%v err=%v posts=%d", got, reused, err, posts)
			}
		})
	}
}
