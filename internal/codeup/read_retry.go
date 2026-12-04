package codeup

import (
	"errors"
	"io"
	"net/http"
)

// Codeup's public gateway can close a new connection before responding. Retry
// only bodyless reads that failed with EOF. Keep the original client/context
// budget, egress policy and redirect policy. Never retry an external write.
func doMRRequest(client *http.Client, req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet || (req.Body != nil && req.Body != http.NoBody) {
		return client.Do(req)
	}
	ctx := req.Context()

	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		response, err := client.Do(req.Clone(ctx))
		if err == nil || !errors.Is(err, io.EOF) || attempt >= 2 || ctx.Err() != nil {
			return response, err
		}
		if response != nil && response.Body != nil {
			response.Body.Close()
		}
	}
}
