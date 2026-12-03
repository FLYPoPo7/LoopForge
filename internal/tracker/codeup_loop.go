package tracker

import (
	"context"
	"errors"
	"time"

	"agentflow/internal/codeup"
	"agentflow/internal/domain"
)

func (s *Service) findCodeupBranchMRs(q domain.BranchMRQuery) ([]domain.DeliveryMR, error) {
	host, path, ok := domain.CodeupMRProject(q.RemoteProject)
	if !ok {
		return nil, errors.New("Codeup LOOP MR 仓库标识无效")
	}
	credentials, _ := s.projectAuth.(GitHTTPCredentialStore)
	store, _ := s.projectAuth.(MRDeliveryStore)
	if credentials == nil || store == nil || q.ResponsibleUserID <= 0 {
		return nil, errors.New("Codeup LOOP MR 缺少运行责任人的个人凭据归属")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	credential, found := credentials.GitHTTPCredentialForHost(ctx, q.ResponsibleUserID, host)
	if !found || credential.Host != host || credential.Platform != domain.GitPlatformCodeup || credential.Token == "" {
		return nil, errors.New("Codeup LOOP 责任人尚未配置此主机的个人令牌，未完成 MR 核验")
	}
	// Never use q.GitToken (the legacy GitHub token), a project owner or an MCP.
	list, err := codeup.BranchMRs(ctx, codeupDeliveryClient(store.PlatformGitHTTPSAddresses), host, path, credential.Token, q.SourceBranch, q.TargetBranch)
	if err != nil {
		return nil, err
	}
	out := make([]domain.DeliveryMR, 0, len(list))
	for _, mr := range list {
		state, err := codeup.MRStatus(mr.Status)
		if err != nil {
			return nil, err
		}
		out = append(out, domain.DeliveryMR{Project: q.RemoteProject, IID: mr.LocalID, URL: mr.WebURL, State: state, GongfengState: state, SourceBranch: mr.SourceBranch, TargetBranch: mr.TargetBranch, HeadSHA: mr.SourceHeadSHA, SourceBranchHeadSHA: mr.SourceBranchHeadSHA})
	}
	return out, nil
}
