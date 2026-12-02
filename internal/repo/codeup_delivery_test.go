package repo

import (
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestCodeupTerminalRefreshDoesNotChangeOtherHosts(t *testing.T) {
	st, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	for _, tc := range []struct {
		project, state, target string
		want                   bool
	}{
		{"codeup:codeup.aliyun.com/org/repo", "merged", "release", false},
		{"codeup:codeup.aliyun.com/org/repo", "merged", "", true},
		{"codeup:codeup.aliyun.com/org/repo", "closed", "release", false},
		{"codeup:codeup.aliyun.com/org/repo", "opened", "release", true},
		{"github:org/repo", "merged", "main", true},
		{"gitlab:gitlab.example.com/org/repo", "merged", "main", true},
		{"org/repo", "merged", "master", true},
	} {
		t.Run(tc.project+tc.state+tc.target, func(t *testing.T) {
			if err := st.EnsureMRDeliveryState(tc.project, 1, "", ""); err != nil {
				t.Fatal(err)
			}
			checked := time.Now().Add(-10 * time.Minute)
			if err := st.UpdateMRDeliveryState(tc.project, 1, tc.state, tc.target, time.Time{}, checked); err != nil {
				t.Fatal(err)
			}
			pending, err := st.MRDeliveryStatesNeedingRefresh(time.Now())
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, row := range pending {
				if row.MRProject == tc.project && row.MRIID == 1 {
					found = true
				}
			}
			if found != tc.want {
				t.Fatalf("pending=%+v want present=%v", pending, tc.want)
			}
		})
	}
}

func TestCodeupDeliveryBranchesMatchHTTPSAndSSHRepository(t *testing.T) {
	for _, clone := range []string{"https://codeup.example.com/team/repo.git", "git@codeup.example.com:team/repo.git", "ssh://git@codeup.example.com:2222/team/repo.git"} {
		t.Run(clone, func(t *testing.T) {
			st, err := OpenTest()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(st.Close)
			for _, r := range []domain.Repository{
				{ID: "other-host", ProjectID: "platform", Name: "repo", CloneURL: "https://other.example.com/team/repo.git", DefaultBranch: "main"},
				{ID: "other-path", ProjectID: "platform", Name: "repo", CloneURL: "https://codeup.example.com/other/repo.git", DefaultBranch: "main"},
				{ID: "correct", ProjectID: "platform", Name: "repo", CloneURL: clone, DefaultBranch: "production", IntegrateBranch: "integration"},
			} {
				if err := st.PutRepository(r); err != nil {
					t.Fatal(err)
				}
			}
			project := "codeup:codeup.example.com/team/repo"
			def, integ, ok := st.codeupDeliveryBranches(project)
			if !ok || def != "production" || integ != "integration" {
				t.Fatalf("%q %q %v", def, integ, ok)
			}
			if got := st.classifyMRDelivery(domain.MRDeliveryState{MRProject: project, State: "merged", TargetBranch: "production"}); got != "merged" {
				t.Fatalf("state=%s", got)
			}
			if got := st.classifyMRDelivery(domain.MRDeliveryState{MRProject: project, State: "merged", TargetBranch: "main"}); got != "integrated" {
				t.Fatalf("state=%s", got)
			}
		})
	}
}
