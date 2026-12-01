package codeup

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"
)

var commitIDPattern = regexp.MustCompile(`^(?:[a-fA-F0-9]{40}|[a-fA-F0-9]{64})$`)

// WorkspaceMRs discovers deliveries using the same evidence as the existing
// GitHub/GitLab turn scan: token author, workspace age and local branch head.
// Codeup's MR response has no source-head field, so read the source branch's
// commit for open branch MRs. No external write is performed here.
func WorkspaceMRs(ctx context.Context, client *http.Client, host, path, organizationID, token string, since time.Time, heads map[string]bool, limit int) ([]MergeRequest, error) {
	if limit <= 0 || limit > 100 {
		return nil, errors.New("无效的 Codeup MR 查询上限")
	}
	identity, err := IdentityURL(host)
	if err != nil {
		return nil, err
	}
	var user struct {
		ID string `json:"id"`
	}
	if _, err := request(ctx, client, token, http.MethodGet, identity, nil, &user); err != nil {
		return nil, err
	}
	if user.ID == "" {
		return nil, errors.New("Codeup API 未返回当前用户标识")
	}
	base, repository, id, err := getRepository(ctx, client, host, path, organizationID, token)
	if err != nil {
		return nil, err
	}
	q := url.Values{"projectIds": {strconv.FormatInt(id, 10)}, "authorIds": {user.ID}, "state": {"opened"}, "orderBy": {"created_at"}, "sort": {"desc"}, "page": {"1"}, "perPage": {strconv.Itoa(limit)}}
	var list []MergeRequest
	if _, err := request(ctx, client, token, http.MethodGet, base+"/changeRequests?"+q.Encode(), nil, &list); err != nil {
		return nil, err
	}
	out := []MergeRequest{}
	branchHeads := map[string]string{}
	for _, mr := range list {
		if mr.Author.UserID != user.ID || mr.CreatedAt.IsZero() || mr.CreatedAt.Before(since) || !mr.opened() || mr.SourceBranch == "" || mr.TargetBranch == "" || mr.SourceBranch == mr.TargetBranch || mr.Title == "" {
			continue
		}
		validated, ok := mr.validated(host, path, id, CreateMRInput{SourceBranch: mr.SourceBranch, TargetBranch: mr.TargetBranch})
		if !ok {
			continue
		}
		head, cached := branchHeads[mr.SourceBranch]
		if !cached {
			var branch struct {
				Name   string `json:"name"`
				Commit struct {
					ID string `json:"id"`
				} `json:"commit"`
			}
			if _, err := request(ctx, client, token, http.MethodGet, repository+"/branches/"+url.PathEscape(mr.SourceBranch), nil, &branch); err != nil {
				return nil, err
			}
			if branch.Name != mr.SourceBranch || !commitIDPattern.MatchString(branch.Commit.ID) {
				return nil, errors.New("Codeup API 返回的源分支提交无效")
			}
			head = branch.Commit.ID
			branchHeads[mr.SourceBranch] = head
		}
		if !heads[head] {
			continue
		}
		validated.SourceHeadSHA = head
		out = append(out, validated)
	}
	return out, nil
}
