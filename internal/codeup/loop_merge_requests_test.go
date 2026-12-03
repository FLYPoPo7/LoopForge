package codeup

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

const loopTip = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const loopOld = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

type loopMRFixture struct {
	mr      MergeRequest
	pages   [][]MergeRequest
	patches string
	failure string
	reads   []string
}

func newLoopMRFixture() *loopMRFixture {
	mr := testMR()
	mr.Title = "LOOP delivery"
	return &loopMRFixture{mr: mr, pages: [][]MergeRequest{{mr}}, patches: `[{"commitId":"` + loopOld + `","relatedMergeItemType":"MERGE_SOURCE","versionNo":1},{"commitId":"` + loopTip + `","relatedMergeItemType":"MERGE_SOURCE","versionNo":2},{"commitId":"` + loopOld + `","relatedMergeItemType":"MERGE_TARGET","versionNo":3}]`}
}

func (f *loopMRFixture) client(t *testing.T) *http.Client {
	t.Helper()
	return &http.Client{Transport: mrRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.Header.Get("x-yunxiao-token") != "fake-loop-token" {
			t.Fatal("write or wrong identity")
		}
		f.reads = append(f.reads, r.URL.EscapedPath())
		if strings.HasSuffix(r.URL.Path, "/diffs/patches") {
			switch f.failure {
			case "network":
				return nil, errors.New("fake-loop-token transport")
			case "401", "403", "404", "500":
				status, _ := strconv.Atoi(f.failure)
				return mrJSON(status, "fake-loop-token private response"), nil
			case "redirect":
				response := mrJSON(302, "")
				response.Header.Set("Location", "https://other.invalid/token")
				return response, nil
			}
			return mrJSON(200, f.patches), nil
		}
		if strings.HasSuffix(r.URL.Path, "/changeRequests/7") {
			raw, _ := json.Marshal(f.mr)
			return mrJSON(200, string(raw)), nil
		}
		if strings.Contains(r.URL.Path, "/branches/") {
			return mrJSON(200, `{"name":"feature/fix","commit":{"id":"`+loopTip+`"}}`), nil
		}
		if strings.Contains(r.URL.Path, "/repositories/") {
			return mrJSON(200, `{"id":21,"pathWithNamespace":"`+testPath+`"}`), nil
		}
		q := r.URL.Query()
		if q.Get("projectIds") != "21" || q.Has("state") || q.Has("authorIds") || q.Get("perPage") != "100" {
			t.Fatalf("wrong LOOP scope: %v", q)
		}
		page, _ := strconv.Atoi(q.Get("page"))
		if page < 1 || page > len(f.pages) {
			t.Fatalf("unexpected page %d", page)
		}
		raw, _ := json.Marshal(f.pages[page-1])
		res := mrJSON(200, string(raw))
		res.Header.Set("x-page", strconv.Itoa(page))
		res.Header.Set("x-total-pages", strconv.Itoa(len(f.pages)))
		return res, nil
	})}
}

func TestCodeupLoopBranchMRsUsesLatestSourceVersionAcrossPages(t *testing.T) {
	for _, status := range []string{"UNDER_DEV", "UNDER_REVIEW", "TO_BE_MERGED", "MERGED", "CLOSED"} {
		t.Run(status, func(t *testing.T) {
			f := newLoopMRFixture()
			f.mr.Status = status
			f.mr.DetailURL, f.mr.WebURL = f.mr.WebURL, "https://codeup.aliyun.com/"+testPath
			other := f.mr
			other.SourceProjectID = 99
			wrongBranch := f.mr
			wrongBranch.TargetBranch = "elsewhere"
			f.pages = [][]MergeRequest{{other, wrongBranch}, {f.mr}}
			list, err := BranchMRs(t.Context(), f.client(t), "codeup.aliyun.com", testPath, "fake-loop-token", "feature/fix", "main")
			if err != nil || len(list) != 1 || list[0].LocalID != 7 || list[0].WebURL != f.mr.DetailURL {
				t.Fatalf("list=%+v err=%v", list, err)
			}
			if status != "CLOSED" && list[0].SourceHeadSHA != loopTip {
				t.Fatalf("wrong latest source: %+v", list)
			}
			if status == "CLOSED" && strings.Contains(strings.Join(f.reads, " "), "/diffs/patches") {
				t.Fatal("closed MR must not require a source version")
			}
			if (status == "MERGED" || status == "CLOSED") && strings.Contains(strings.Join(f.reads, " "), "/branches/") {
				t.Fatal("merged MR must survive source branch deletion")
			}
		})
	}
}

func TestCodeupLoopBranchMRsRejectsRemoteFailuresAndInvalidEvidence(t *testing.T) {
	for _, failure := range []string{"network", "401", "403", "404", "500", "redirect", "unknown-status", "state-only", "wrong-repository", "wrong-url", "wrong-iid", "wrong-detail-branch", "missing-head", "target-only", "bad-sha", "ambiguous", "invalid-json", "trailing-json", "null-list", "pagination-limit"} {
		t.Run(failure, func(t *testing.T) {
			f := newLoopMRFixture()
			f.failure = failure
			switch failure {
			case "unknown-status":
				f.mr.Status = "PENDING"
			case "state-only":
				f.mr.Status, f.mr.State = "", "opened"
			case "wrong-repository":
				f.mr.TargetProjectID = 22
			case "wrong-url":
				f.mr.DetailURL, f.mr.WebURL = "https://other.invalid/x/change/7", ""
			case "wrong-iid":
				f.mr.LocalID = 8
			case "wrong-detail-branch":
				f.mr.SourceBranch = "unrelated"
			case "missing-head":
				f.patches = "[]"
			case "target-only":
				f.patches = `[{"commitId":"` + loopTip + `","relatedMergeItemType":"MERGE_TARGET","versionNo":1}]`
			case "bad-sha":
				f.patches = `[{"commitId":"short","relatedMergeItemType":"MERGE_SOURCE","versionNo":1}]`
			case "ambiguous":
				f.patches = `[{"commitId":"` + loopTip + `","relatedMergeItemType":"MERGE_SOURCE","versionNo":1},{"commitId":"` + loopOld + `","relatedMergeItemType":"MERGE_SOURCE","versionNo":1}]`
			case "invalid-json":
				f.patches = "[{"
			case "trailing-json":
				f.patches += " {}"
			case "null-list":
				f.pages = [][]MergeRequest{nil}
			case "pagination-limit":
				f.pages = make([][]MergeRequest, 11)
				for i := range f.pages {
					f.pages[i] = []MergeRequest{}
				}
			}
			list, err := BranchMRs(t.Context(), f.client(t), "codeup.aliyun.com", testPath, "fake-loop-token", "feature/fix", "main")
			if err == nil || len(list) != 0 || strings.Contains(err.Error(), "fake-loop-token") {
				t.Fatalf("must fail without partial evidence or secrets: %+v %v", list, err)
			}
		})
	}
}

func TestCodeupLoopBranchMRsNoMatchAndOrganizationBoundaries(t *testing.T) {
	f := newLoopMRFixture()
	f.pages = [][]MergeRequest{{}}
	list, err := BranchMRs(t.Context(), f.client(t), "codeup.aliyun.com", testPath, "fake-loop-token", "feature/fix", "main")
	if err != nil || len(list) != 0 {
		t.Fatalf("empty list=%+v %v", list, err)
	}
	t.Setenv(DeliveryOrganizationIDsEnv, `{}`)
	_, err = BranchMRs(t.Context(), f.client(t), "codeup.aliyun.com", "alias/team/repo", "fake-loop-token", "feature/fix", "main")
	if err == nil || !strings.Contains(err.Error(), "组织 ID") {
		t.Fatalf("missing alias mapping accepted: %v", err)
	}
}

func TestCodeupReviewRepositoryIDCannotChangeWithinLookup(t *testing.T) {
	reads := 0
	mr := testMR()
	mr.Title = "review"
	mr.SourceProjectID, mr.TargetProjectID = 22, 22
	client := &http.Client{Transport: mrRoundTripper(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/diffs/patches"):
			return mrJSON(200, `[{"commitId":"`+loopTip+`","relatedMergeItemType":"MERGE_SOURCE","versionNo":1}]`), nil
		case strings.HasSuffix(r.URL.Path, "/changeRequests/7"):
			raw, _ := json.Marshal(mr)
			return mrJSON(200, string(raw)), nil
		case strings.HasSuffix(r.URL.Path, "/changeRequests"):
			item := mr
			item.SourceProjectID, item.TargetProjectID = 21, 21
			raw, _ := json.Marshal([]MergeRequest{item})
			return mrJSON(200, string(raw)), nil
		default:
			reads++
			id := 21
			if reads > 1 {
				id = 22
			}
			return mrJSON(200, `{"id":`+strconv.Itoa(id)+`,"pathWithNamespace":"`+testPath+`"}`), nil
		}
	})}
	list, err := BranchMRs(t.Context(), client, "codeup.aliyun.com", testPath, "fake-loop-token", "feature/fix", "main")
	if err == nil || len(list) != 0 {
		t.Fatalf("repository changed from 21 to 22 without rejection: %+v %v", list, err)
	}
}

func TestCodeupReviewOpenMRBranchEvidenceUsesTheSameAPIRepository(t *testing.T) {
	f := newLoopMRFixture()
	inner := f.client(t)
	reads := 0
	client := &http.Client{Transport: mrRoundTripper(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/diffs/patches") && !strings.HasSuffix(r.URL.Path, "/repositories/21/changeRequests/7/diffs/patches") {
			t.Fatal("MR source evidence escaped its numeric API repository")
		}
		if strings.Contains(r.URL.Path, "/branches/") {
			reads++
			if !strings.HasSuffix(r.URL.EscapedPath(), "/repositories/21/branches/feature%2Ffix") {
				t.Fatal("branch evidence escaped its API repository")
			}
			return mrJSON(200, `{"name":"feature/fix","commit":{"id":"`+loopOld+`"}}`), nil
		}
		return inner.Transport.RoundTrip(r)
	})}
	list, err := BranchMRs(t.Context(), client, "codeup.aliyun.com", testPath, "fake-loop-token", "feature/fix", "main")
	if err != nil || len(list) != 1 || reads != 1 || list[0].SourceHeadSHA != loopTip || list[0].SourceBranchHeadSHA != loopOld {
		t.Fatalf("branch vs MR source evidence not separated: %+v reads=%d %v", list, reads, err)
	}
}

func TestCodeupReviewOpenMRRejectsMissingOrInvalidBranchEvidence(t *testing.T) {
	for _, failure := range []string{"network", "401", "403", "404", "500", "redirect", "wrong-name", "missing-head", "bad-sha", "invalid-json", "trailing-json"} {
		t.Run(failure, func(t *testing.T) {
			f := newLoopMRFixture()
			inner := f.client(t)
			client := &http.Client{Transport: mrRoundTripper(func(r *http.Request) (*http.Response, error) {
				if !strings.Contains(r.URL.Path, "/branches/") {
					return inner.Transport.RoundTrip(r)
				}
				switch failure {
				case "network":
					return nil, errors.New("fake-loop-token private transport")
				case "401", "403", "404", "500":
					status, _ := strconv.Atoi(failure)
					return mrJSON(status, "fake-loop-token private body"), nil
				case "redirect":
					res := mrJSON(302, "")
					res.Header.Set("Location", "https://other.invalid/private")
					return res, nil
				case "wrong-name":
					return mrJSON(200, `{"name":"other","commit":{"id":"`+loopTip+`"}}`), nil
				case "missing-head":
					return mrJSON(200, `{"name":"feature/fix"}`), nil
				case "bad-sha":
					return mrJSON(200, `{"name":"feature/fix","commit":{"id":"short"}}`), nil
				case "invalid-json":
					return mrJSON(200, "{"), nil
				default:
					return mrJSON(200, `{"name":"feature/fix","commit":{"id":"`+loopTip+`"}} {}`), nil
				}
			})}
			list, err := BranchMRs(t.Context(), client, "codeup.aliyun.com", testPath, "fake-loop-token", "feature/fix", "main")
			if err == nil || len(list) != 0 || strings.Contains(err.Error(), "fake-loop-token") {
				t.Fatalf("branch error became evidence or exposed credentials: %+v %v", list, err)
			}
		})
	}
}
