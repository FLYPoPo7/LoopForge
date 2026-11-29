package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"agentflow/internal/codeup"
	"agentflow/internal/domain"
	"agentflow/internal/gitegress"
)

func verifyCodeupToken(ctx context.Context, cred domain.GitHTTPCredentialSecret, client *http.Client) gitTokenVerifyResult {
	login, err := codeup.VerifyIdentity(ctx, client, cred.Host, cred.Token)
	switch {
	case errors.Is(err, gitegress.ErrNonPublicAddress):
		return gitTokenVerifyResult{Error: "Codeup API 主机尚未授权，请联系平台管理员在「Git 主机信任」中登记 API 主机"}
	case errors.Is(err, gitegress.ErrHTTPSAddressChanged):
		return gitTokenVerifyResult{Error: "Codeup API 主机解析地址已变更，请联系平台管理员更新 HTTPS 授权"}
	case errors.Is(err, gitegress.ErrHTTPSHostLookup):
		return gitTokenVerifyResult{Error: "暂时无法读取 Codeup API 主机授权，请稍后重试"}
	case err != nil:
		// Transport errors may include remote diagnostics; never return those or
		// response bodies to a settings page that handles personal tokens.
		var transportError *url.Error
		if errors.As(err, &transportError) {
			return gitTokenVerifyResult{Error: "无法连接 Codeup API，请检查端点、网络与主机授权"}
		}
		return gitTokenVerifyResult{Error: err.Error()}
	default:
		return gitTokenVerifyResult{Valid: true, Login: login}
	}
}
