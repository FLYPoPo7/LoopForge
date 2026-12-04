package codeup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"agentflow/internal/domain"
)

var organizationIDPattern = regexp.MustCompile(`^[a-fA-F0-9]{24}$`)
var explicitOrganizationIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// RepositoryAPI uses the central OpenAPI host only for the central Git host.
// Region instances use their access domain and omit organizations. The caller
// may supply a central organization ID when the clone path uses an alias.
func RepositoryAPI(host, path, organizationID string) (base, repository string, err error) {
	if _, _, ok := domain.CodeupMRProject(domain.MRProjectCodeup + host + "/" + path); !ok {
		return "", "", errors.New("无效的 Codeup 仓库地址")
	}
	identity, err := IdentityURL(host)
	if err != nil {
		return "", "", err
	}
	base = strings.TrimSuffix(identity, "/platform/user") + "/codeup"
	if host == "codeup.aliyun.com" {
		inferred := organizationID == ""
		if inferred {
			organizationID, _, _ = strings.Cut(path, "/")
		}
		if inferred && !organizationIDPattern.MatchString(organizationID) || !explicitOrganizationIDPattern.MatchString(organizationID) {
			return "", "", errors.New("请提供 Codeup 组织 ID（组织管理后台的基本信息），仓库别名不能代替组织 ID")
		}
		base += "/organizations/" + organizationID
	} else if organizationID != "" {
		return "", "", errors.New("Codeup Region 实例无需 organizationId")
	}
	return base, base + "/repositories/" + url.PathEscape(path), nil
}

type CreateMRInput struct {
	SourceBranch string `json:"sourceBranch"`
	TargetBranch string `json:"targetBranch"`
	Title        string `json:"title"`
	Description  string `json:"description,omitempty"`
}

func (in CreateMRInput) Validate() error {
	if strings.TrimSpace(in.SourceBranch) == "" || strings.TrimSpace(in.TargetBranch) == "" || in.SourceBranch == in.TargetBranch || strings.ContainsAny(in.SourceBranch+in.TargetBranch, "\r\n\x00") {
		return errors.New("请指定不同的源分支和目标分支")
	}
	if strings.TrimSpace(in.Title) == "" || utf8.RuneCountInString(in.Title) > 256 || utf8.RuneCountInString(in.Description) > 10000 {
		return errors.New("Codeup MR 标题须为 1–256 字符，描述不得超过 10000 字符")
	}
	return nil
}

type MergeRequest struct {
	AllRequirementsPass         *bool     `json:"allRequirementsPass"`
	ConflictCheckStatus         string    `json:"conflictCheckStatus"`
	SupportMergeFastForwardOnly bool      `json:"supportMergeFastForwardOnly"`
	CreatedAt                   time.Time `json:"createdAt"`
	Author                      struct {
		UserID string `json:"userId"`
	} `json:"author"`
	SourceHeadSHA       string `json:"-"`
	SourceBranchHeadSHA string `json:"-"`
	LocalID             int    `json:"localId"`
	Title               string `json:"title"`
	Description         string `json:"description"`
	WebURL              string `json:"webUrl"`
	DetailURL           string `json:"detailUrl"`
	SourceBranch        string `json:"sourceBranch"`
	TargetBranch        string `json:"targetBranch"`
	SourceProjectID     int64  `json:"sourceProjectId"`
	TargetProjectID     int64  `json:"targetProjectId"`
	Status              string `json:"status"`
	State               string `json:"state"`
}

// validated selects an actual MR link returned by Codeup. In live responses,
// webUrl may name the repository while detailUrl names the MR details page.
// Both candidates must pass the same host, repository and local-ID checks.
func (mr MergeRequest) validated(host, path string, id int64, in CreateMRInput) (MergeRequest, bool) {
	if mr.SourceProjectID != id || mr.TargetProjectID != id || mr.SourceBranch != in.SourceBranch || mr.TargetBranch != in.TargetBranch {
		return MergeRequest{}, false
	}
	for _, link := range []string{mr.DetailURL, mr.WebURL} {
		project, iid, actual, ok := domain.ParseDeliveryMRURL(link)
		if ok && project == domain.MRProjectCodeup+host+"/"+path && iid == mr.LocalID {
			mr.WebURL = actual
			return mr, true
		}
	}
	return MergeRequest{}, false
}

func (mr MergeRequest) opened() bool {
	state := mr.Status
	if state == "" {
		state = mr.State
	}
	return state == "UNDER_DEV" || state == "UNDER_REVIEW" || state == "TO_BE_MERGED"
}

// CreateOrFindMR is intentionally limited to same-repository MR creation.
// Only the caller-supplied controlled client sends the personal token. No raw
// error body or transport error (which could contain credentials) is returned.
func CreateOrFindMR(ctx context.Context, client *http.Client, host, path, organizationID, token string, in CreateMRInput) (MergeRequest, bool, error) {
	if err := in.Validate(); err != nil {
		return MergeRequest{}, false, err
	}
	base, repository, id, err := getRepository(ctx, client, host, path, organizationID, token)
	if err != nil {
		return MergeRequest{}, false, err
	}
	if mr, found, err := findOpenMR(ctx, client, base, host, path, token, id, in.SourceBranch, in.TargetBranch); err != nil || found {
		return mr, found, err
	}
	body, _ := json.Marshal(struct {
		CreateMRInput
		SourceProjectID int64 `json:"sourceProjectId"`
		TargetProjectID int64 `json:"targetProjectId"`
	}{in, id, id})
	var mr MergeRequest
	if _, err := request(ctx, client, token, http.MethodPost, repository+"/changeRequests", body, &mr); err != nil {
		return MergeRequest{}, false, err
	}
	validated, ok := mr.validated(host, path, id, in)
	if !ok || !validated.opened() {
		return MergeRequest{}, false, errors.New("Codeup 创建响应缺少有效 MR 地址、分支或标识；请先在 Codeup 核对结果")
	}
	return validated, false, nil
}

// Codeup can return the current page in x-next-page at the end (including
// an empty first page). x-total-pages is authoritative when present; never
// apply the page-length fallback while it says more pages remain.
func mrListHasNext(headers http.Header, page, count int) (bool, error) {
	invalid := errors.New("Codeup MR 分页信息无效，未创建新 MR")
	number := func(key string) (int, bool, error) {
		raw := strings.TrimSpace(headers.Get(key))
		if raw == "" {
			return 0, false, nil
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return 0, true, invalid
		}
		return n, true, nil
	}
	current, hasCurrent, err := number("x-page")
	if err != nil || hasCurrent && current != page {
		return false, invalid
	}
	pages, hasPages, err := number("x-total-pages")
	if err != nil {
		return false, invalid
	}
	if hasPages {
		if pages == 0 && page == 1 && count == 0 {
			return false, nil
		}
		if pages < page {
			return false, invalid
		}
		if pages == page {
			return false, nil
		}
	}
	next, hasNext, err := number("x-next-page")
	if err != nil {
		return false, invalid
	}
	if hasNext {
		if next == 0 && !hasPages {
			return false, nil
		}
		if next != page+1 {
			return false, invalid
		}
		return true, nil
	}
	if hasPages {
		return true, nil
	}
	perPage, hasPerPage, err := number("x-per-page")
	if err != nil || hasPerPage && perPage == 0 {
		return false, invalid
	}
	if !hasPerPage {
		perPage = 100
	}
	return count >= perPage, nil
}

func request(ctx context.Context, client *http.Client, token, method, endpoint string, body []byte, out any) (http.Header, error) {
	// A read retry shares one client timeout through response consumption.
	if method == http.MethodGet && client.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, client.Timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("无效的 Codeup MR 请求")
	}
	req.Header.Set("x-yunxiao-token", token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// Keep redirects closed even when a caller supplies another client.
	bounded := *client
	bounded.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := doMRRequest(&bounded, req)
	if err != nil {
		return nil, errors.New("Codeup MR 请求失败，请检查网络、API 主机授权；创建结果不确定时先核对已有 MR")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, fmt.Errorf("Codeup MR API 返回 HTTP %d，请检查个人令牌、仓库及合并请求权限", res.StatusCode)
	}
	bodyBytes, readErr := io.ReadAll(io.LimitReader(res.Body, (4<<20)+1))
	decoder := json.NewDecoder(bytes.NewReader(bodyBytes))
	if readErr != nil || len(bodyBytes) > 4<<20 || decoder.Decode(out) != nil || decoder.Decode(new(any)) != io.EOF {
		return nil, errors.New("Codeup MR API 响应无效；请先在 Codeup 核对结果")
	}
	return res.Header, nil
}
