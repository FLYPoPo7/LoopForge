package tracker

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/gitegress"
)

func TestCodeupLoopMRReadsOnlyTheResponsibleUsersHostCredential(t *testing.T) {
	f := newCodeupPollFixture(t)
	var used []string
	codeupDeliveryClient = func(lookup gitegress.HTTPSHostLookup) *http.Client {
		if lookup == nil {
			t.Fatal("missing controlled egress lookup")
		}
		return &http.Client{Transport: codeupPollTransport(func(r *http.Request) (*http.Response, error) {
			if r.Method != "GET" || r.URL.Host != "openapi-rdc.aliyuncs.com" {
				t.Fatal("unexpected write or API host")
			}
			token := r.Header.Get("x-yunxiao-token")
			if token != "registering-user-token" && token != "project-owner-token" {
				t.Fatal("borrowed legacy GitHub token")
			}
			used = append(used, token)
			raw := ""
			switch {
			case strings.HasSuffix(r.URL.Path, "/diffs/patches"):
				raw = `[{"commitId":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","relatedMergeItemType":"MERGE_SOURCE","versionNo":1}]`
			case strings.HasSuffix(r.URL.Path, "/changeRequests/7"):
				bytes, _ := json.Marshal(f.mr)
				raw = string(bytes)
			case strings.HasSuffix(r.URL.Path, "/changeRequests"):
				if r.URL.Query().Get("projectIds") != "21" || r.URL.Query().Has("authorIds") || r.URL.Query().Has("state") {
					t.Fatal("LOOP lookup used turn discovery filters")
				}
				bytes, _ := json.Marshal([]any{f.mr})
				raw = string(bytes)
			case strings.Contains(r.URL.Path, "/repositories/"):
				raw = `{"id":21,"pathWithNamespace":"` + pollCodeupPath + `"}`
			default:
				t.Fatalf("unexpected endpoint: %s", r.URL.Path)
			}
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(raw))}, nil
		})}
	}
	for _, login := range []string{"registering-user", "project-owner"} {
		user, _ := f.store.UserByLoginName(login)
		q := domain.BranchMRQuery{ProjectID: "platform", RemoteProject: f.row.MRProject, SourceBranch: f.mr.SourceBranch, TargetBranch: f.mr.TargetBranch, ResponsibleUserID: user.ID, GitToken: "must-not-use-github-token"}
		before := len(used)
		for range 2 {
			mrs, err := f.service.FindBranchMRsInto(q)
			if err != nil || len(mrs) != 1 || mrs[0].HeadSHA != strings.Repeat("a", 40) || mrs[0].State != "merged" || mrs[0].SourceBranch != q.SourceBranch {
				t.Fatalf("MRs=%+v %v", mrs, err)
			}
		}
		for _, token := range used[before:] {
			if token != login+"-token" {
				t.Fatal("cross-user credential reuse")
			}
		}
	}
	before := len(used)
	for _, userID := range []int64{0, 999999} {
		_, err := f.service.FindBranchMRsInto(domain.BranchMRQuery{RemoteProject: f.row.MRProject, SourceBranch: f.mr.SourceBranch, TargetBranch: f.mr.TargetBranch, ResponsibleUserID: userID, GitToken: "project-owner-token"})
		if err == nil || len(used) != before {
			t.Fatalf("missing responsible identity fell back: %v", err)
		}
	}
	user, _ := f.store.UserByLoginName("registering-user")
	_, err := f.service.FindBranchMRsInto(domain.BranchMRQuery{RemoteProject: "codeup:other.invalid/" + pollCodeupPath, SourceBranch: f.mr.SourceBranch, TargetBranch: f.mr.TargetBranch, ResponsibleUserID: user.ID})
	if err == nil || len(used) != before {
		t.Fatal("wrong-host lookup borrowed a credential")
	}
}
