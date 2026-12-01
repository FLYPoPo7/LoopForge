package codeup

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
)

// GetMR reads exactly one existing same-repository MR, including closed MRs. There
// is no search/create fallback: a missing or invalid MR remains an error.
func GetMR(ctx context.Context, client *http.Client, host, path, organizationID, token string, iid int) (MergeRequest, error) {
	if iid <= 0 {
		return MergeRequest{}, errors.New("请指定有效的已有 Codeup MR 编号")
	}
	_, repository, id, err := getRepository(ctx, client, host, path, organizationID, token)
	if err != nil {
		return MergeRequest{}, err
	}
	var mr MergeRequest
	if _, err := request(ctx, client, token, http.MethodGet, repository+"/changeRequests/"+strconv.Itoa(iid), nil, &mr); err != nil {
		return MergeRequest{}, err
	}
	in := CreateMRInput{SourceBranch: mr.SourceBranch, TargetBranch: mr.TargetBranch, Title: mr.Title, Description: mr.Description}
	if mr.LocalID != iid || strings.TrimSpace(mr.Title) == "" || strings.TrimSpace(mr.SourceBranch) == "" || strings.TrimSpace(mr.TargetBranch) == "" || mr.SourceBranch == mr.TargetBranch {
		return MergeRequest{}, errors.New("指定 Codeup MR 的编号、分支或标题无效")
	}
	validated, ok := mr.validated(host, path, id, in)
	if !ok {
		return MergeRequest{}, errors.New("指定 Codeup MR 的仓库或实际地址无效")
	}
	return validated, nil
}
