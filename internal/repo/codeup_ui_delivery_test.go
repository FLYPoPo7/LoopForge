package repo

import (
	"errors"
	"testing"
	"time"

	"agentflow/internal/domain"

	"gorm.io/gorm"
)

func codeupUIRepoFixture(t *testing.T) (*Store, domain.DeliveryMR) {
	t.Helper()
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	mr := domain.DeliveryMR{RepositoryID: "ui-repo", Project: "codeup:codeup.aliyun.com/org/repo", IID: 7, URL: "https://codeup.aliyun.com/org/repo/change/7", State: "opened", SourceBranch: "work", TargetBranch: "main"}
	if err := s.PutRepository(domain.Repository{ID: "ui-repo", ProjectID: "platform", CloneURL: "https://codeup.aliyun.com/org/repo.git", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutIssue(domain.Issue{ID: "ui-issue", ProjectID: "platform", Status: "in_review", DeliveryMRs: []domain.DeliveryMR{mr}, DeliveryMRURL: mr.URL, DeliveryMRState: "opened"}); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureMRDeliveryState(mr.Project, mr.IID, mr.URL, "ui-issue"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMRDeliveryRegisteredBy(mr.Project, mr.IID, 17); err != nil {
		t.Fatal(err)
	}
	if err := s.recordMRState(mr.Project, mr.IID, "opened", "main", time.Time{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	return s, mr
}
func TestCodeupUIMergeObservationIsAtomicAndIdempotent(t *testing.T) {
	s, mr := codeupUIRepoFixture(t)
	at := time.Now().UTC()
	if err := s.ApplyCodeupIssueMRMerge("ui-issue", "platform", mr, at); err != nil {
		t.Fatal(err)
	}
	i, _ := s.Issue("ui-issue")
	if i.Status != "done" || i.DeliveryMRState != "merged" {
		t.Fatalf("not synchronized: %+v", i)
	}
	if err := s.ApplyCodeupIssueMRMerge("ui-issue", "platform", mr, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	next, _ := s.Issue("ui-issue")
	if !next.DeliveryUpdatedAt.Equal(i.DeliveryUpdatedAt) {
		t.Fatal("repeat observation rewrote issue delivery time")
	}
	rows, err := s.ListMRDeliveryStates()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].RegisteredBy != 17 || rows[0].State != "merged" {
		t.Fatalf("reassigned/duplicated: %+v", rows)
	}
}
func TestCodeupUIMergeObservationRollsBackAndPreservesHumanState(t *testing.T) {
	for _, mode := range []string{"storage-error", "other-issue", "project-moved", "source-changed", "repository-changed", "repository-deleted", "reopened", "closed"} {
		t.Run(mode, func(t *testing.T) {
			s, mr := codeupUIRepoFixture(t)
			i, _ := s.Issue("ui-issue")
			switch mode {
			case "storage-error":
				s.DB.Callback().Create().Before("gorm:create").Register("ui:fail", func(tx *gorm.DB) {
					if tx.Statement.Table == "issues" {
						tx.AddError(errors.New("injected issue write failure"))
					}
				})
				defer s.DB.Callback().Create().Remove("ui:fail")
			case "other-issue":
				s.DB.Table("mr_delivery_states").Where("mr_project = ? AND mr_iid = ?", mr.Project, mr.IID).Update("issue_id", "other")
			case "project-moved":
				i.ProjectID = "other"
				s.PutIssue(i)
			case "repository-deleted":
				if err := s.DB.Exec("DELETE FROM repositories WHERE id = ?", mr.RepositoryID).Error; err != nil {
					t.Fatal(err)
				}
			case "source-changed", "repository-changed":
				list := i.DeliveryMRList()
				if mode == "source-changed" {
					list[0].SourceBranch = "other"
				} else {
					list[0].RepositoryID = "other"
				}
				i.SetDeliveryMRs(list)
				if err := s.PutIssue(i); err != nil {
					t.Fatal(err)
				}
			case "reopened":
				i.Status = "in_progress"
				i.DeliveryState = "reopened"
				s.PutIssue(i)
			case "closed":
				i.Status = "closed"
				i.CloseSource = "manual"
				s.PutIssue(i)
			}
			err := s.ApplyCodeupIssueMRMerge("ui-issue", "platform", mr, time.Now())
			if mode == "reopened" || mode == "closed" {
				if err != nil {
					t.Fatal(err)
				}
				next, _ := s.Issue(i.ID)
				if next.Status != i.Status || next.DeliveryState != i.DeliveryState {
					t.Fatal("manual issue state overwritten")
				}
				return
			}
			if err == nil {
				t.Fatal("invalid observation accepted")
			}
			rows, e := s.ListMRDeliveryStates()
			if e != nil {
				t.Fatal(e)
			}
			row := rows[0]
			if row.State != "opened" {
				t.Fatal("observation escaped rollback")
			}
		})
	}
}

func TestCodeupUIRefreshKeepsAnAlreadyPromotedMainlineLabel(t *testing.T) {
	s, mr := codeupUIRepoFixture(t)
	mr.TargetBranch = "baseline"
	mr.State = "merged"
	i, _ := s.Issue("ui-issue")
	i.Status = "done"
	i.DeliveryState = "merged"
	i.SetDeliveryMRs([]domain.DeliveryMR{mr})
	if err := s.PutIssue(i); err != nil {
		t.Fatal(err)
	}
	if err := s.recordMRState(mr.Project, mr.IID, "merged", "baseline", time.Time{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	before, _ := s.Issue(i.ID)
	if err := s.ApplyCodeupIssueMRMerge(i.ID, "platform", mr, time.Now()); err != nil {
		t.Fatal(err)
	}
	after, _ := s.Issue(i.ID)
	if after.DeliveryMRState != "merged" || after.Status != "done" || !after.DeliveryUpdatedAt.Equal(before.DeliveryUpdatedAt) {
		t.Fatal("refresh downgraded previously promoted delivery")
	}
}
