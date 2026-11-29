package codeup

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"agentflow/internal/gitegress"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestIdentityURL(t *testing.T) {
	for host, want := range map[string]string{
		"https://CODEUP.aliyun.com:443/":         "https://openapi-rdc.aliyuncs.com/oapi/v1/platform/user",
		"sample-cn-shanghai.devops.aliyuncs.com": "https://sample-cn-shanghai.devops.aliyuncs.com/oapi/v1/platform/user",
		"codeup.example.org:8443":                "https://codeup.example.org:8443/oapi/v1/platform/user",
	} {
		got, err := IdentityURL(host)
		if err != nil || got != want {
			t.Fatalf("%s: %q, %v", host, got, err)
		}
	}
	for _, host := range []string{"http://codeup.aliyun.com", "https://user:password@codeup.aliyun.com", "codeup.aliyun.com/path", "codeup.aliyun.com?token=x"} {
		if _, err := IdentityURL(host); err == nil {
			t.Errorf("accepted %s", host)
		}
	}
}

func TestVerifyIdentity(t *testing.T) {
	const token = "fake-codeup-personal-token"
	for _, tc := range []struct {
		name, body, login string
		status            int
	}{
		{"identity", `{"id":"u1","username":"clone-user","name":"Display"}`, "clone-user", 200},
		{"name fallback", `{"id":"u1","name":"Display"}`, "Display", 200},
		{"ID fallback", `{"id":"u1"}`, "u1", 200},
		{"wrong token", token, "", 401},
		{"scope denied", token, "", 403},
		{"redirect", "", "", 302},
		{"not found", "", "", 404},
		{"login page", "<html>Sign in</html>", "", 200},
		{"error object", `{"message":"denied"}`, "", 200},
		{"no ID", `{"username":"misleading"}`, "", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.String() != "https://openapi-rdc.aliyuncs.com/oapi/v1/platform/user" || r.Method != "GET" || r.Header.Get("x-yunxiao-token") != token || r.Header.Get("Authorization") != "" || strings.Contains(r.URL.String(), token) {
					t.Fatal("unexpected Codeup API request")
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})}
			got, err := VerifyIdentity(t.Context(), client, "codeup.aliyun.com", token)
			if got != tc.login || (err == nil) != (tc.login != "") {
				t.Fatalf("got %q %v", got, err)
			}
			if err != nil && strings.Contains(err.Error(), token) {
				t.Fatal("response body exposed token")
			}
		})
	}
}

func TestVerifyIdentityPreservesEgressFailureAndCancellation(t *testing.T) {
	for _, want := range []error{gitegress.ErrNonPublicAddress, gitegress.ErrHTTPSAddressChanged, gitegress.ErrHTTPSHostLookup, context.Canceled} {
		client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, want })}
		_, err := VerifyIdentity(t.Context(), client, "codeup.example.org", "fake-token")
		if !errors.Is(err, want) {
			t.Fatalf("lost egress error: %v", err)
		}
	}
}
