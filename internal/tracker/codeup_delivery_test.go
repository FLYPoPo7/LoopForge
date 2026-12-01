package tracker

import (
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestCodeupRegistrationDoesNotUseGongfengStateSync(t *testing.T) {
	project := "codeup:codeup.aliyun.com/org/repo"
	store := &fakeMRDeliveryStore{pending: []domain.MRDeliveryState{{MRProject: project, MRIID: 7, State: "opened"}}}
	svc := NewService()
	// Even an available cached Gongfeng state must never classify a Codeup MR.
	svc.mrCache.Store(project+"#7", mrCacheEntry{state: "merged", at: time.Now()})
	svc.syncMRDeliveryStates(store)
	if len(store.updates) != 0 {
		t.Fatalf("Codeup row changed: %+v", store.updates)
	}
}
