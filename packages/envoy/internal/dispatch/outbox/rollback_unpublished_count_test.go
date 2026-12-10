package outbox

//ci:reads packages/daemon/internal/store/owner_steps_refused_tasks_extract.txt os.ReadFile (rollbackExtract, ../../../../daemon/internal/store): the guide's unpublished count, run on Dispatch's actual store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var rollbackExtract = filepath.Join("..", "..", "..", "..", "daemon", "internal", "store", "owner_steps_refused_tasks_extract.txt")

func rollbackUnpublishedCount(t *testing.T, project string) string {
	t.Helper()
	raw, err := os.ReadFile(rollbackExtract)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	for strings.HasPrefix(body, "#") {
		_, body, _ = strings.Cut(body, "\n")
	}
	statements := strings.SplitAfter(strings.TrimSpace(body), ";\n")
	if len(statements) != 4 {
		t.Fatalf("%s holds %d statements, want four", rollbackExtract, len(statements))
	}
	count := strings.TrimSpace(statements[2])
	if !strings.Contains(count, "from events") {
		t.Fatalf("third statement reads no events: %s", count)
	}
	return strings.ReplaceAll(count, "<PROJECT>", project)
}

func TestTheRollbacksUnpublishedCountReadsOnlyWhatTheOutboxPublishes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key,name,default_assignee) values ('ACME','Rolls back','alice'),('DEMO','Stays','alice');
		insert into issues (key,project_key,number,title,created_by,rank) values
			('ACME-1','ACME',1,'Moved to backlog','{"kind":"user","id":"alice"}','U'),
			('DEMO-1','DEMO',1,'Of another project','{"kind":"user","id":"alice"}','V');
		insert into events (issue_key,seq,type,actor,payload,notify) values
			('ACME-1',1,'issue.updated','{"kind":"user","id":"alice"}','{"status":"backlog"}',true);
		insert into events (issue_key,seq,type,actor,payload,notify,attempt_count,next_attempt_at) values
			('ACME-1',2,'issue.updated','{"kind":"user","id":"alice"}','{"labels":[]}',true,1,now()+interval '1 hour');
		insert into events (issue_key,seq,type,actor,payload,notify) values
			('ACME-1',3,'subscription.remove_requested','{"kind":"user","id":"alice"}','{"session_id":"gone","pending":true}',true),
			('DEMO-1',1,'issue.updated','{"kind":"user","id":"alice"}','{"status":"todo"}',true);
		insert into events (issue_key,seq,type,actor,payload,notify,published_at) values
			('ACME-1',4,'issue.updated','{"kind":"user","id":"alice"}','{"title":"Moved to backlog"}',true,now());
	`); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := database.Pool.QueryRow(t.Context(), rollbackUnpublishedCount(t, "ACME")).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("unpublished = %d, want the waiting and retry events only, not the pending command, published event or other project", count)
	}
}
