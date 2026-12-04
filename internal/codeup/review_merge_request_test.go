package codeup

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type uiMRFixture struct {
	mr                     MergeRequest
	source, target         string
	posts, reads           int
	postFailure            string
	afterFailure, keepOpen bool
}

func newUIMRFixture() *uiMRFixture {
	mr := testMR()
	mr.Title = "UI review"
	pass := true
	mr.AllRequirementsPass = &pass
	mr.ConflictCheckStatus = "NO_CONFLICT"
	mr.SupportMergeFastForwardOnly = true
	return &uiMRFixture{mr: mr, source: loopTip, target: loopOld}
}
func (f *uiMRFixture) client(t *testing.T) *http.Client {
	t.Helper()
	return &http.Client{Transport: mrRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("x-yunxiao-token") != "ui-actor-token" {
			t.Fatal("wrong actor credential")
		}
		if r.Method == "POST" {
			if !strings.HasSuffix(r.URL.Path, "/repositories/21/changeRequests/7/merge") {
				t.Fatalf("wrong write target %s", r.URL.Path)
			}
			f.posts++
			raw, _ := io.ReadAll(r.Body)
			var body map[string]any
			if json.Unmarshal(raw, &body) != nil || body["removeSourceBranch"] != false || body["mergeType"] != "no-fast-forward" {
				t.Fatalf("unsafe merge input %s", raw)
			}
			if f.postFailure == "EOF" {
				return nil, io.EOF
			}
			if f.postFailure == "network" {
				return nil, errors.New("ui-actor-token private transport")
			}
			if f.postFailure == "403" {
				return mrJSON(403, "ui-actor-token private body"), nil
			}
			if !f.keepOpen {
				f.mr.Status = "MERGED"
			}
			if f.postFailure == "invalid" {
				return mrJSON(200, "invalid"), nil
			}
		} else {
			f.reads++
		}
		if strings.HasSuffix(r.URL.Path, "/diffs/patches") {
			return mrJSON(200, `[{"commitId":"`+f.source+`","relatedMergeItemType":"MERGE_SOURCE","versionNo":1}]`), nil
		}
		if strings.Contains(r.URL.Path, "/branches/") {
			name := strings.SplitN(r.URL.Path, "/branches/", 2)[1]
			sha := f.source
			if name == f.mr.TargetBranch {
				sha = f.target
			}
			return mrJSON(200, `{"name":"`+name+`","commit":{"id":"`+sha+`"}}`), nil
		}
		if strings.HasSuffix(r.URL.Path, "/compares") {
			if r.URL.Query().Get("from") != f.target || r.URL.Query().Get("to") != f.source || r.URL.Query().Get("straight") != "false" {
				t.Fatal("comparison not bound to commits")
			}
			return mrJSON(200, `{"commits":[{"id":"`+f.source+`","title":"fix"}],"diffs":[{"oldPath":"a.txt","newPath":"a.txt","newFile":true,"diff":"+hello"}]}`), nil
		}
		if strings.Contains(r.URL.Path, "/changeRequests/7") {
			if f.afterFailure && f.posts > 0 && r.Method == "GET" {
				return mrJSON(503, "private"), nil
			}
			raw, _ := json.Marshal(f.mr)
			return mrJSON(200, string(raw)), nil
		}
		return mrJSON(200, `{"id":21,"pathWithNamespace":"`+testPath+`"}`), nil
	})}
}
func uiInput(r MRReview) MergeReviewedInput {
	return MergeReviewedInput{Expected: r.ReviewIdentity, MergeType: "no-fast-forward", Confirmed: true}
}
func TestCodeupUIReviewMergeAndIdempotentRead(t *testing.T) {
	f := newUIMRFixture()
	client := f.client(t)
	r, err := ReviewMR(context.Background(), client, "codeup.aliyun.com", testPath, "ui-actor-token", 7)
	if err != nil || !r.CanMerge || !r.ChangesAvailable || len(r.Diffs) != 1 || f.posts != 0 {
		t.Fatalf("review: %+v %v", r, err)
	}
	in := uiInput(r)
	result, err := MergeReviewedMR(context.Background(), client, "codeup.aliyun.com", testPath, "ui-actor-token", in)
	if err != nil || !result.Merged || result.Review.CanMerge || f.posts != 1 {
		t.Fatalf("merge: %+v %v", result, err)
	}
	again, err := MergeReviewedMR(context.Background(), client, "codeup.aliyun.com", testPath, "ui-actor-token", in)
	if err != nil || !again.Merged || !again.AlreadyMerged || f.posts != 1 {
		t.Fatalf("retry wrote again: %+v %v", again, err)
	}
}
func TestCodeupUIMergeRejectsChangedOrBlockedReview(t *testing.T) {
	for _, change := range []string{"source", "target", "branch", "conflict", "requirements", "missing-checks", "closed", "repository", "wrong-url"} {
		t.Run(change, func(t *testing.T) {
			f := newUIMRFixture()
			c := f.client(t)
			r, err := ReviewMR(context.Background(), c, "codeup.aliyun.com", testPath, "ui-actor-token", 7)
			if err != nil {
				t.Fatal(err)
			}
			in := uiInput(r)
			switch change {
			case "source":
				f.source = strings.Repeat("c", 40)
			case "target":
				f.target = strings.Repeat("c", 40)
			case "branch":
				f.mr.TargetBranch = "release"
			case "conflict":
				f.mr.ConflictCheckStatus = "HAS_CONFLICT"
			case "requirements":
				b := false
				f.mr.AllRequirementsPass = &b
			case "missing-checks":
				f.mr.AllRequirementsPass = nil
			case "closed":
				f.mr.Status = "CLOSED"
			case "repository":
				in.Expected.RepositoryID = 22
			case "wrong-url":
				in.Expected.URL = "https://codeup.aliyun.com/other/repo/change/7"
			}
			_, err = MergeReviewedMR(context.Background(), c, "codeup.aliyun.com", testPath, "ui-actor-token", in)
			if err == nil || f.posts != 0 {
				t.Fatalf("changed review accepted: %v posts=%d", err, f.posts)
			}
		})
	}
}
func TestCodeupUIMergeNeverRetriesUncertainWrite(t *testing.T) {
	for _, failure := range []string{"network", "EOF", "403", "invalid", "after-read", "pending"} {
		t.Run(failure, func(t *testing.T) {
			f := newUIMRFixture()
			c := f.client(t)
			r, err := ReviewMR(context.Background(), c, "codeup.aliyun.com", testPath, "ui-actor-token", 7)
			if err != nil {
				t.Fatal(err)
			}
			if failure == "after-read" {
				f.afterFailure = true
			} else if failure == "pending" {
				f.keepOpen = true
			} else {
				f.postFailure = failure
			}
			result, err := MergeReviewedMR(context.Background(), c, "codeup.aliyun.com", testPath, "ui-actor-token", uiInput(r))
			if f.posts != 1 || result.Merged {
				t.Fatalf("false success/repeated POST %+v %v", result, err)
			}
			if err != nil && strings.Contains(err.Error(), "ui-actor-token") {
				t.Fatal("credential leaked")
			}
			if err == nil && result.Review.CanMerge {
				t.Fatal("uncertain write can be resubmitted without refresh")
			}
		})
	}
}
func TestCodeupUIMergeRequiresExplicitValidConfirmation(t *testing.T) {
	for _, bad := range []string{"unconfirmed", "method", "missing-commit", "message"} {
		t.Run(bad, func(t *testing.T) {
			f := newUIMRFixture()
			c := f.client(t)
			r, err := ReviewMR(context.Background(), c, "codeup.aliyun.com", testPath, "ui-actor-token", 7)
			if err != nil {
				t.Fatal(err)
			}
			reads := f.reads
			in := uiInput(r)
			switch bad {
			case "unconfirmed":
				in.Confirmed = false
			case "method":
				in.MergeType = "force"
			case "missing-commit":
				in.Expected.SourceCommit = ""
			case "message":
				in.MergeMessage = "a\x00b"
			}
			if _, err := MergeReviewedMR(context.Background(), c, "codeup.aliyun.com", testPath, "ui-actor-token", in); err == nil || f.posts != 0 || f.reads != reads {
				t.Fatalf("invalid request touched API: %v", err)
			}
		})
	}
}
