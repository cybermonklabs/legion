package store

import (
	"context"
	"errors"
	"testing"
)

func TestTheRenamePassPreservesRecordedRepositoryIds(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"same id", "another id already admitted", "unavailable"} {
		t.Run(outcome, func(t *testing.T) {
			database := openMigratedTestStore(t, latestVersion)
			if _, err := database.Pool.Exec(t.Context(), `insert into projects(key,name,default_assignee,default_repo) values('CLOSE','Closing','alice@example.com','example/old');
   insert into issues(key,project_key,number,title,rank,repo,created_by) values('CLOSE-1','CLOSE',1,'Renamed repository','m','example/old','{"kind":"user","id":"alice@example.com"}');
   insert into project_repository_admissions(project_key,repository,repository_id,admitted_via) values('CLOSE','example/old',810201,'closing');
   update projects set closing_since=statement_timestamp() where key='CLOSE'`); err != nil {
				t.Fatal(err)
			}
			if outcome == "another id already admitted" {
				if _, err := database.Pool.Exec(t.Context(), `insert into project_repository_admissions(project_key,repository,repository_id,admitted_via) values('CLOSE','example/new',810202,'join')`); err != nil {
					t.Fatal(err)
				}
			}
			reads := 0
			readID := func(ctx context.Context, owner, name string) (int64, error) {
				reads++
				if owner != "example" || name != "new" {
					t.Fatalf("identity read of %s/%s, want the new name", owner, name)
				}
				var before string
				if err := database.Pool.QueryRow(ctx, `select repo from issues where key='CLOSE-1'`).Scan(&before); err != nil {
					t.Fatal(err)
				}
				if before != "example/old" {
					t.Fatal("identity read happened after the membership rewrite")
				}
				switch outcome {
				case "another id already admitted":
					return 810202, nil
				case "unavailable":
					return 0, errors.New("fixture GitHub unavailable")
				default:
					return 810201, nil
				}
			}
			pass := RewriteRenamedRepositories(WithTransactionTracking(t.Context()), database.Pool, []RepoRename{{From: "example/old", To: "example/new"}}, readID)
			if reads != 1 {
				t.Fatalf("fresh new-name identity reads=%d, want 1", reads)
			}
			var issue, project string
			if err := database.Pool.QueryRow(t.Context(), `select i.repo,p.default_repo from issues i join projects p on p.key=i.project_key where i.key='CLOSE-1'`).Scan(&issue, &project); err != nil {
				t.Fatal(err)
			}
			want := "example/old"
			if outcome == "same id" {
				want = "example/new"
				if err := pass.Err(); err != nil {
					t.Fatal(err)
				}
			}
			if issue != want || project != want {
				t.Fatalf("%s: issue=%s default=%s, want %s", outcome, issue, project, want)
			}
			var oldID int64
			if err := database.Pool.QueryRow(t.Context(), `select repository_id from project_repository_admissions where project_key='CLOSE' and repository='example/old'`).Scan(&oldID); err != nil || oldID != 810201 {
				t.Fatalf("old admission id moved: %d, %v", oldID, err)
			}
			var admittedNew bool
			if err := database.Pool.QueryRow(t.Context(), `select exists(select 1 from project_repository_admissions where project_key='CLOSE' and repository='example/new' and repository_id=810201)`).Scan(&admittedNew); err != nil {
				t.Fatal(err)
			}
			if admittedNew != (outcome == "same id") {
				t.Fatalf("%s admitted the new name with old id: %t", outcome, admittedNew)
			}
		})
	}
}
