package legion

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

var phaseWorkDay = time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)

func seedTitledIssueEvent(t *testing.T, database *store.Store, issue string, number int, session, title string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into issues (key, project_key, number, title, status, rank, created_by, created_at)
		values ($1, 'INFRA', $2, $1, 'in_progress', $1, '{"kind":"user","id":"alice"}'::jsonb, $3)`,
		issue, number, phaseWorkDay); err != nil {
		t.Fatalf("seed issue %s: %v", issue, err)
	}
	actor := `{"kind":"session","id":"` + session + `","origin":{"session_title":"` + title + `"}}`
	if _, err := database.Pool.Exec(ctx, `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ($1, 1, 'comment.created', $2::jsonb, '{}'::jsonb, false, $3)`, issue, actor, phaseWorkDay); err != nil {
		t.Fatalf("seed %s's event on %s: %v", session, issue, err)
	}
}

func TestPhaseWorkOfIgnoresTheLegionDaemonsOwnEvents(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(),
		`insert into projects (key, name, default_assignee) values ('INFRA', 'INFRA', 'alice')`); err != nil {
		t.Fatalf("seed project INFRA: %v", err)
	}
	seedTitledIssueEvent(t, database, "INFRA-9", 9, "legion-daemon:INFRA", "Legion architect · INFRA-9")
	seedTitledIssueEvent(t, database, "INFRA-8", 8, "s-worker", "Legion architect · INFRA-8")

	keys, err := PhaseWorkOf(context.Background(), database.Pool, []string{"INFRA-8", "INFRA-9"})
	if err != nil {
		t.Fatalf("read the phase work: %v", err)
	}
	if _, ok := keys["INFRA-8"]; !ok {
		t.Errorf("PhaseWorkOf left out INFRA-8, whose ordinary session carries an architect title: the control that the title path counts an issue at all (%v)", keys)
	}
	if _, ok := keys["INFRA-9"]; ok {
		t.Errorf("PhaseWorkOf counted INFRA-9, whose only titled session is the daemon the skip must drop (%v)", keys)
	}
}

type sessionIssueReads struct {
	mu         sync.Mutex
	statements []explaintest.Statement
}

func (r *sessionIssueReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "from issue_sessions") {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.statements = append(r.statements, explaintest.Statement{SQL: data.SQL, Args: data.Args})
	}
	return ctx
}

func (*sessionIssueReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestPhaseWorkOfReadsTheSessionsOfItsIssuesThroughTheirKey(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	seedProject(t, database, "INFRA")
	seedTitledIssueEvent(t, database, "INFRA-8", 8, "s-worker", "Legion architect · INFRA-8")
	seedTitledIssueEvent(t, database, "INFRA-9", 9, "s-other", "Legion architect · INFRA-9")

	reads := &sessionIssueReads{}
	if _, err := PhaseWorkOf(ctx, storetest.Traced(t, database.Pool, reads, nil), []string{"INFRA-8"}); err != nil {
		t.Fatalf("read the phase work: %v", err)
	}
	if len(reads.statements) != 1 {
		t.Fatalf("PhaseWorkOf read issue_sessions in %d statements, want 1", len(reads.statements))
	}
	read := reads.statements[0]
	plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, read.SQL, []string{"set local enable_seqscan = off"}, read.Args...)
	scans := explaintest.IndexScans(t, plan)
	if len(scans) != 1 || scans[0].Index != "issue_sessions_pkey" || !strings.Contains(scans[0].Cond, "issue_key") {
		t.Errorf("the read scans %v, want issue_sessions_pkey alone with a condition on issue_key:\n%s", scans, explaintest.Outline(t, plan))
	}
}
