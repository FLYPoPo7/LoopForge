package repo

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
	mysqlDriver "github.com/go-sql-driver/mysql"
	mysqlGorm "gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Opt-in only. The supplied database must be the empty cu04_isolated bootstrap
// database of a disposable server. Each invocation creates a fresh cu04_* schema;
// no existing schema/data is cleared and production DSN variables are not read.
func codeupMySQLStore(t *testing.T) *Store {
	t.Helper()
	raw := os.Getenv("AGENTFLOW_CU04_MYSQL_TEST_DSN")
	if raw == "" {
		t.Skip("requires an isolated MySQL server via AGENTFLOW_CU04_MYSQL_TEST_DSN")
	}
	cfg, err := mysqlDriver.ParseDSN(raw)
	if err != nil {
		t.Fatal("invalid isolated MySQL test DSN")
	}
	if cfg.DBName != "cu04_isolated" || cfg.Net != "tcp" || cfg.Addr != "127.0.0.1:3306" {
		t.Fatal("requires the disposable cu04_isolated bootstrap database on container loopback")
	}
	cfg.Timeout, cfg.ReadTimeout, cfg.WriteTimeout = 5*time.Second, 20*time.Second, 20*time.Second
	cfg.ParseTime = true
	admin, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var tables int
	if err := admin.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = ?", cfg.DBName).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 {
		t.Fatal("bootstrap database is not empty; refusing to use it")
	}
	schema := "cu04_mysql_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE `"+schema+"` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci"); err != nil {
		t.Fatal(err)
	}
	cfg.DBName = schema
	st, err := Open(cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	var version, isolation string
	if err := st.DB.Raw("SELECT VERSION(), @@transaction_isolation").Row().Scan(&version, &isolation); err != nil {
		t.Fatal(err)
	}
	if isolation != "REPEATABLE-READ" {
		t.Fatalf("requires REPEATABLE-READ, got %s", isolation)
	}
	var engine string
	if err := st.DB.Raw("SELECT ENGINE FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = 'mr_delivery_states'").Row().Scan(&engine); err != nil || engine != "InnoDB" {
		t.Fatalf("requires InnoDB: %s %v", engine, err)
	}
	t.Logf("isolated MySQL %s, %s, %s", version, isolation, engine)
	return st
}

// Independent GORM callbacks, shared connection pool. Concurrent transactions
// therefore use different MySQL sessions without another migration/seed path.
func codeupMySQLPeer(t *testing.T, st *Store) *Store {
	t.Helper()
	pool, err := st.DB.DB()
	if err != nil {
		t.Fatal(err)
	}
	db, err := gorm.Open(mysqlGorm.New(mysqlGorm.Config{Conn: pool, SkipInitializeWithVersion: true}), &gorm.Config{TranslateError: true, Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	return newStore(db)
}

func codeupMySQLFixture(t *testing.T, st *Store, id string, userID int64, iid int) (domain.Run, domain.DeliveryMR) {
	t.Helper()
	issueID := "cu04-" + id
	if _, found := st.Issue(issueID); !found {
		if err := st.PutIssue(domain.Issue{ID: issueID, ProjectID: "cu04-project", Status: "in_progress", Title: "original"}); err != nil {
			t.Fatal(err)
		}
	}
	mr := domain.DeliveryMR{Project: "codeup:codeup.aliyun.com/org/" + id, IID: iid, URL: fmt.Sprintf("https://codeup.aliyun.com/org/%s/change/%d", id, iid), SourceBranch: "work", TargetBranch: "main", GongfengState: "opened", State: "opened"}
	run := domain.Run{ID: "cu04-run-" + id + "-" + strconv.FormatInt(userID, 10), Status: "succeeded", ExecutionContext: domain.TelemetryContext{IssueID: issueID, ProjectID: "cu04-project", ResponsibleUserID: userID}, Nodes: map[string]*domain.NodeRun{"mr": {NodeID: "mr", Status: "succeeded", Attempt: 1}}}
	if err := st.PutRun(run); err != nil {
		t.Fatal(err)
	}
	stored, ok := st.RunProgress(run.ID)
	if !ok {
		t.Fatal("fixture run was not persisted")
	}
	return stored, mr
}

func codeupMySQLRows(t *testing.T, st *Store, mr domain.DeliveryMR) []mrDeliveryStateRow {
	t.Helper()
	var rows []mrDeliveryStateRow
	if err := st.DB.Where("mr_project = ? AND mr_iid = ?", mr.Project, mr.IID).Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	return rows
}

// Pause after the real consistent run_nodes read established an InnoDB snapshot,
// before issue/MR reads. This reproduces stale reads deterministically, without
// sleeping or requiring an implementation-specific SQL statement count.
func codeupMySQLPause(t *testing.T, st *Store) (<-chan struct{}, func()) {
	t.Helper()
	arrived, resume := make(chan struct{}), make(chan struct{})
	var claimed atomic.Bool
	var release sync.Once
	releaseFn := func() { release.Do(func() { close(resume) }) }
	t.Cleanup(releaseFn)
	if err := st.DB.Callback().Query().After("gorm:query").Register("cu04:mysql-pause", func(tx *gorm.DB) {
		if tx.Error != nil || tx.Statement.Table != "run_nodes" || !claimed.CompareAndSwap(false, true) {
			return
		}
		close(arrived)
		select {
		case <-resume:
		case <-time.After(15 * time.Second):
			tx.AddError(fmt.Errorf("CU04 test synchronization timeout"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	return arrived, releaseFn
}

func codeupMySQLWait(t *testing.T, arrived <-chan struct{}) {
	t.Helper()
	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("delivery did not reach the synchronized MySQL read")
	}
}

func codeupMySQLResult(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(20 * time.Second):
		t.Fatal("MySQL transaction did not finish")
		return nil
	}
}

func TestCodeupMySQLLOOPDelivery(t *testing.T) {
	st := codeupMySQLStore(t)
	at := time.Now().UTC().Truncate(time.Microsecond)

	t.Run("concurrent-idempotent-registration", func(t *testing.T) {
		run, mr := codeupMySQLFixture(t, st, "idempotent", 17, 7)
		start := make(chan struct{})
		results := make(chan error, 8)
		for range 8 {
			peer := codeupMySQLPeer(t, st)
			go func() { <-start; results <- peer.MarkIssueDeliveredFromSOPCodeupMRs(run, []domain.DeliveryMR{mr}, at) }()
		}
		close(start)
		for range 8 {
			if err := codeupMySQLResult(t, results); err != nil {
				t.Fatal(err)
			}
		}
		rows := codeupMySQLRows(t, st, mr)
		issue, _ := st.Issue(run.ExecutionContext.IssueID)
		if len(rows) != 1 || rows[0].RegisteredBy == nil || *rows[0].RegisteredBy != 17 || rows[0].IssueID != issue.ID || rows[0].State != "opened" || len(issue.DeliveryMRList()) != 1 || !issue.Completed() {
			t.Fatalf("registration was duplicated, reassigned or not completed: rows=%d issue=%+v", len(rows), issue)
		}
		// A later responsible user for the same issue keeps the first registrar.
		next, _ := codeupMySQLFixture(t, st, "idempotent", 99, 7)
		if err := st.MarkIssueDeliveredFromSOPCodeupMRs(next, []domain.DeliveryMR{mr}, at.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		rows = codeupMySQLRows(t, st, mr)
		if len(rows) != 1 || rows[0].RegisteredBy == nil || *rows[0].RegisteredBy != 17 {
			t.Fatal("repeat registration changed the credential owner")
		}
	})

	t.Run("concurrent-different-runs-same-issue", func(t *testing.T) {
		runs := make([]domain.Run, 4)
		var mr domain.DeliveryMR
		for i := range runs {
			runs[i], mr = codeupMySQLFixture(t, st, "same-issue", int64(61+i), 7)
		}
		start := make(chan struct{})
		results := make(chan error, len(runs))
		for _, run := range runs {
			peer := codeupMySQLPeer(t, st)
			go func() { <-start; results <- peer.MarkIssueDeliveredFromSOPCodeupMRs(run, []domain.DeliveryMR{mr}, at) }()
		}
		close(start)
		for range runs {
			if err := codeupMySQLResult(t, results); err != nil {
				t.Fatal(err)
			}
		}
		rows := codeupMySQLRows(t, st, mr)
		issue, _ := st.Issue(runs[0].ExecutionContext.IssueID)
		if len(rows) != 1 || rows[0].RegisteredBy == nil || *rows[0].RegisteredBy < 61 || *rows[0].RegisteredBy > 64 || !issue.Completed() || len(issue.DeliveryMRList()) != 1 {
			t.Fatal("different runs duplicated or corrupted one issue delivery")
		}
	})

	for _, table := range []string{"mr_delivery_states", "issues"} {
		t.Run("contended-lock-cancellation-"+table, func(t *testing.T) {
			run, mr := codeupMySQLFixture(t, st, "lock-cancel-"+table, 71, 7)
			if err := st.EnsureMRDeliveryState(mr.Project, mr.IID, mr.URL, run.ExecutionContext.IssueID); err != nil {
				t.Fatal(err)
			}
			blocker := st.DB.Begin()
			if blocker.Error != nil {
				t.Fatal(blocker.Error)
			}
			defer blocker.Rollback()
			if table == "issues" {
				var locked issueRow
				if err := st.locking(blocker).Where("id = ?", run.ExecutionContext.IssueID).Take(&locked).Error; err != nil {
					t.Fatal(err)
				}
			} else {
				var locked mrDeliveryStateRow
				if err := st.locking(blocker).Where("mr_project = ? AND mr_iid = ?", mr.Project, mr.IID).Take(&locked).Error; err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
			peer := newStore(st.DB.WithContext(ctx))
			err := peer.MarkIssueDeliveredFromSOPCodeupMRs(run, []domain.DeliveryMR{mr}, at)
			expired := ctx.Err()
			cancel()
			if rollbackErr := blocker.Rollback().Error; rollbackErr != nil {
				t.Fatal(rollbackErr)
			}
			if err == nil || expired == nil {
				t.Fatalf("contended transaction did not report cancellation: %v %v", err, expired)
			}
			if strings.Contains(err.Error(), "交付需求不存在") {
				t.Fatalf("lock cancellation was reported as a missing issue: %v", err)
			}
			rows := codeupMySQLRows(t, st, mr)
			issue, _ := st.Issue(run.ExecutionContext.IssueID)
			if len(rows) != 1 || rows[0].State != "unknown" || rows[0].RegisteredBy != nil || issue.Completed() || len(issue.DeliveryMRList()) != 0 {
				t.Fatal("cancelled lock wait leaked registration or completed the issue")
			}
			if err := st.MarkIssueDeliveredFromSOPCodeupMRs(run, []domain.DeliveryMR{mr}, at); err != nil {
				t.Fatal(err)
			}
		})
	}

	t.Run("competing-issues-cannot-reassign", func(t *testing.T) {
		a, mr := codeupMySQLFixture(t, st, "competing-a", 21, 7)
		b, _ := codeupMySQLFixture(t, st, "competing-b", 22, 7)
		peers := []*Store{codeupMySQLPeer(t, st), codeupMySQLPeer(t, st)}
		arrivedA, resumeA := codeupMySQLPause(t, peers[0])
		arrivedB, resumeB := codeupMySQLPause(t, peers[1])
		results := []chan error{make(chan error, 1), make(chan error, 1)}
		runs := []domain.Run{a, b}
		for i := range 2 {
			go func() {
				results[i] <- peers[i].MarkIssueDeliveredFromSOPCodeupMRs(runs[i], []domain.DeliveryMR{mr}, at)
			}()
		}
		codeupMySQLWait(t, arrivedA)
		codeupMySQLWait(t, arrivedB)
		resumeA()
		resumeB()
		errs := []error{codeupMySQLResult(t, results[0]), codeupMySQLResult(t, results[1])}
		winner := 0
		if errs[0] != nil {
			winner = 1
		}
		if errs[winner] != nil || errs[1-winner] == nil || !strings.Contains(errs[1-winner].Error(), "其他需求") {
			t.Fatalf("expected one winner and a diagnosed ownership conflict: %v", errs)
		}
		rows := codeupMySQLRows(t, st, mr)
		if len(rows) != 1 || rows[0].IssueID != runs[winner].ExecutionContext.IssueID || rows[0].RegisteredBy == nil || *rows[0].RegisteredBy != runs[winner].ExecutionContext.ResponsibleUserID {
			t.Fatal("competing transaction reassigned the MR or credential owner")
		}
		losing, _ := st.Issue(runs[1-winner].ExecutionContext.IssueID)
		if losing.Completed() || len(losing.DeliveryMRList()) != 0 {
			t.Fatal("losing issue was completed")
		}
	})

	t.Run("older-snapshot-cannot-replace-newer-delivery", func(t *testing.T) {
		older, oldMR := codeupMySQLFixture(t, st, "stale-delivery", 31, 7)
		newer, newMR := codeupMySQLFixture(t, st, "stale-delivery", 32, 8)
		peer := codeupMySQLPeer(t, st)
		arrived, resume := codeupMySQLPause(t, peer)
		result := make(chan error, 1)
		go func() { result <- peer.MarkIssueDeliveredFromSOPCodeupMRs(older, []domain.DeliveryMR{oldMR}, at) }()
		codeupMySQLWait(t, arrived)
		later := at.Add(time.Minute)
		err := st.MarkIssueDeliveredFromSOPCodeupMRs(newer, []domain.DeliveryMR{newMR}, later)
		resume()
		if err != nil {
			t.Fatal(err)
		}
		if err := codeupMySQLResult(t, result); err != nil {
			t.Fatal(err)
		}
		issue, _ := st.Issue(older.ExecutionContext.IssueID)
		if !issue.DeliveryUpdatedAt.Equal(later) || len(issue.DeliveryMRList()) != 1 || issue.DeliveryMRList()[0].IID != newMR.IID {
			t.Fatalf("old snapshot overwrote newer delivery: %+v", issue)
		}
		if len(codeupMySQLRows(t, st, oldMR)) != 0 {
			t.Fatal("skipped old delivery registered an MR")
		}
	})

	for _, change := range []string{"manual-close", "project-move", "delete", "title-edit"} {
		t.Run("concurrent-issue-"+change, func(t *testing.T) {
			run, mr := codeupMySQLFixture(t, st, "issue-"+change, 41, 7)
			peer := codeupMySQLPeer(t, st)
			arrived, resume := codeupMySQLPause(t, peer)
			result := make(chan error, 1)
			go func() { result <- peer.MarkIssueDeliveredFromSOPCodeupMRs(run, []domain.DeliveryMR{mr}, at) }()
			codeupMySQLWait(t, arrived)
			issue, _ := st.Issue(run.ExecutionContext.IssueID)
			if change == "delete" {
				if err := st.DB.Where("id = ?", issue.ID).Delete(&issueRow{}).Error; err != nil {
					resume()
					t.Fatal(err)
				}
			} else {
				switch change {
				case "manual-close":
					issue.Status = "closed"
					issue.CloseSource = "manual"
				case "project-move":
					issue.ProjectID = "other-project"
				case "title-edit":
					issue.Title = "edited during verification"
				}
				if err := st.PutIssue(issue); err != nil {
					resume()
					t.Fatal(err)
				}
			}
			resume()
			err := codeupMySQLResult(t, result)
			stored, found := st.Issue(issue.ID)
			switch change {
			case "manual-close":
				if err != nil || !found || !stored.ManuallyClosed() || len(stored.DeliveryMRList()) != 0 {
					t.Fatalf("manual close was overwritten: found=%v issue=%+v err=%v", found, stored, err)
				}
			case "project-move":
				if err == nil || !found || stored.ProjectID != "other-project" || stored.Completed() {
					t.Fatalf("moved issue was delivered: %+v %v", stored, err)
				}
			case "delete":
				if err == nil || found {
					t.Fatalf("deleted issue was resurrected or accepted: found=%v err=%v", found, err)
				}
			case "title-edit":
				if err != nil || !found || stored.Title != "edited during verification" || !stored.Completed() {
					t.Fatalf("concurrent title edit was lost: %+v %v", stored, err)
				}
			}
			if change != "title-edit" && len(codeupMySQLRows(t, st, mr)) != 0 {
				t.Fatal("skipped/failed delivery left an MR row")
			}
		})
	}

	t.Run("server-read-rejection-cannot-commit-registration", func(t *testing.T) {
		run, mr := codeupMySQLFixture(t, st, "read-reject", 81, 7)
		peer := codeupMySQLPeer(t, st)
		var reads atomic.Int32
		if err := peer.DB.Callback().Query().Before("gorm:query").Register("cu04:mysql-reject-read", func(tx *gorm.DB) {
			if tx.Statement.Table == "issues" && reads.Add(1) == 2 {
				// Real MySQL rejects this SELECT after MR writes, at the
				// existing SOP issue-read boundary. No callback fakes an error.
				tx.Statement.Selects = []string{"cu04_missing_column"}
			}
		}); err != nil {
			t.Fatal(err)
		}
		err := peer.MarkIssueDeliveredFromSOPCodeupMRs(run, []domain.DeliveryMR{mr}, at)
		if err == nil {
			t.Fatal("rejected SOP issue read was reported as successful registration")
		}
		issue, _ := st.Issue(run.ExecutionContext.IssueID)
		if issue.Completed() || len(issue.DeliveryMRList()) != 0 || len(codeupMySQLRows(t, st, mr)) != 0 {
			t.Fatal("failed issue read left partial registration")
		}
		if err := st.MarkIssueDeliveredFromSOPCodeupMRs(run, []domain.DeliveryMR{mr}, at); err != nil {
			t.Fatal(err)
		}
	})

	for _, target := range []string{"issues", "second-mr"} {
		t.Run("server-rejection-rolls-back-"+target, func(t *testing.T) {
			run, first := codeupMySQLFixture(t, st, "rollback-"+target, 51, 7)
			second := first
			second.IID = 8
			second.URL = strings.TrimSuffix(first.URL, "7") + "8"
			trigger := "cu04_reject_" + strings.ReplaceAll(target, "-", "_")
			statement := "CREATE TRIGGER `" + trigger + "` BEFORE UPDATE ON issues FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'CU04 injected issue rejection'"
			if target == "second-mr" {
				statement = "CREATE TRIGGER `" + trigger + "` BEFORE UPDATE ON mr_delivery_states FOR EACH ROW BEGIN IF NEW.mr_iid = 8 THEN SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'CU04 injected MR rejection'; END IF; END"
			}
			if err := st.DB.Exec(statement).Error; err != nil {
				t.Fatal(err)
			}
			err := st.MarkIssueDeliveredFromSOPCodeupMRs(run, []domain.DeliveryMR{first, second}, at)
			dropErr := st.DB.Exec("DROP TRIGGER `" + trigger + "`").Error
			if dropErr != nil {
				t.Fatal(dropErr)
			}
			if err == nil || !strings.Contains(err.Error(), "CU04 injected") {
				t.Fatalf("server rejection was swallowed: %v", err)
			}
			issue, _ := st.Issue(run.ExecutionContext.IssueID)
			if issue.Completed() || len(issue.DeliveryMRList()) != 0 || len(codeupMySQLRows(t, st, first)) != 0 || len(codeupMySQLRows(t, st, second)) != 0 {
				t.Fatal("failed transaction leaked an issue or MR write")
			}
			for range 2 {
				if err := st.MarkIssueDeliveredFromSOPCodeupMRs(run, []domain.DeliveryMR{first, second}, at); err != nil {
					t.Fatal(err)
				}
			}
			issue, _ = st.Issue(issue.ID)
			if !issue.Completed() || len(issue.DeliveryMRList()) != 2 || len(codeupMySQLRows(t, st, first)) != 1 || len(codeupMySQLRows(t, st, second)) != 1 {
				t.Fatal("retry was not idempotent after server rollback")
			}
		})
	}
}
