package codeup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

var ErrInvalidMergeInput = errors.New("合并确认参数无效")
var ErrReviewChanged = errors.New("MR 或分支提交已变化，请刷新并重新确认")
var ErrMergeBlocked = errors.New("MR 尚不满足合并条件")

// ReviewIdentity binds the confirmation to a repository, branch pair and commits.
// Codeup's documented merge API has no atomic expected-SHA parameter. We re-read
// immediately before POST; the remote service remains responsible for its rules.
type ReviewIdentity struct {
	RepositoryID int64  `json:"repositoryId"`
	IID          int    `json:"iid"`
	URL          string `json:"url"`
	SourceBranch string `json:"sourceBranch"`
	TargetBranch string `json:"targetBranch"`
	SourceCommit string `json:"sourceCommit"`
	TargetCommit string `json:"targetCommit"`
}
type ReviewDiff struct {
	OldPath     string `json:"oldPath"`
	NewPath     string `json:"newPath"`
	Diff        string `json:"diff"`
	IsBinary    bool   `json:"isBinary"`
	NewFile     bool   `json:"newFile"`
	DeletedFile bool   `json:"deletedFile"`
	RenamedFile bool   `json:"renamedFile"`
}
type ReviewCommit struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}
type MRReview struct {
	ReviewIdentity
	Title              string         `json:"title"`
	Description        string         `json:"description"`
	State              string         `json:"state"`
	ConflictStatus     string         `json:"conflictStatus"`
	RequirementsPassed bool           `json:"requirementsPassed"`
	CanMerge           bool           `json:"canMerge"`
	BlockedReason      string         `json:"blockedReason"`
	SupportsFFOnly     bool           `json:"supportsFFOnly"`
	Diffs              []ReviewDiff   `json:"diffs"`
	Commits            []ReviewCommit `json:"commits"`
	ChangesAvailable   bool           `json:"changesAvailable"`
}

func reviewMR(ctx context.Context, client *http.Client, host, path, token string, iid int, changes bool) (MRReview, error) {
	org, err := deliveryOrganizationID(host, path)
	if err != nil {
		return MRReview{}, err
	}
	mr, err := GetMR(ctx, client, host, path, org, token, iid)
	if err != nil {
		return MRReview{}, err
	}
	state, err := MRStatus(mr.Status)
	if err != nil {
		return MRReview{}, err
	}
	base, _, err := RepositoryAPI(host, path, org)
	if err != nil {
		return MRReview{}, err
	}
	repository := base + "/repositories/" + strconv.FormatInt(mr.SourceProjectID, 10)
	r := MRReview{ReviewIdentity: ReviewIdentity{RepositoryID: mr.SourceProjectID, IID: iid, URL: mr.WebURL, SourceBranch: mr.SourceBranch, TargetBranch: mr.TargetBranch}, Title: mr.Title, Description: mr.Description, State: state, ConflictStatus: mr.ConflictCheckStatus, RequirementsPassed: mr.AllRequirementsPass != nil && *mr.AllRequirementsPass, SupportsFFOnly: mr.SupportMergeFastForwardOnly, Diffs: []ReviewDiff{}, Commits: []ReviewCommit{}}
	if state == "closed" {
		r.BlockedReason = "MR 已关闭"
		return r, nil
	}
	r.SourceCommit, err = latestMRSource(ctx, client, repository, token, iid)
	if err != nil {
		return MRReview{}, err
	}
	if state == "merged" {
		r.BlockedReason = "MR 已合入"
		return r, nil
	}
	source, err := loopBranchHead(ctx, client, repository, token, mr.SourceBranch)
	if err != nil {
		return MRReview{}, err
	}
	if source != r.SourceCommit {
		return MRReview{}, ErrReviewChanged
	}
	r.TargetCommit, err = loopBranchHead(ctx, client, repository, token, mr.TargetBranch)
	if err != nil {
		return MRReview{}, err
	}
	switch {
	case mr.ConflictCheckStatus != "NO_CONFLICT":
		r.BlockedReason = "冲突检查未通过或尚未完成"
	case mr.AllRequirementsPass == nil:
		r.BlockedReason = "Codeup 未返回完整合并检查结果"
	case !*mr.AllRequirementsPass:
		r.BlockedReason = "评审或检查项尚未通过"
	default:
		r.CanMerge = true
	}
	if !changes {
		return r, nil
	}
	var comparison struct {
		Diffs   []ReviewDiff   `json:"diffs"`
		Commits []ReviewCommit `json:"commits"`
	}
	q := url.Values{"from": {r.TargetCommit}, "to": {r.SourceCommit}, "straight": {"false"}}
	if _, err = request(ctx, client, token, http.MethodGet, repository+"/compares?"+q.Encode(), nil, &comparison); err != nil {
		return MRReview{}, err
	}
	if comparison.Diffs == nil || comparison.Commits == nil {
		return MRReview{}, errors.New("Codeup 变更响应不完整，未加载评审内容")
	}
	for _, d := range comparison.Diffs {
		if d.NewPath == "" && d.OldPath == "" {
			return MRReview{}, errors.New("Codeup 变更文件路径无效")
		}
	}
	for _, c := range comparison.Commits {
		if !commitIDPattern.MatchString(c.ID) {
			return MRReview{}, errors.New("Codeup 变更提交无效")
		}
	}
	r.Diffs, r.Commits, r.ChangesAvailable = comparison.Diffs, comparison.Commits, true
	return r, nil
}
func ReviewMR(ctx context.Context, client *http.Client, host, path, token string, iid int) (MRReview, error) {
	return reviewMR(ctx, client, host, path, token, iid, true)
}

type MergeReviewedInput struct {
	Expected     ReviewIdentity `json:"expected"`
	MergeType    string         `json:"mergeType"`
	MergeMessage string         `json:"mergeMessage"`
	Confirmed    bool           `json:"confirmed"`
}
type MergeReviewedResult struct {
	Review        MRReview `json:"review"`
	Merged        bool     `json:"merged"`
	AlreadyMerged bool     `json:"alreadyMerged"`
	Message       string   `json:"message"`
}

// Never retry a write: a timeout or invalid response can follow a remote merge.
// The user can refresh; an already-merged retry performs only reads.
func MergeReviewedMR(ctx context.Context, client *http.Client, host, path, token string, in MergeReviewedInput) (MergeReviewedResult, error) {
	if !in.Confirmed {
		return MergeReviewedResult{}, fmt.Errorf("%w：请先确认本次 MR 合并", ErrInvalidMergeInput)
	}
	if in.MergeType != "no-fast-forward" && in.MergeType != "ff-only" && in.MergeType != "squash" && in.MergeType != "rebase" {
		return MergeReviewedResult{}, fmt.Errorf("%w：不支持的合并方式", ErrInvalidMergeInput)
	}
	if utf8.RuneCountInString(in.MergeMessage) > 10000 || strings.ContainsRune(in.MergeMessage, '\x00') {
		return MergeReviewedResult{}, fmt.Errorf("%w：合并提交说明无效", ErrInvalidMergeInput)
	}
	expected := in.Expected
	if expected.RepositoryID <= 0 || expected.IID <= 0 || expected.URL == "" || expected.SourceBranch == "" || expected.TargetBranch == "" || !commitIDPattern.MatchString(expected.SourceCommit) || !commitIDPattern.MatchString(expected.TargetCommit) {
		return MergeReviewedResult{}, fmt.Errorf("%w：缺少已查看的 MR 与分支提交，请刷新", ErrInvalidMergeInput)
	}
	r, err := reviewMR(ctx, client, host, path, token, expected.IID, false)
	if err != nil {
		return MergeReviewedResult{}, err
	}
	same := r.RepositoryID == expected.RepositoryID && r.IID == expected.IID && r.URL == expected.URL && r.SourceBranch == expected.SourceBranch && r.TargetBranch == expected.TargetBranch
	if !same {
		return MergeReviewedResult{}, ErrReviewChanged
	}
	if r.State == "merged" {
		return MergeReviewedResult{Review: r, Merged: true, AlreadyMerged: true, Message: "MR 已合入，本次未重复提交合并"}, nil
	}
	if r.ReviewIdentity != expected {
		return MergeReviewedResult{}, ErrReviewChanged
	}
	if !r.CanMerge {
		return MergeReviewedResult{}, fmt.Errorf("%w：%s", ErrMergeBlocked, r.BlockedReason)
	}
	if in.MergeType == "ff-only" && !r.SupportsFFOnly {
		return MergeReviewedResult{}, fmt.Errorf("%w：此 MR 不支持仅快进合并", ErrMergeBlocked)
	}
	org, err := deliveryOrganizationID(host, path)
	if err != nil {
		return MergeReviewedResult{}, err
	}
	base, _, err := RepositoryAPI(host, path, org)
	if err != nil {
		return MergeReviewedResult{}, err
	}
	// Preserve the source branch. No force, approval override or automatic merge.
	body, _ := json.Marshal(struct {
		MergeType          string `json:"mergeType"`
		MergeMessage       string `json:"mergeMessage,omitempty"`
		RemoveSourceBranch bool   `json:"removeSourceBranch"`
	}{in.MergeType, in.MergeMessage, false})
	endpoint := base + "/repositories/" + strconv.FormatInt(r.RepositoryID, 10) + "/changeRequests/" + strconv.Itoa(r.IID) + "/merge"
	var response MergeRequest
	if _, err = request(ctx, client, token, http.MethodPost, endpoint, body, &response); err != nil {
		return MergeReviewedResult{}, fmt.Errorf("合并结果未确认，请刷新状态后再决定是否重试：%w", err)
	}
	r.CanMerge = false
	// Only an independent exact-ID GET can confirm the write's result.
	after, err := GetMR(ctx, client, host, path, org, token, r.IID)
	if err != nil {
		return MergeReviewedResult{Review: r, Message: "合并请求已提交，远端结果尚未确认，请刷新状态"}, nil
	}
	if after.SourceProjectID != r.RepositoryID || after.TargetProjectID != r.RepositoryID || after.SourceBranch != r.SourceBranch || after.TargetBranch != r.TargetBranch || after.WebURL != r.URL {
		return MergeReviewedResult{}, errors.New("合并请求已提交，但返回的 MR 归属变化，请刷新核对")
	}
	state, err := MRStatus(after.Status)
	if err != nil {
		return MergeReviewedResult{Review: r, Message: "合并请求已提交，远端状态无效，请刷新核对"}, nil
	}
	r.State = state
	r.CanMerge = false
	if state != "merged" {
		return MergeReviewedResult{Review: r, Message: "合并请求已提交，等待 Codeup 确认结果，请刷新状态"}, nil
	}
	return MergeReviewedResult{Review: r, Merged: true, Message: "MR 已合入"}, nil
}
