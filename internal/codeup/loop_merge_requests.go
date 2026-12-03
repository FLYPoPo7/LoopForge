package codeup

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// BranchMRs reads all states for a LOOP branch pair. Unlike turn discovery,
// it does not filter by author or workspace age: the execution identity owns
// the read, while repository, branches and the latest MR source version prove
// coverage. No branch lookup is needed after a merged source branch is deleted.
func BranchMRs(ctx context.Context, client *http.Client, host, path, token, source, target string) ([]MergeRequest, error) {
	if source == "" || target == "" || source == target || strings.TrimSpace(source) != source || strings.TrimSpace(target) != target || strings.ContainsAny(source+target, "\r\n\x00") {
		return nil, errors.New("Codeup LOOP MR 源/目标分支无效")
	}
	organization, err := deliveryOrganizationID(host, path)
	if err != nil {
		return nil, err
	}
	base, repository, id, err := getRepository(ctx, client, host, path, organization, token)
	if err != nil {
		return nil, err
	}
	// Pin subsequent source/branch evidence to this numeric repository ID.
	// A path can be renamed or reused while the read sequence is in flight.
	repository = base + "/repositories/" + strconv.FormatInt(id, 10)
	out := []MergeRequest{}
	seen := map[int]bool{}
	branchTip := ""
	for page := 1; page <= 10; page++ {
		q := url.Values{"projectIds": {strconv.FormatInt(id, 10)}, "page": {strconv.Itoa(page)}, "perPage": {"100"}, "orderBy": {"created_at"}, "sort": {"desc"}}
		var list []MergeRequest
		headers, err := request(ctx, client, token, http.MethodGet, base+"/changeRequests?"+q.Encode(), nil, &list)
		if err != nil {
			return nil, err
		}
		if list == nil {
			return nil, errors.New("Codeup LOOP MR 列表响应无效")
		}
		for _, candidate := range list {
			if candidate.SourceProjectID != id || candidate.TargetProjectID != id || candidate.SourceBranch != source || candidate.TargetBranch != target {
				continue
			}
			if candidate.LocalID <= 0 {
				return nil, errors.New("Codeup LOOP MR 编号无效")
			}
			if seen[candidate.LocalID] {
				continue
			}
			seen[candidate.LocalID] = true
			// Reuse the exact-ID validator, including actual detailUrl validation.
			mr, err := GetMR(ctx, client, host, path, organization, token, candidate.LocalID)
			if err != nil {
				return nil, err
			}
			if mr.SourceProjectID != id || mr.TargetProjectID != id || mr.SourceBranch != source || mr.TargetBranch != target {
				return nil, errors.New("Codeup LOOP MR 详情与查询仓库或分支不符")
			}
			state, err := MRStatus(mr.Status)
			if err != nil {
				return nil, err
			}
			if state != "closed" {
				mr.SourceHeadSHA, err = latestMRSource(ctx, client, repository, token, mr.LocalID)
				if err != nil {
					return nil, err
				}
			}
			if state == "opened" {
				if branchTip == "" {
					branchTip, err = loopBranchHead(ctx, client, repository, token, source)
					if err != nil {
						return nil, err
					}
				}
				mr.SourceBranchHeadSHA = branchTip
			}
			out = append(out, mr)
		}
		more, err := mrListHasNext(headers, page, len(list))
		if err != nil {
			return nil, err
		}
		if !more {
			return out, nil
		}
	}
	return nil, errors.New("Codeup LOOP MR 查询超过分页上限，未完成核验")
}

// MRStatus accepts only the documented MR status, never a nested user state.
func MRStatus(status string) (string, error) {
	switch status {
	case "UNDER_DEV", "UNDER_REVIEW", "TO_BE_MERGED":
		return "opened", nil
	case "CLOSED":
		return "closed", nil
	case "MERGED":
		return "merged", nil
	default:
		return "", errors.New("Codeup MR API 未返回有效 status，未完成核验")
	}
}

func latestMRSource(ctx context.Context, client *http.Client, repository, token string, iid int) (string, error) {
	var patches []struct {
		CommitID string `json:"commitId"`
		Type     string `json:"relatedMergeItemType"`
		Version  int    `json:"versionNo"`
	}
	if _, err := request(ctx, client, token, http.MethodGet, repository+"/changeRequests/"+strconv.Itoa(iid)+"/diffs/patches", nil, &patches); err != nil {
		return "", err
	}
	version, head := 0, ""
	for _, patch := range patches {
		if patch.Type == "MERGE_TARGET" {
			continue
		}
		if patch.Type != "MERGE_SOURCE" || patch.Version <= 0 || !commitIDPattern.MatchString(patch.CommitID) {
			return "", errors.New("Codeup MR 源版本响应无效")
		}
		if patch.Version == version && patch.CommitID != head {
			return "", errors.New("Codeup MR 同一源版本的提交不一致")
		}
		if patch.Version > version {
			version, head = patch.Version, patch.CommitID
		}
	}
	if head == "" {
		return "", errors.New("Codeup MR 缺少可核验的源版本提交")
	}
	return head, nil
}

func loopBranchHead(ctx context.Context, client *http.Client, repository, token, source string) (string, error) {
	var branch struct {
		Name   string `json:"name"`
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if _, err := request(ctx, client, token, http.MethodGet, repository+"/branches/"+url.PathEscape(source), nil, &branch); err != nil {
		return "", err
	}
	if branch.Name != source || !commitIDPattern.MatchString(branch.Commit.ID) {
		return "", errors.New("Codeup LOOP 源分支或提交响应无效，未完成核验")
	}
	return branch.Commit.ID, nil
}
