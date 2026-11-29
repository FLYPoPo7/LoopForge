// Package codeup contains the Codeup-specific personal credential check.
// Git transport continues to use the existing host-scoped credential helper.
package codeup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"agentflow/internal/domain"
)

// IdentityURL keeps the central site's Git host distinct from its OpenAPI
// endpoint. Region and dedicated instances use their instance access domain.
func IdentityURL(host string) (string, error) {
	endpoint, err := domain.ParseGitHTTPEndpoint(host)
	if err != nil || endpoint.Scheme != "https" {
		return "", errors.New("Codeup API 需要有效的 HTTPS 主机")
	}
	authority := endpoint.Authority
	if authority == "codeup.aliyun.com" {
		authority = "openapi-rdc.aliyuncs.com"
	}
	return "https://" + authority + "/oapi/v1/platform/user", nil
}

// VerifyIdentity proves only API identity, never Git read or write permission.
// The caller supplies the platform's gitegress client, including host trust.
func VerifyIdentity(ctx context.Context, client *http.Client, host, token string) (string, error) {
	endpoint, err := IdentityURL(host)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", errors.New("无效的 Codeup 校验请求")
	}
	req.Header.Set("x-yunxiao-token", token)
	req.Header.Set("Accept", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Codeup API 返回 HTTP %d，请检查令牌或权限", res.StatusCode)
	}
	var user struct {
		ID       string `json:"id"`
		Username string `json:"username"`
		Name     string `json:"name"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&user) != nil || strings.TrimSpace(user.ID) == "" {
		return "", errors.New("Codeup API 返回了无法识别的用户信息")
	}
	for _, value := range []string{user.Username, user.Name, user.ID} {
		if login := strings.TrimSpace(value); login != "" {
			return login, nil
		}
	}
	return "", errors.New("Codeup API 返回了无法识别的用户信息")
}
