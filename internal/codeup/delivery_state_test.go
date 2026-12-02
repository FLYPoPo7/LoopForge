package codeup

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestGetDeliveryState(t *testing.T) {
	for _, tc := range []struct{ status, want string }{
		{"UNDER_DEV", "opened"}, {"UNDER_REVIEW", "opened"}, {"TO_BE_MERGED", "opened"},
		{"CLOSED", "closed"}, {"MERGED", "merged"}, {"", ""}, {"unknown", ""}, {"merged", ""},
	} {
		t.Run(tc.status, func(t *testing.T) {
			gets := 0
			client := &http.Client{Transport: mrRoundTripper(func(r *http.Request) (*http.Response, error) {
				gets++
				if r.Method != "GET" || r.Header.Get("x-yunxiao-token") != "poll-token" {
					t.Fatalf("unexpected request %s", r.Method)
				}
				if strings.HasSuffix(r.URL.Path, "/changeRequests/7") {
					mr := testMR()
					mr.Status, mr.State, mr.Title = tc.status, "MERGED", "Delivery"
					raw, _ := json.Marshal(mr)
					return mrJSON(200, string(raw)), nil
				}
				if strings.Contains(r.URL.Path, "/branches/") || strings.Contains(r.URL.Path, "/changeRequests") {
					t.Fatal("delivery lookup searched/created an MR or queried a deleted source branch")
				}
				return mrJSON(200, `{"id":21,"pathWithNamespace":"`+testPath+`"}`), nil
			})}
			state, target, err := GetDeliveryState(t.Context(), client, "codeup.aliyun.com", testPath, "poll-token", 7)
			if gets != 2 || (err == nil) != (tc.want != "") || state != tc.want || (tc.want != "" && target != "main") || (tc.want == "" && target != "") {
				t.Fatalf("state=%q target=%q err=%v gets=%d", state, target, err, gets)
			}
		})
	}
}

func TestDeliveryOrganizationConfiguration(t *testing.T) {
	for _, tc := range []struct {
		host, path, config, want string
		fail                     bool
	}{
		{"codeup.aliyun.com", testPath, "invalid", "", false},
		{"codeup.example.com", "org/repo", "invalid", "", false},
		{"codeup.aliyun.com", "alias/repo", `{"codeup.aliyun.com/alias/repo":"0123456789abcdef01234567"}`, "0123456789abcdef01234567", false},
		{"codeup.aliyun.com", "alias/repo", "", "", true},
		{"codeup.aliyun.com", "alias/repo", "{", "", true},
		{"codeup.aliyun.com", "alias/repo", `{"codeup.aliyun.com/alias/other":"0123456789abcdef01234567"}`, "", true},
		{"codeup.aliyun.com", "alias/repo", `{"other.example.com/alias/repo":"0123456789abcdef01234567"}`, "", true},
		{"codeup.aliyun.com", "alias/repo", `{"codeup.aliyun.com/alias/repo":"../invalid"}`, "", true},
	} {
		t.Run(tc.host+"/"+tc.path+tc.config, func(t *testing.T) {
			t.Setenv(DeliveryOrganizationIDsEnv, tc.config)
			organization, err := deliveryOrganizationID(tc.host, tc.path)
			if organization != tc.want || (err != nil) != tc.fail {
				t.Fatalf("organization=%q err=%v", organization, err)
			}
		})
	}
}

func TestDeliveryStateRejectsFailedReads(t *testing.T) {
	for _, failure := range []string{"unauthorized", "forbidden", "missing", "server", "network", "invalid", "wrong-id", "wrong-repository", "wrong-link", "empty-target", "invalid-target"} {
		t.Run(failure, func(t *testing.T) {
			client := &http.Client{Transport: mrRoundTripper(func(r *http.Request) (*http.Response, error) {
				if !strings.HasSuffix(r.URL.Path, "/changeRequests/7") {
					return mrJSON(200, `{"id":21,"pathWithNamespace":"`+testPath+`"}`), nil
				}
				switch failure {
				case "unauthorized":
					return mrJSON(401, "secret-token"), nil
				case "forbidden":
					return mrJSON(403, "secret-token"), nil
				case "missing":
					return mrJSON(404, "secret-token"), nil
				case "server":
					return mrJSON(500, "secret-token"), nil
				case "network":
					return nil, errors.New("secret-token transport error")
				case "invalid":
					return mrJSON(200, `{"status":"MERGED"`), nil
				}
				mr := testMR()
				mr.Status, mr.Title = "MERGED", "Delivery"
				switch failure {
				case "wrong-id":
					mr.LocalID++
				case "wrong-repository":
					mr.TargetProjectID++
				case "wrong-link":
					mr.WebURL, mr.DetailURL = "https://evil.example.com/o/r/change/7", ""
				case "empty-target":
					mr.TargetBranch = ""
				case "invalid-target":
					mr.TargetBranch = "main\nother"
				}
				raw, _ := json.Marshal(mr)
				return mrJSON(200, string(raw)), nil
			})}
			state, target, err := GetDeliveryState(t.Context(), client, "codeup.aliyun.com", testPath, "secret-token", 7)
			if err == nil || state != "" || target != "" || strings.Contains(err.Error(), "secret-token") {
				t.Fatalf("state=%q target=%q err=%v", state, target, err)
			}
		})
	}
}

func TestDeliveryStateCentralAliasAndRegionEndpoints(t *testing.T) {
	for _, tc := range []struct{ host, path, organization string }{
		{"codeup.aliyun.com", "alias/team/repo", "0123456789abcdef01234567"},
		{"codeup.example.com", "team/repo", ""},
	} {
		t.Run(tc.host, func(t *testing.T) {
			t.Setenv(DeliveryOrganizationIDsEnv, `{"codeup.aliyun.com/alias/team/repo":"0123456789abcdef01234567"}`)
			_, repository, err := RepositoryAPI(tc.host, tc.path, tc.organization)
			if err != nil {
				t.Fatal(err)
			}
			requests := 0
			client := &http.Client{Transport: mrRoundTripper(func(r *http.Request) (*http.Response, error) {
				requests++
				switch r.URL.String() {
				case repository:
					return mrJSON(200, `{"id":21,"pathWithNamespace":"`+tc.path+`"}`), nil
				case repository + "/changeRequests/7":
					mr := testMR()
					mr.Title, mr.Status, mr.WebURL = "Delivery", "MERGED", "https://"+tc.host+"/"+tc.path+"/change/7"
					raw, _ := json.Marshal(mr)
					return mrJSON(200, string(raw)), nil
				default:
					t.Fatalf("unexpected endpoint %s", r.URL)
					return nil, nil
				}
			})}
			state, target, err := GetDeliveryState(t.Context(), client, tc.host, tc.path, "poll-token", 7)
			if err != nil || state != "merged" || target != "main" || requests != 2 {
				t.Fatalf("%s %s %v requests=%d", state, target, err, requests)
			}
		})
	}
}
