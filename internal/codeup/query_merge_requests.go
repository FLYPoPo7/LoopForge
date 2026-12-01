package codeup

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

func getRepository(ctx context.Context, client *http.Client, host, path, organizationID, token string) (string, string, int64, error) {
	base, repository, err := RepositoryAPI(host, path, organizationID)
	if err != nil {
		return "", "", 0, err
	}
	var repo struct {
		ID   int64  `json:"id"`
		Path string `json:"pathWithNamespace"`
	}
	if _, err := request(ctx, client, token, http.MethodGet, repository, nil, &repo); err != nil {
		return "", "", 0, err
	}
	if repo.ID <= 0 || repo.Path != path {
		return "", "", 0, errors.New("Codeup API 返回的仓库标识与项目配置不符")
	}

	return base, repository, repo.ID, nil
}

// FindMR only searches open same-repository MRs; absence never creates one.
func FindMR(ctx context.Context, client *http.Client, host, path, organizationID, token, sourceBranch, targetBranch string) (MergeRequest, bool, error) {
	if strings.TrimSpace(sourceBranch) == "" || strings.TrimSpace(targetBranch) == "" || sourceBranch == targetBranch || strings.ContainsAny(sourceBranch+targetBranch, "\r\n\x00") {
		return MergeRequest{}, false, errors.New("请指定不同的源分支和目标分支")
	}
	base, _, id, err := getRepository(ctx, client, host, path, organizationID, token)
	if err != nil {
		return MergeRequest{}, false, err
	}
	return findOpenMR(ctx, client, base, host, path, token, id, sourceBranch, targetBranch)
}

func findOpenMR(ctx context.Context, client *http.Client, base, host, path, token string, id int64, sourceBranch, targetBranch string) (MergeRequest, bool, error) {
	// Scan every page before creating. A bounded/incomplete search must fail
	// instead of creating another MR after a lost response or registration error.
	for page := 1; page <= 10; page++ {
		q := url.Values{"projectIds": {strconv.FormatInt(id, 10)}, "state": {"opened"}, "page": {strconv.Itoa(page)}, "perPage": {"100"}, "orderBy": {"created_at"}, "sort": {"desc"}}
		var list []MergeRequest
		headers, err := request(ctx, client, token, http.MethodGet, base+"/changeRequests?"+q.Encode(), nil, &list)
		if err != nil {
			return MergeRequest{}, false, err
		}
		for _, mr := range list {
			if mr.SourceBranch == sourceBranch && mr.TargetBranch == targetBranch && mr.SourceProjectID == id && mr.TargetProjectID == id && mr.opened() {
				validated, ok := mr.validated(host, path, id, CreateMRInput{SourceBranch: sourceBranch, TargetBranch: targetBranch})
				if !ok {
					return MergeRequest{}, false, errors.New("Codeup API 返回的已有 MR 地址或标识无效，未创建新 MR")
				}
				return validated, true, nil
			}
		}
		more, err := mrListHasNext(headers, page, len(list))
		if err != nil {
			return MergeRequest{}, false, err
		}
		if !more {
			break
		}
		if page == 10 {
			return MergeRequest{}, false, errors.New("Codeup MR 查询超过上限，未创建新 MR")
		}
	}

	return MergeRequest{}, false, nil
}
