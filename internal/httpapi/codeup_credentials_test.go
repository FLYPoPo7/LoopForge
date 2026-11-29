package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/gitegress"
)

type codeupRoundTrip func(*http.Request) (*http.Response, error)

func (f codeupRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCodeupPersonalCredentialSettings(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	endpoint := fmt.Sprintf("/api/users/%d/git-http-credentials", f.user.ID)
	const host = "codeup.aliyun.com"
	const token = "fake-codeup-speaker-token"
	input := map[string]any{"host": host, "name": "Codeup", "platform": "codeup", "username": "clone-account", "token": token}
	for _, field := range []string{"username", "host"} {
		bad := map[string]any{}
		for k, v := range input {
			bad[k] = v
		}
		if field == "username" {
			bad[field] = ""
		} else {
			bad[field] = "http://" + host
		}
		if resp := cvBRequest(t, f, http.MethodPut, endpoint, bad, true); resp.Code != http.StatusBadRequest {
			t.Fatalf("accepted invalid %s: %s", field, resp.Body.String())
		}
	}
	resp := cvBRequest(t, f, http.MethodPut, endpoint, input, true)
	var saved []domain.GitHTTPCredential
	if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &saved) != nil || len(saved) != 1 {
		t.Fatalf("save: %d %s", resp.Code, resp.Body.String())
	}
	id := saved[0].ID
	input["id"], input["name"], input["token"] = id, "Renamed Codeup", ""
	if resp = cvBRequest(t, f, http.MethodPut, endpoint, input, true); resp.Code != http.StatusOK {
		t.Fatal("edit failed")
	}
	resp = cvBRequest(t, f, http.MethodGet, endpoint, nil, true)
	if strings.Contains(resp.Body.String(), token) || json.Unmarshal(resp.Body.Bytes(), &saved) != nil || len(saved) != 1 || saved[0].Name != "Renamed Codeup" || saved[0].Platform != "codeup" || saved[0].Username != "clone-account" {
		t.Fatal("reloaded public settings incorrect")
	}
	cred, ok := f.s.GitHTTPCredentialForHost(t.Context(), f.user.ID, host)
	if !ok || cred.Token != token || cred.GitUsername() != "clone-account" || cred.APIBase() != "" {
		t.Fatal("token not retained or MR API accidentally enabled")
	}
	if f.s.GitHTTPWorkspaceHosts(f.user.ID)[host] != "codeup" || f.s.GitHTTPCredentialSecrets(t.Context(), f.user.ID)[host].Token != token {
		t.Fatal("credential did not reach execution dispatch")
	}
	if err := f.s.SaveGitHTTPCredential(f.user.ID+1, "", domain.GitHTTPCredentialSecret{GitHTTPCredential: domain.GitHTTPCredential{Host: host, Name: "Other", Platform: "codeup", Username: "other-clone"}, Token: "fake-other-user-token"}); err != nil {
		t.Fatal(err)
	}
	other, ok := f.s.GitHTTPCredentialForHost(t.Context(), f.user.ID+1, host)
	if !ok || other.Token == cred.Token || other.GitUsername() != "other-clone" {
		t.Fatal("users shared credentials")
	}
	if resp := cvBRequest(t, f, http.MethodPost, fmt.Sprintf("/api/users/%d/git-http-credentials/%s/verify", f.user.ID+1, id), nil, true); resp.Code != http.StatusForbidden {
		t.Fatal("another user credential was accessible")
	}
	previous := gitHTTPVerifyClient
	defer func() { gitHTTPVerifyClient = previous }()
	called := false
	gitHTTPVerifyClient = func(lookup gitegress.HTTPSHostLookup) *http.Client {
		if lookup == nil {
			t.Fatal("host trust lookup was lost")
		}
		return &http.Client{Transport: codeupRoundTrip(func(r *http.Request) (*http.Response, error) {
			called = true
			if r.URL.Host != "openapi-rdc.aliyuncs.com" || r.URL.Path != "/oapi/v1/platform/user" || r.Header.Get("x-yunxiao-token") != token {
				t.Fatal("wrong API endpoint or authentication")
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"id":"codeup-user","username":"clone-account"}`))}, nil
		})}
	}
	resp = cvBRequest(t, f, http.MethodPost, endpoint+"/"+id+"/verify", nil, true)
	var result gitTokenVerifyResult
	if !called || resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &result) != nil || !result.Valid || result.RepositoryReadable || result.Login != "clone-account" || strings.Contains(resp.Body.String(), token) {
		t.Fatal("identity check incorrectly proves Git access")
	}
	gateway := &agentToolGateway{deps: &deps{repo: f.s}}
	for _, userID := range []int64{f.user.ID, f.user.ID + 1} {
		session := &AgentToolSession{Token: "codeup-session", UserID: userID, RuntimeMode: domain.AssistantModeWorkspace}
		params, _ := json.Marshal(map[string]string{"protocol": "https", "host": host, "caller": "git"})
		got := gateway.gitCredential(withAgentToolToken(context.Background(), session.Token), session, params)
		want := token
		if userID != f.user.ID {
			want = "fake-other-user-token"
		}
		if got.Password != want || got.Platform != "codeup" {
			t.Fatal("workspace did not use current speaker credential")
		}
	}
}

func TestCodeupRepositoryKeepsGitTransport(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	for _, tc := range []struct{ address, provider, clone string }{
		{"https://codeup.aliyun.com/example-org/group/subgroup/repo.git", "https", "https://codeup.aliyun.com/example-org/group/subgroup/repo.git"},
		{"git clone https://codeup.aliyun.com/example-org/repo.git", "https", "https://codeup.aliyun.com/example-org/repo.git"},
		{"https://example-cn-shanghai.devops.aliyuncs.com/group/repo.git", "https", "https://example-cn-shanghai.devops.aliyuncs.com/group/repo.git"},
		{"git@codeup.aliyun.com:example-org/group/repo.git", "ssh", "git@codeup.aliyun.com:example-org/group/repo.git"},
		{"ssh://git@codeup.example.org:2222/group/repo.git", "ssh", "ssh://git@codeup.example.org:2222/group/repo.git"},
	} {
		resp := cvBRequest(t, f, http.MethodPost, "/api/repositories", map[string]string{"projectId": "platform", "repoUrl": tc.address, "defaultBranch": "develop"}, true)
		var got domain.Repository
		if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &got) != nil || got.Provider != tc.provider || got.CloneURL != tc.clone || got.GongfengProjectID != "" || got.DefaultBranch != "develop" {
			t.Fatalf("%s: %d %s", tc.address, resp.Code, resp.Body.String())
		}
	}
}
