package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"agentflow/internal/codeup"
	"agentflow/internal/domain"
	"agentflow/internal/gitegress"

	"github.com/gin-gonic/gin"
)

var issueCodeupMRClient = gitegress.Client

func (h issuesHandlers) selectedCodeupMR(issue domain.Issue, index int) (domain.DeliveryMR, domain.Repository, error) {
	list := issue.DeliveryMRList()
	if index < 0 || index >= len(list) {
		return domain.DeliveryMR{}, domain.Repository{}, errors.New("交付 MR 不存在，请刷新需求")
	}
	mr := list[index]
	host, path, ok := domain.CodeupMRProject(mr.Project)
	if !ok {
		return mr, domain.Repository{}, errors.New("请选择已登记的 Codeup MR")
	}
	project, iid, _, ok := domain.ParseDeliveryMRURL(mr.URL)
	if !ok || project != mr.Project || iid != mr.IID {
		return mr, domain.Repository{}, errors.New("交付 MR 地址或编号无效")
	}
	var matches []domain.Repository
	for _, r := range h.repo.Repositories() {
		if r.ProjectID != issue.ProjectID || mr.RepositoryID != "" && r.ID != mr.RepositoryID {
			continue
		}
		rh, rp, valid := remoteRepository(r.CloneURL)
		if valid && rh == host && rp == path {
			matches = append(matches, r)
		}
	}
	if len(matches) != 1 {
		return mr, domain.Repository{}, errors.New("Codeup MR 的项目仓库缺失或不唯一，请核对仓库配置")
	}
	return mr, matches[0], nil
}
func (h issuesHandlers) codeupIssueMR(c *gin.Context, issue domain.Issue) {
	// Fixed UI operations require an actual actor, even in anonymous deployments.
	user, ok := h.requestUser(c.Request, true)
	if !ok || user.ID <= 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录并配置自己的 Codeup 个人令牌"})
		return
	}
	if !h.requireProjectWriter(c, issue.ProjectID) {
		return
	}
	index, err := strconv.Atoi(c.Param("mrIndex"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "MR 选择无效"})
		return
	}
	mr, repository, err := h.selectedCodeupMR(issue, index)
	if err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		return
	}
	host, path, _ := domain.CodeupMRProject(mr.Project)
	credential, found := h.repo.GitHTTPCredentialForHost(c.Request.Context(), user.ID, host)
	if !found || credential.Host != host || credential.Platform != domain.GitPlatformCodeup || credential.Token == "" {
		c.JSON(http.StatusForbidden, gin.H{"error": "当前账号尚未配置此主机的 Codeup 个人令牌"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 60*time.Second)
	defer cancel()
	c.Header("Cache-Control", "private, no-store")
	client := issueCodeupMRClient(h.repo.PlatformGitHTTPSAddresses)
	if c.Request.Method == http.MethodGet {
		review, err := codeup.ReviewMR(ctx, client, host, path, credential.Token, mr.IID)
		if err != nil {
			issueCodeupError(c, err)
			return
		}
		if !sameCodeupDeliveryBranches(mr, review) {
			c.JSON(http.StatusConflict, gin.H{"error": "远端 MR 与登记分支不符，请刷新核对"})
			return
		}
		response := gin.H{"review": review, "repositoryName": repository.Name, "actorId": user.ID}
		states := h.repo.MRDeliveryStatesMap([]domain.MRDeliveryKey{{Project: mr.Project, IID: mr.IID}})
		registered, found := states[domain.MRDeliveryKey{Project: mr.Project, IID: mr.IID}]
		if !found || registered.IssueID != issue.ID || !domain.SameGongfengMR(registered.MRURL, mr.URL) {
			review.CanMerge = false
			review.BlockedReason = "MR 没有匹配的交付登记，请先核对需求关联"
			response["review"] = review
		}
		if review.State == "merged" {
			h.observeCodeupUIMerge(response, issue, mr, review)
		}
		c.JSON(http.StatusOK, response)
		return
	}
	var in struct {
		codeup.MergeReviewedInput
		ActorID int64 `json:"actorId"`
	}
	if !decode(c, &in) {
		return
	}
	if in.ActorID != user.ID {
		c.JSON(http.StatusConflict, gin.H{"error": "登录账号已变化，请重新查看 MR 并确认"})
		return
	}
	if in.Expected.IID != mr.IID || in.Expected.URL != mr.URL || !sameCodeupDeliveryBranches(mr, codeup.MRReview{ReviewIdentity: in.Expected}) {
		c.JSON(http.StatusConflict, gin.H{"error": "MR 或分支关联已变化，请刷新重新确认"})
		return
	}
	// No merge endpoint can be used to register an MR or borrow its registrar's key.
	states := h.repo.MRDeliveryStatesMap([]domain.MRDeliveryKey{{Project: mr.Project, IID: mr.IID}})
	row, exists := states[domain.MRDeliveryKey{Project: mr.Project, IID: mr.IID}]
	if !exists || row.IssueID != issue.ID || !domain.SameGongfengMR(row.MRURL, mr.URL) {
		c.JSON(http.StatusConflict, gin.H{"error": "MR 登记关联已变化，请刷新需求"})
		return
	}
	latest, ok := h.repo.Issue(issue.ID)
	if !ok || latest.ProjectID != issue.ProjectID {
		c.JSON(http.StatusConflict, gin.H{"error": "需求归属已变化，请刷新"})
		return
	}
	selected, _, err := h.selectedCodeupMR(latest, index)
	if err != nil || selected.Project != mr.Project || selected.IID != mr.IID || selected.URL != mr.URL || !sameCodeupDeliveryBranches(selected, codeup.MRReview{ReviewIdentity: in.Expected}) {
		c.JSON(http.StatusConflict, gin.H{"error": "需求 MR 列表已变化，请刷新"})
		return
	}
	result, err := codeup.MergeReviewedMR(ctx, client, host, path, credential.Token, in.MergeReviewedInput)
	if err != nil {
		issueCodeupError(c, err)
		return
	}
	response := gin.H{"review": result.Review, "merged": result.Merged, "alreadyMerged": result.AlreadyMerged, "message": result.Message, "deliverySynced": false}
	if result.Merged {
		h.observeCodeupUIMerge(response, issue, mr, result.Review)
	}

	c.JSON(http.StatusOK, response)
}

// A refresh can recover local observation after a successful but uncertain write.
// It neither registers an MR nor performs a remote write.
func (h issuesHandlers) observeCodeupUIMerge(response gin.H, issue domain.Issue, mr domain.DeliveryMR, review codeup.MRReview) {
	observed := mr
	observed.TargetBranch, observed.SourceBranch = review.TargetBranch, review.SourceBranch
	response["deliverySynced"] = false
	if err := h.repo.ApplyCodeupIssueMRMerge(issue.ID, issue.ProjectID, observed, time.Now().UTC()); err != nil {
		response["message"] = "远端 MR 已合入，本地交付同步尚未完成，请刷新需求稍后核对"
		return
	}
	response["deliverySynced"] = true
	if current, found := h.repo.Issue(issue.ID); found {
		response["issue"] = current
	}
}

func sameCodeupDeliveryBranches(mr domain.DeliveryMR, r codeup.MRReview) bool {
	return (mr.SourceBranch == "" || mr.SourceBranch == r.SourceBranch) && (mr.TargetBranch == "" || mr.TargetBranch == r.TargetBranch)
}
func issueCodeupError(c *gin.Context, err error) {
	status := http.StatusBadGateway
	if errors.Is(err, codeup.ErrInvalidMergeInput) {
		status = http.StatusBadRequest
	}
	if errors.Is(err, codeup.ErrReviewChanged) || errors.Is(err, codeup.ErrMergeBlocked) {
		status = http.StatusConflict
	}
	// Adapter diagnostics never contain token values or remote response bodies.
	c.JSON(status, gin.H{"error": strings.TrimSpace(err.Error())})
}
