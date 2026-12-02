package codeup

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
)

// DeliveryOrganizationIDsEnv supplies the organization ID for central clone
// paths that use an alias. Keys are exact Git host/repository paths. It does
// not change personal credentials, repository records or execution snapshots.
const DeliveryOrganizationIDsEnv = "AGENTFLOW_CODEUP_ORGANIZATION_IDS"

func deliveryOrganizationID(host, path string) (string, error) {
	first, _, _ := strings.Cut(path, "/")
	if host != "codeup.aliyun.com" || organizationIDPattern.MatchString(first) {
		return "", nil
	}
	var organizations map[string]string
	if raw := os.Getenv(DeliveryOrganizationIDsEnv); raw != "" {
		if json.Unmarshal([]byte(raw), &organizations) != nil {
			return "", errors.New("Codeup 状态同步的 AGENTFLOW_CODEUP_ORGANIZATION_IDS 配置无效，请使用主机/仓库路径到组织 ID 的 JSON 映射")
		}
	}
	organization := organizations[host+"/"+path]
	if !explicitOrganizationIDPattern.MatchString(organization) {
		return "", errors.New("Codeup 状态同步缺少此别名仓库的组织 ID，请配置 AGENTFLOW_CODEUP_ORGANIZATION_IDS（主机/仓库路径到组织 ID 的 JSON 映射）")
	}
	return organization, nil
}

// GetDeliveryState reuses the exact-ID lookup and its repository/link checks.
// No source-branch lookup is needed: merged MRs may have deleted that branch.
// GetChangeRequest documents no merge timestamp; callers must not invent one.
func GetDeliveryState(ctx context.Context, client *http.Client, host, path, token string, iid int) (state, target string, err error) {
	organization, err := deliveryOrganizationID(host, path)
	if err != nil {
		return "", "", err
	}
	mr, err := GetMR(ctx, client, host, path, organization, token, iid)
	if err != nil {
		return "", "", err
	}
	if strings.TrimSpace(mr.SourceBranch) != mr.SourceBranch || strings.TrimSpace(mr.TargetBranch) != mr.TargetBranch || strings.ContainsAny(mr.SourceBranch+mr.TargetBranch, "\r\n\x00") {
		return "", "", errors.New("Codeup MR API 返回的分支无效，未更新交付状态")
	}
	switch mr.Status {
	case "UNDER_DEV", "UNDER_REVIEW", "TO_BE_MERGED":
		state = "opened"
	case "CLOSED":
		state = "closed"
	case "MERGED":
		state = "merged"
	default:
		return "", "", errors.New("Codeup MR API 未返回有效 status，未更新交付状态")
	}
	return state, mr.TargetBranch, nil
}
