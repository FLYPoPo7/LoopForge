package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"agentflow/internal/codeup"
	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
)

func (s *AgentToolSession) rememberCodeupOrganization(host, path, organization string) {
	if organization == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.codeupOrganizations == nil {
		s.codeupOrganizations = map[string]string{}
	}
	s.codeupOrganizations[host+"/"+path] = organization
}

func (s *AgentToolSession) codeupOrganization(host, path string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.codeupOrganizations[host+"/"+path]
}

func (h *assistantHandlers) workspaceCodeupMRs(ctx context.Context, client *http.Client, s *AgentToolSession, cred domain.GitHTTPCredentialSecret, repos []string, headsByRepository map[string]map[string]bool, since time.Time) ([]workspacePull, error) {
	if s.ExecMode.ReadOnly {
		return nil, nil
	}
	out := []workspacePull{}
	for _, path := range repos {
		heads := headsByRepository[path]
		if len(heads) == 0 {
			continue
		}
		list, err := codeup.WorkspaceMRs(ctx, client, cred.Host, path, s.codeupOrganization(cred.Host, path), cred.Token, since, heads, turnDeliveryPullsMax)
		if err != nil {
			return nil, err
		}
		for _, mr := range list {
			p := workspacePull{Number: mr.LocalID, URL: mr.WebURL, Title: mr.Title, Body: mr.Description, State: "opened", CreatedAt: mr.CreatedAt, mergeRequest: true}
			p.Head.SHA, p.Base.Ref, p.sourceBranch = mr.SourceHeadSHA, mr.TargetBranch, mr.SourceBranch
			out = append(out, p)
		}
	}
	return out, nil
}

func hasCodeupTurnDelivery(pulls []workspacePull) bool {
	for _, p := range pulls {
		project, _, _, ok := domain.ParseDeliveryMRURL(p.URL)
		if ok && strings.HasPrefix(project, domain.MRProjectCodeup) {
			return true
		}
	}
	return false
}

// Repair only this workspace's partially registered Codeup delivery. Other
// tracked requirements and the existing GitHub/GitLab deduplication stay intact.
func (h *assistantHandlers) codeupTurnDeliveryNeedsRepair(run domain.Run, p workspacePull, row domain.MRDeliveryState) bool {
	project, _, _, ok := domain.ParseDeliveryMRURL(p.URL)
	if !ok || !strings.HasPrefix(project, domain.MRProjectCodeup) || row.IssueID == "" || row.IssueID != run.ExecutionContext.IssueID {
		return false
	}
	issue, ok := h.repo.Issue(row.IssueID)
	if !ok || issue.ProjectID != run.ExecutionContext.ProjectID {
		return false
	}
	for _, mr := range issue.DeliveryMRList() {
		if domain.SameGongfengMR(mr.URL, p.URL) && mr.SourceBranch == "" && p.sourceBranch != "" {
			return true
		}
	}
	return !issue.HasDeliveryMR(p.URL) || row.State != "opened" || row.TargetBranch != p.Base.Ref
}

func codeupTurnDeliveryFailure(pulls []workspacePull) string {
	if !hasCodeupTurnDelivery(pulls) {
		return ""
	}
	return "Codeup MR 已核验，但自动交付登记未完成；无需重新创建 MR，可在原工作区查询该 MR 后重试登记。"
}

func (h *assistantHandlers) finishCodeupTurnDeliveries(pulls []workspacePull, issue domain.Issue, created bool) (string, error) {
	if !hasCodeupTurnDelivery(pulls) {
		return "", nil
	}
	links := []string{}
	for _, p := range pulls {
		links = append(links, p.link())
		project, iid, _, _ := domain.ParseDeliveryMRURL(p.URL)
		if strings.HasPrefix(project, domain.MRProjectCodeup) {
			if err := h.repo.UpdateMRDeliveryState(project, iid, "opened", p.Base.Ref, time.Time{}, time.Now().UTC()); err != nil {
				return "", err
			}
		}
	}
	prefix := "已把"
	if created {
		prefix = "已新建需求并把"
	}
	return fmt.Sprintf("%s %s 自动登记到需求 %s「%s」。Codeup MR 状态同步暂未接入。", prefix, strings.Join(links, "、"), issue.ID, truncateRunes(issue.Title, 60)), nil
}

// A normal, verified turn scan may fill metadata missing from an older
// delivery. Never overwrite recorded branch history or touch other providers.
func fillCodeupDeliverySource(list []domain.DeliveryMR, verified domain.DeliveryMR) {
	if !strings.HasPrefix(verified.Project, domain.MRProjectCodeup) || verified.SourceBranch == "" {
		return
	}
	for i := range list {
		if list[i].SourceBranch == "" && domain.SameGongfengMR(list[i].URL, verified.URL) {
			list[i].SourceBranch = verified.SourceBranch
		}
	}
}

// Commit evidence is scoped to the checkout's remote repository. A matching
// commit in a different checkout does not make this repository a delivery.
func codeupCheckoutHeads(checkouts []gitwork.Checkout, host string) map[string]map[string]bool {
	byRepository := map[string]map[string]bool{}
	for _, checkout := range checkouts {
		for _, remote := range checkout.Remotes {
			remoteHost, path, ok := remoteRepository(remote)
			if !ok || remoteHost != host {
				continue
			}
			if byRepository[path] == nil {
				byRepository[path] = map[string]bool{}
			}
			for _, head := range checkout.Heads {
				byRepository[path][head] = true
			}
		}
	}
	return byRepository
}
