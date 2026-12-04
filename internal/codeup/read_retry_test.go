package codeup

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agentflow/internal/gitegress"
)

func TestCodeupRequestRetriesOnlyReadTransportEOF(t *testing.T) {
	for _, mode := range []string{"once", "twice", "exhausted", "post", "put", "permission", "invalid-json", "partial-body", "other-error", "egress-denied", "canceled", "budget"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			client := &http.Client{Transport: mrRoundTripper(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.Header.Get("x-yunxiao-token") != "retry-test-token" {
					t.Fatal("credential changed")
				}
				switch mode {
				case "once":
					if calls <= 1 {
						return nil, io.EOF
					}
				case "twice":
					if calls <= 2 {
						return nil, io.EOF
					}
				case "exhausted", "post", "put":
					return nil, io.EOF
				case "permission":
					return mrJSON(403, "retry-test-token"), nil
				case "invalid-json":
					return mrJSON(200, "not-json"), nil
				case "partial-body":
					return &http.Response{StatusCode: 200, Body: io.NopCloser(&eofReadBody{})}, nil
				case "other-error":
					return nil, errors.New("retry-test-token private failure")
				case "egress-denied":
					return nil, gitegress.ErrNonPublicAddress
				case "canceled":
					cancel()
					return nil, io.EOF
				case "budget":
					<-req.Context().Done()
					return nil, io.EOF
				}
				return mrJSON(200, `{"ok":true}`), nil
			})}
			if mode == "budget" {
				client.Timeout = 20 * time.Millisecond
			}
			method := http.MethodGet
			var body []byte
			if mode == "post" {
				method = http.MethodPost
				body = []byte(`{}`)
			}
			if mode == "put" {
				method = http.MethodPut
				body = []byte(`{}`)
			}
			var out map[string]bool
			_, err := request(ctx, client, "retry-test-token", method, "https://codeup.example.invalid/read", body, &out)
			want := 1
			success := false
			switch mode {
			case "once":
				want = 2
				success = true
			case "twice":
				want = 3
				success = true
			case "exhausted":
				want = 3
			}
			if calls != want || (err == nil) != success {
				t.Fatalf("calls=%d want=%d err=%v", calls, want, err)
			}
			if success && !out["ok"] {
				t.Fatal("missing actual response")
			}
			if err != nil && strings.Contains(err.Error(), "retry-test-token") {
				t.Fatal("secret leaked")
			}
		})
	}
}

type eofReadBody struct{}

func (*eofReadBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestCodeupReadRetryBudgetKeepsResponseBodyAlive(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("{"))
		w.(http.Flusher).Flush()
		time.Sleep(20 * time.Millisecond)
		w.Write([]byte(`"ok":true}`))
	}))
	defer server.Close()
	client := server.Client()
	client.Timeout = time.Second
	var out map[string]bool
	if _, err := request(t.Context(), client, "test-token", http.MethodGet, server.URL, nil, &out); err != nil || !out["ok"] {
		t.Fatalf("response body canceled too early: %v", err)
	}
}
