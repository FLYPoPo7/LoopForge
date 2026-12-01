package codeup

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestGetMRNeverCreates(t *testing.T) {
	for _, failure := range []string{"", "missing", "wrong-id", "wrong-repo", "wrong-link", "closed", "no-title", "bad-branch"} {
		t.Run(failure, func(t *testing.T) {
			gets, writes := 0, 0
			client := &http.Client{Transport: mrRoundTripper(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodGet {
					writes++
					t.Errorf("unexpected Codeup write")
					return mrJSON(500, `{}`), nil
				}
				gets++
				if strings.HasSuffix(r.URL.Path, "/changeRequests/7") {
					if failure == "missing" {
						return mrJSON(404, "test-token"), nil
					}
					mr := testMR()
					mr.Title = "Existing MR"
					mr.Description = "Existing description"
					mr.DetailURL = "https://codeup.aliyun.com/" + testPath + "/change/7"
					mr.WebURL = "https://codeup.aliyun.com/" + testPath
					switch failure {
					case "wrong-id":
						mr.LocalID = 8
					case "wrong-repo":
						mr.TargetProjectID = 22
					case "wrong-link":
						mr.DetailURL = "https://other.example.com/o/r/change/7"
					case "closed":
						mr.Status = "CLOSED"
					case "no-title":
						mr.Title = ""
					case "bad-branch":
						mr.SourceBranch = mr.TargetBranch
					}
					raw, _ := json.Marshal(mr)
					return mrJSON(200, string(raw)), nil
				}
				if strings.Contains(r.URL.Path, "/changeRequests") {
					t.Errorf("existing-ID lookup must not search/create")
					return mrJSON(500, `{}`), nil
				}
				return mrJSON(200, `{"id":21,"pathWithNamespace":"`+testPath+`"}`), nil
			})}
			mr, err := GetMR(t.Context(), client, "codeup.aliyun.com", testPath, "", "test-token", 7)
			if writes != 0 || gets != 2 || (err == nil) != (failure == "" || failure == "closed") {
				t.Fatalf("got=%+v err=%v gets=%d writes=%d", mr, err, gets, writes)
			}
			if err == nil && (mr.LocalID != 7 || mr.Title != "Existing MR" || !strings.HasSuffix(mr.WebURL, "/change/7")) {
				t.Fatalf("incorrect existing MR %+v", mr)
			}
			if err != nil && strings.Contains(err.Error(), "test-token") {
				t.Fatal("secret in error")
			}
		})
	}
}

func TestGetMRRejectsInvalidIDBeforeRequests(t *testing.T) {
	client := &http.Client{Transport: mrRoundTripper(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid ID made an API request")
		return nil, nil
	})}
	for _, id := range []int{0, -1} {
		if _, err := GetMR(t.Context(), client, "codeup.aliyun.com", testPath, "", "test-token", id); err == nil {
			t.Fatal("invalid ID accepted")
		}
	}
}
