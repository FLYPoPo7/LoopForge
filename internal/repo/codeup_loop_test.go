package repo

import (
	"errors"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"gorm.io/gorm"
)

func TestCodeupLOOPDeliveryRollsBackAndRetriesWithoutReassigning(t *testing.T) {
	for _, table := range []string{"mr_delivery_states", "issues"} {
		t.Run(table, func(t *testing.T) {
			st, err := OpenTest()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(st.Close)
			if err := st.PutIssue(domain.Issue{ID: "issue", ProjectID: "platform", Status: "in_progress"}); err != nil {
				t.Fatal(err)
			}
			project := "codeup:codeup.aliyun.com/org/repo"
			mr := domain.DeliveryMR{Project: project, IID: 7, URL: "https://codeup.aliyun.com/org/repo/change/7", SourceBranch: "work", TargetBranch: "main", GongfengState: "opened"}
			run := domain.Run{ID: "cu04-transaction", Status: "succeeded", ExecutionContext: domain.TelemetryContext{IssueID: "issue", ProjectID: "platform", ResponsibleUserID: 17}}
			if err := st.PutRun(run); err != nil {
				t.Fatal(err)
			}
			failed := false
			callback := func(tx *gorm.DB) {
				if tx.Statement.Table == table {
					failed = true
					tx.AddError(errors.New("injected persistence failure"))
				}
			}
			if err := st.DB.Callback().Update().Before("gorm:update").Register("cu04:fail", callback); err != nil {
				t.Fatal(err)
			}
			if err := st.DB.Callback().Create().Before("gorm:create").Register("cu04:fail", callback); err != nil {
				t.Fatal(err)
			}
			if err := st.MarkIssueDeliveredFromSOPCodeupMRs(run, []domain.DeliveryMR{mr}, time.Now()); err == nil || !failed {
				t.Fatalf("failure swallowed: %v reached=%v", err, failed)
			}
			st.DB.Callback().Update().Remove("cu04:fail")
			st.DB.Callback().Create().Remove("cu04:fail")
			issue, _ := st.Issue("issue")
			if issue.Completed() || len(issue.DeliveryMRList()) != 0 {
				t.Fatal("issue update escaped transaction")
			}
			key := domain.MRDeliveryKey{Project: project, IID: 7}
			if len(st.MRDeliveryStatesMap([]domain.MRDeliveryKey{key})) != 0 {
				t.Fatal("MR state escaped transaction")
			}
			at := time.Now().UTC()
			for range 2 {
				if err := st.MarkIssueDeliveredFromSOPCodeupMRs(run, []domain.DeliveryMR{mr}, at); err != nil {
					t.Fatal(err)
				}
			}
			issue, _ = st.Issue("issue")
			if len(issue.DeliveryMRList()) != 1 || issue.Status != "done" {
				t.Fatalf("retry failed: %+v", issue)
			}
			row := st.MRDeliveryStatesMap([]domain.MRDeliveryKey{key})[key]
			if row.RegisteredBy != 17 || row.State != "opened" || row.IssueID != "issue" {
				t.Fatalf("wrong row: %+v", row)
			}
			if err := st.PutIssue(domain.Issue{ID: "other", ProjectID: "platform", Status: "todo"}); err != nil {
				t.Fatal(err)
			}
			otherRun := domain.Run{ID: "cu04-other", Status: "succeeded", ExecutionContext: domain.TelemetryContext{IssueID: "other", ProjectID: "platform", ResponsibleUserID: 99}}
			if err := st.PutRun(otherRun); err != nil {
				t.Fatal(err)
			}
			if err := st.MarkIssueDeliveredFromSOPCodeupMRs(otherRun, []domain.DeliveryMR{mr}, at); err == nil || !strings.Contains(err.Error(), "其他需求") {
				t.Fatalf("reassigned MR: %v", err)
			}
			row = st.MRDeliveryStatesMap([]domain.MRDeliveryKey{key})[key]
			if row.RegisteredBy != 17 || row.IssueID != "issue" {
				t.Fatal("registration owner changed")
			}
		})
	}
}
