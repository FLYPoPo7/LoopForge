package codeup

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestFindMRNeverCreates(t *testing.T) {
	for _, found := range []bool{false, true} {
		client := &http.Client{Transport: mrRoundTripper(func(req *http.Request) (*http.Response, error) {
			if req.Method != "GET" {
				t.Fatal("find wrote Codeup")
			}
			if strings.Contains(req.URL.Path, "/repositories/") {
				return mrJSON(200, `{"id":21,"pathWithNamespace":"`+testPath+`"}`), nil
			}
			if !found {
				return mrJSON(200, "[]"), nil
			}
			raw, _ := json.Marshal([]MergeRequest{testMR()})
			return mrJSON(200, string(raw)), nil
		})}
		mr, got, err := FindMR(t.Context(), client, "codeup.aliyun.com", testPath, "", "test-token", "feature/fix", "main")
		if err != nil || got != found || (got && mr.LocalID != 7) {
			t.Fatalf("%+v %v %v", mr, got, err)
		}
	}
}

func TestWorkspaceMRsChecksIdentityBranchesAndCommit(t *testing.T) {
	const head = "0123456789abcdef0123456789abcdef01234567"
	branchReads := 0
	client := &http.Client{Transport: mrRoundTripper(func(req *http.Request) (*http.Response, error) {
		if req.Method != "GET" || req.Header.Get("x-yunxiao-token") != "test-token" {
			t.Fatal("unexpected write or auth")
		}
		if strings.HasSuffix(req.URL.Path, "/platform/user") {
			return mrJSON(200, `{"id":"me"}`), nil
		}
		if strings.Contains(req.URL.Path, "/branches/") {
			branchReads++
			if !strings.HasSuffix(req.URL.EscapedPath(), "/branches/feature%2Ffix") {
				t.Fatalf("branch not escaped %s", req.URL)
			}
			return mrJSON(200, `{"name":"feature/fix","commit":{"id":"`+head+`"}}`), nil
		}
		if strings.Contains(req.URL.Path, "/repositories/") {
			return mrJSON(200, `{"id":21,"pathWithNamespace":"`+testPath+`"}`), nil
		}
		if req.URL.Query().Get("authorIds") != "me" || req.URL.Query().Get("perPage") != "30" {
			t.Fatal("discovery scope missing")
		}
		mr := testMR()
		mr.Title = "Delivery"
		mr.CreatedAt = time.Now()
		mr.Author.UserID = "me"
		other := mr
		other.Author.UserID = "other"
		raw, _ := json.Marshal([]MergeRequest{mr, other})
		return mrJSON(200, string(raw)), nil
	})}
	list, err := WorkspaceMRs(t.Context(), client, "codeup.aliyun.com", testPath, "", "test-token", time.Now().Add(-time.Hour), map[string]bool{head: true}, 30)
	if err != nil || len(list) != 1 || list[0].SourceHeadSHA != head || branchReads != 1 {
		t.Fatalf("%+v %v reads=%d", list, err, branchReads)
	}
}
