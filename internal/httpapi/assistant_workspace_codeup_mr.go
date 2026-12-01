package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"agentflow/internal/codeup"
	"agentflow/internal/domain"
	"agentflow/internal/gitegress"
)

const workspaceCodeupMRToolName = "workbench_codeup_merge_request"

var workspaceCodeupMRTool = agentToolDescriptor{
	Name: workspaceCodeupMRToolName, Kind: "workspace",
	Description: "查询或创建 Codeup MR。必须明确 action：get 按 mrIid 只读查询；find 按 sourceBranch、targetBranch 只读查找开放 MR，找不到返回 found=false；create 才允许创建，并在已有同分支开放 MR 时复用。查询绝不回退创建。本工具不关联需求或登记交付；项目工作区交付由平台在回合结束时核验并自动登记。使用本轮发言人的个人凭据。",
	InputSchema: json.RawMessage(`{"type":"object","properties":{"action":{"type":"string","enum":["get","find","create"]},"repositoryId":{"type":"string","description":"当前项目登记的仓库 ID"},"mrIid":{"type":"integer","minimum":1,"description":"get 必填的 MR 编号"},"sourceBranch":{"type":"string","description":"find、create 必填"},"targetBranch":{"type":"string","description":"find、create 必填"},"title":{"type":"string","description":"create 必填"},"description":{"type":"string","description":"create 可选"},"organizationId":{"type":"string","description":"中心版组织 ID；克隆地址首段为组织 ID 时可省略，Region 版不填"}},"required":["action","repositoryId"],"additionalProperties":false}`),
}

var codeupMRClient = gitegress.Client

func (h *agentToolGateway) callWorkspaceCodeupMR(ctx context.Context, s *AgentToolSession, run domain.Run, args map[string]any) (string, error) {
	if s.Mode != AgentToolAssistant || s.RuntimeMode != domain.AssistantModeWorkspace || s.ProjectID == "" || s.RunID != "" || !run.IsWorkspace() || !h.mayUseWorkspace(s, run) || !h.nativeToolTurnActive(ctx, s) {
		return "", errAgentToolForbidden
	}
	value := func(key string) string { v, _ := args[key].(string); return strings.TrimSpace(v) }
	action := value("action")
	allowed := map[string]bool{"action": true, "repositoryId": true, "organizationId": true}
	switch action {
	case "get":
		allowed["mrIid"] = true
	case "find":
		allowed["sourceBranch"], allowed["targetBranch"] = true, true
	case "create":
		if s.ExecMode.ReadOnly {
			return "", errAgentToolForbidden
		}
		allowed["sourceBranch"], allowed["targetBranch"], allowed["title"], allowed["description"] = true, true, true, true
	default:
		return "", errors.New("请明确 Codeup MR action：get、find 或 create")
	}
	for k, v := range args {
		if !allowed[k] {
			return "", errors.New("参数不适用于本次 Codeup MR action")
		}
		if k != "mrIid" {
			if _, ok := v.(string); !ok {
				return "", errors.New("Codeup MR 参数必须为字符串")
			}
		}
	}
	iid := 0
	if action == "get" {
		raw, err := json.Marshal(args["mrIid"])
		if err != nil || string(raw) == "null" || json.Unmarshal(raw, &iid) != nil || iid <= 0 {
			return "", errors.New("Codeup MR 编号必须为正整数")
		}
	}
	in := codeup.CreateMRInput{SourceBranch: value("sourceBranch"), TargetBranch: value("targetBranch"), Title: value("title"), Description: value("description")}
	if action == "create" {
		if err := in.Validate(); err != nil {
			return "", err
		}
	}
	repository, ok := h.repo.Repository(value("repositoryId"))
	if !ok || repository.ProjectID != s.ProjectID {
		return "", errors.New("请选择当前项目登记的 Codeup 仓库")
	}
	host, path, ok := remoteRepository(repository.CloneURL)
	if !ok {
		return "", errors.New("Codeup 仓库需要有效的克隆地址")
	}
	cred, ok := h.repo.GitHTTPCredentialForHost(ctx, s.UserID, host)
	if !ok || cred.Platform != domain.GitPlatformCodeup || cred.Token == "" {
		return "", errors.New("本轮发言人尚未配置此主机的 Codeup 个人令牌")
	}
	apiBase, _, err := codeup.RepositoryAPI(host, path, value("organizationId"))
	if err != nil {
		return "", err
	}
	gitSecretRedactions.add(cred.GitUsername(), cred.Token)
	if action == "create" {
		if err := h.approveCodeupMR(ctx, s, map[string]any{"action": action, "repositoryId": repository.ID, "repository": "https://" + host + "/" + path, "apiBase": apiBase, "sourceBranch": in.SourceBranch, "targetBranch": in.TargetBranch, "title": in.Title, "description": in.Description}); err != nil {
			return "", err
		}
		if !h.nativeToolTurnActive(ctx, s) {
			return "", errAgentToolForbidden
		}
	}
	callCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	client := codeupMRClient(h.repo.PlatformGitHTTPSAddresses)
	var mr codeup.MergeRequest
	found, reused := true, false
	switch action {
	case "get":
		mr, err = codeup.GetMR(callCtx, client, host, path, value("organizationId"), cred.Token, iid)
	case "find":
		mr, found, err = codeup.FindMR(callCtx, client, host, path, value("organizationId"), cred.Token, in.SourceBranch, in.TargetBranch)
	case "create":
		mr, reused, err = codeup.CreateOrFindMR(callCtx, client, host, path, value("organizationId"), cred.Token, in)
	}
	if err != nil {
		return "", err
	}
	s.rememberGitCredential(host, cred.Platform, cred.GitUsername(), cred.Token)
	s.rememberCodeupOrganization(host, path, value("organizationId"))
	result := map[string]any{"action": action, "found": found}
	if found {
		state := mr.Status
		if state == "" {
			state = mr.State
		}
		result["mr"] = map[string]any{"iid": mr.LocalID, "url": mr.WebURL, "sourceBranch": mr.SourceBranch, "targetBranch": mr.TargetBranch, "title": mr.Title, "description": mr.Description, "state": state}
	}
	if action == "create" {
		result["reused"] = reused
	}
	raw, _ := json.Marshal(result)
	return string(raw), nil
}

// Only create uses the existing external-write approval mechanism. Queries
// never invoke approval or delivery bookkeeping.
func (h *agentToolGateway) approveCodeupMR(ctx context.Context, s *AgentToolSession, args map[string]any) error {
	description := "创建 Codeup MR（已有相同源/目标分支的开放 MR 时复用）"
	if s.ExecMode.ReadOnly {
		return errAgentToolForbidden
	}
	if s.ExecMode.AutoWrite && !s.ExecMode.ReviewWrites {
		return nil
	}
	if s.ExecMode.ReviewWrites {
		review := reviewAssistantAction(withApprovalActionSource(withAssistantApprovalReviewer(ctx, s.approvalReviewer), approvalSourceExternalMCP), workspaceCodeupMRToolName, description, args)
		if review.allows() {
			return nil
		}
		return errors.New(nativeReviewRefusal(review))
	}
	generation := ""
	if s.ctx != nil {
		generation = assistantControlScopeFrom(s.ctx).GenerationID
	}
	if generation == "" || s.ChatSessionID == "" || s.ChatOwnerID == 0 || !h.nativeToolTurnActive(ctx, s) {
		return errors.New("Codeup MR 创建缺少有效的会话审批上下文，操作未执行")
	}
	id, err := newAgentToolSessionToken()
	if err != nil {
		return errors.New("无法创建 Codeup MR 审批请求")
	}
	phase := nativeApprovalPhase(s.Token)
	raw, _ := json.Marshal(args)
	item := domain.AssistantNativeApproval{ID: id, GenerationID: generation, ActorID: s.UserID, Tool: workspaceCodeupMRToolName, Summary: description, Input: redactNativeApprovalInput(raw, s.User)}
	if err := h.repo.CreateNativeApproval(s.ChatOwnerID, s.ChatSessionID, phase, item); err != nil {
		return errors.New("无法保存 Codeup MR 审批请求，操作未执行")
	}
	defer h.repo.ReleaseNativeApproval(s.ChatOwnerID, s.ChatSessionID, generation, phase, id)
	if s.Notify != nil {
		s.Notify("native_approval", map[string]string{"id": id})
	}
	wait, cancel := context.WithTimeout(ctx, nativeApprovalWait)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		if !h.nativeToolTurnActive(wait, s) {
			return errors.New("Codeup MR 审批已取消或失效，操作未执行")
		}
		current, ok := h.repo.NativeApproval(s.ChatOwnerID, s.ChatSessionID, id)
		if !ok || current.GenerationID != generation {
			return errors.New("Codeup MR 审批已失效，操作未执行")
		}
		switch current.Decision {
		case "allow":
			return nil
		case "deny":
			return errors.New("用户拒绝了本次 Codeup MR 创建，操作未执行；不要换一种方式重试")
		}
		select {
		case <-wait.Done():
		case <-ticker.C:
		}
	}
}

func codeupRepositoryForMRProject(repos []domain.Repository, project string) (domain.Repository, bool) {
	host, path, ok := domain.CodeupMRProject(project)
	if ok {
		for _, r := range repos {
			if rh, rp, ok := remoteRepository(r.CloneURL); ok && rh == host && rp == path {
				return r, true
			}
		}
	}
	return domain.Repository{}, false
}

// Keep the workspace gateway closed to writes in read-only mode, while this
// tool's two explicit query actions remain available.
func codeupMRReadAction(name string, args map[string]any) bool {
	if name != workspaceCodeupMRToolName {
		return false
	}
	action, _ := args["action"].(string)
	return action == "get" || action == "find"
}
