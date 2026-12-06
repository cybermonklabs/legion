package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheMembershipTriggerHoldsEveryWriter(t *testing.T) {
	t.Parallel()
	for _, closed := range []bool{false, true} {
		for _, write := range []struct{ name, sql string }{
			{"insert issue", `insert into issues(key,project_key,number,title,rank,repo,created_by) values('CLOSE-2','CLOSE',2,'New repository','n','example/new','{"kind":"user","id":"alice@example.com"}')`},
			{"update issue", `update issues set repo='example/new' where key='CLOSE-1'`},
			{"update default", `update projects set default_repo='example/new' where key='CLOSE'`},
		} {
			t.Run(write.name+map[bool]string{false: " public", true: " closing"}[closed], func(t *testing.T) {
				database := openMigratedTestStore(t, latestVersion)
				if _, err := database.Pool.Exec(t.Context(), `insert into projects(key,name,default_assignee) values('CLOSE','Closing','alice@example.com');insert into issues(key,project_key,number,title,rank,created_by) values('CLOSE-1','CLOSE',1,'Initial','m','{"kind":"user","id":"alice@example.com"}')`); err != nil {
					t.Fatal(err)
				}
				if closed {
					if _, err := database.Pool.Exec(t.Context(), `update projects set closing_since=statement_timestamp() where key='CLOSE'`); err != nil {
						t.Fatal(err)
					}
				}
				tx, err := database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(t.Context())
				if _, err := tx.Exec(t.Context(), write.sql); err != nil {
					t.Fatalf("constraint was not deferred until commit: %v", err)
				}
				err = tx.Commit(t.Context())
				if closed {
					var pgError *pgconn.PgError
					if !errors.As(err, &pgError) || pgError.Code != "RJ409" || !strings.Contains(pgError.Message, "example/new") {
						t.Fatalf("unadmitted write commit = %v; want RJ409 naming the repository", err)
					}
				} else {
					if err != nil {
						t.Fatal(err)
					}
					var records int
					if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from project_repository_members)+(select count(*) from project_repository_admissions)+(select count(*) from project_repository_joins)`).Scan(&records); err != nil || records != 0 {
						t.Fatalf("public write recorded %d closed-period rows: %v", records, err)
					}
				}
			})
		}
	}
}

func TestEveryPolicyThatAsksTheRepositoryRuleTakesTheAdmissionArm(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, latestVersion)
	rows, err := database.Pool.Query(t.Context(), `select tablename,policyname,coalesce(qual,''),coalesce(with_check,'') from pg_policies where schemaname='public'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var table, policy, read, write string
		if err := rows.Scan(&table, &policy, &read, &write); err != nil {
			t.Fatal(err)
		}
		asks := RowSecurityClasses[table].Class == RowSecurityRepositories
		for _, function := range []string{"dispatch_repo_visible(", "dispatch_issue_or_repo_visible(", "dispatch_pull_request_visible("} {
			asks = asks || strings.Contains(read, function) || strings.Contains(write, function)
		}
		if !asks {
			continue
		}
		seen[table] = true
		for _, expression := range []string{read, write} {
			if expression != "" && !strings.Contains(expression, "dispatch_viewer_admitted()") {
				t.Errorf("%s.%s bypasses admission in %s", table, policy, expression)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for table, class := range RowSecurityClasses {
		if class.Class == RowSecurityRepositories && !seen[table] {
			t.Errorf("R-repo table %s has no inventoried admission-aware policy", table)
		}
	}
	if len(seen) == 0 {
		t.Fatal("repository policy inventory exercised no table")
	}
}

func TestAsOwnerSwitchesWhileARepositoryIsAdmitted(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, latestVersion)
	if _, err := database.Pool.Exec(t.Context(), `insert into projects(key,name,default_assignee,closing_since) values('CLOSE','Closing','alice@example.com',statement_timestamp());
  insert into project_repository_admissions(project_key,repository,repository_id,admitted_via) values('CLOSE','example/left',810201,'closing');
  insert into delivery_pull_requests(repo,number,title,url,author,created_at) values('example/left',1,'Left repository','https://github.com/example/left/pull/1','octocat',statement_timestamp())`); err != nil {
		t.Fatal(err)
	}
	request, err := OpenRequestPool(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	defer request.Close()
	viewer := model.Viewer{Open: true, Sees: []string{"CLOSE"}, AnyAdmitted: true}
	ctx := WithViewer(t.Context(), viewer)
	tx, err := request.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	count := func(q pgx.Tx) int {
		var n int
		if err := q.QueryRow(ctx, `select count(*) from delivery_pull_requests where repo='example/left'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(tx); n != 0 {
		t.Fatalf("request viewer read %d rows of a left admitted repository", n)
	}
	if err := AsOwner(ctx, tx, func(owner pgx.Tx) error {
		if n := count(owner); n != 1 {
			t.Errorf("AsOwner read %d rows, want 1", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n := count(tx); n != 0 {
		t.Fatalf("AsOwner did not restore the viewer: %d rows", n)
	}
}
