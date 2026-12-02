package tracker

import (
	"context"
	"errors"
	"time"

	"agentflow/internal/codeup"
	"agentflow/internal/domain"
	"agentflow/internal/gitegress"
)

var codeupDeliveryClient = gitegress.Client

// Codeup uses only the registering user's personal credential for this host.
// Missing credentials and failed/invalid reads leave the row unchecked so a
// later sync can retry; no project-owner or Gongfeng fallback is allowed.
func (s *Service) refreshCodeupDelivery(store MRDeliveryStore, row domain.MRDeliveryState) error {
	host, path, valid := domain.CodeupMRProject(row.MRProject)
	if !valid || row.MRIID <= 0 {
		return errors.New("Codeup 交付记录的仓库或 MR 编号无效")
	}
	credentials, _ := s.projectAuth.(GitHTTPCredentialStore)
	if credentials == nil || row.RegisteredBy <= 0 {
		return errors.New("Codeup 交付记录缺少登记人凭据归属，未更新状态")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	credential, found := credentials.GitHTTPCredentialForHost(ctx, row.RegisteredBy, host)
	if !found || credential.Platform != domain.GitPlatformCodeup || credential.Host != host || credential.Token == "" {
		return errors.New("Codeup 交付登记人尚未配置此主机的个人令牌，未更新状态")
	}
	state, target, err := codeup.GetDeliveryState(ctx, codeupDeliveryClient(store.PlatformGitHTTPSAddresses), host, path, credential.Token, row.MRIID)
	if err != nil {
		return err
	}
	return store.UpdateMRDeliveryState(row.MRProject, row.MRIID, state, target, time.Time{}, time.Now().UTC())
}
