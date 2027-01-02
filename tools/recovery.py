"""recovery.py <folder>: a recovery in one batch, an unsent check of the merge bot said so, and the texts."""
import sys
root = sys.argv[1] + "/packages/envoy/"
P = root + "internal/dispatch/"


def edit(path, pairs):
    text = open(path).read()
    for old, new in pairs:
        if text.count(old) != 1:
            sys.exit(f"{path}: {text.count(old)} times: {old[:100]}")
        text = text.replace(old, new)
    open(path, "w").write(text)


edit(P + "mergewindow/publisher.go", [
    ("""func (j publicationJournal) storeVerdict(ctx context.Context, tx pgx.Tx, repo, head string, row verdictRow) error {
	_, err := tx.Exec(ctx, `insert into check_run_verdicts
		(repo,head_sha,check_name,check_run_id,conclusion,title,summary_sha256,posted_at,confirmed,decision_revision,app_id)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		on conflict (repo,head_sha,check_name) do update set check_run_id=excluded.check_run_id, conclusion=excluded.conclusion,
			title=excluded.title, summary_sha256=excluded.summary_sha256, posted_at=excluded.posted_at, confirmed=excluded.confirmed,
			decision_revision=excluded.decision_revision, app_id=excluded.app_id`,
		repo, head, j.checkName, row.id, row.conclusion, row.title, row.summary, row.postedAt, row.confirmed, row.revision, row.appID)
	return err
}
""", """const storeVerdict = `insert into check_run_verdicts
	(repo,head_sha,check_name,check_run_id,conclusion,title,summary_sha256,posted_at,confirmed,decision_revision,app_id)
	values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
	on conflict (repo,head_sha,check_name) do update set check_run_id=excluded.check_run_id, conclusion=excluded.conclusion,
		title=excluded.title, summary_sha256=excluded.summary_sha256, posted_at=excluded.posted_at, confirmed=excluded.confirmed,
		decision_revision=excluded.decision_revision, app_id=excluded.app_id`

func (j publicationJournal) verdictValues(repo, head string, row verdictRow) []any {
	return []any{repo, head, j.checkName, row.id, row.conclusion, row.title, row.summary, row.postedAt, row.confirmed, row.revision, row.appID}
}
"""),
])
edit(P + "mergewindow/evaluator_state.go", [
    ("""	if err = j.storeVerdict(ctx, tx, repo, head, row); err != nil {
""", """	if _, err = tx.Exec(ctx, storeVerdict, j.verdictValues(repo, head, row)...); err != nil {
"""),
    ("""	tx, err := lease.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	for _, attempt := range found {
		if _, err := tx.Exec(ctx, `update check_run_post_attempts set received_run_id=$2 where id=$1 and unresolved and received_run_id=0`,
			attempt, observed.byExternalID[createExternalID(head, attempt)]); err != nil {
			return nil, err
		}
	}
""", """	batch := &pgx.Batch{}
	for _, attempt := range found {
		batch.Queue(`update check_run_post_attempts set received_run_id=$2 where id=$1 and unresolved and received_run_id=0`,
			attempt, observed.byExternalID[createExternalID(head, attempt)])
	}
"""),
    ("""	if adopt {
		if err := j.storeVerdict(ctx, tx, repo, head, latest); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
""", """	if adopt {
		batch.Queue(storeVerdict, j.verdictValues(repo, head, latest)...)
	}
	if err := lease.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
"""),
])
edit(P + "mergewindow/journal_tables_test.go", [
    ("""func (s *stallAfter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, s.statement) && (s.argument == nil || slices.Contains(data.Args, s.argument)) && s.armed.CompareAndSwap(true, false) {
		return context.WithValue(ctx, stalls{}, true)
	}
	return ctx
}

func (s *stallAfter) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(stalls{}) != nil {
		testwait.Span(s.t, 1300*time.Millisecond, "the process has to stall for longer than the second after which the journal's lock ends a transaction")
	}
}
""", """func (s *stallAfter) due(sql string, arguments []any) bool {
	return strings.Contains(sql, s.statement) && (s.argument == nil || slices.Contains(arguments, s.argument)) && s.armed.CompareAndSwap(true, false)
}

func (s *stallAfter) stall() {
	testwait.Span(s.t, 1300*time.Millisecond, "the process has to stall for longer than the second after which the journal's lock ends a transaction")
}

func (s *stallAfter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if s.due(data.SQL, data.Args) {
		return context.WithValue(ctx, stalls{}, true)
	}
	return ctx
}

func (s *stallAfter) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(stalls{}) != nil {
		s.stall()
	}
}

func (s *stallAfter) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (s *stallAfter) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if s.due(data.SQL, data.Args) {
		s.stall()
	}
}

func (s *stallAfter) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}
"""),
    ("""// Each row stalls the window for 1.3 seconds between two statements that store what GitHub answered
// about P. The passes after the stall post nothing that GitHub already shows at P.
""", """// Each row stalls the window for 1.3 seconds after a statement that stores what GitHub answered about P.
// The passes after the stall post nothing that GitHub already shows at P, also where GitHub refuses
// the first read after it.
"""),
    ("""		namesNoHead     bool
""", """		namesNoHead     bool
		readRefused     bool
"""),
    ("""received_run_id=$2 where", namesNoHead: true,
""", """received_run_id=$2 where", namesNoHead: true, readRefused: true,
"""),
    ("""				t.Fatalf("the pass never sent %q", row.statement)
			}
""", """				t.Fatalf("the pass never sent %q", row.statement)
			}
			if row.readRefused {
				h.GitHub.RefusePublicationReads(http.StatusBadGateway, 1)
			}
"""),
])
edit(P + "mergebot/mergebotgithub/land_writes.go", [
    ("""	attempt, _, err := mergewindow.ReserveCheckWrite(call.ctx, w.pool, checksScope)
	if err != nil {
		return 0, err
	}
	if attempt == 0 {
		return 0, mergebot.ErrCheckWriteBudget
	}
""", """	attempt, _, err := mergewindow.ReserveCheckWrite(call.ctx, w.pool, checksScope)
	if err == nil && attempt == 0 {
		err = mergebot.ErrCheckWriteBudget
	}
	if err != nil {
		return 0, &mergebot.CheckPostNotSent{Cause: err}
	}
"""),
])
edit(P + "mergebot/mergebotgithub/land_writes_budget_test.go", [
    ("""	for _, quota := range []string{"free", "minute", "hour"} {
		t.Run(quota, func(t *testing.T) {
			pool := storetest.Open(t).Pool
			if quota != "free" {
""", """	for _, quota := range []string{"free", "minute", "hour", "unreadable"} {
		t.Run(quota, func(t *testing.T) {
			database := storetest.Open(t)
			pool, budget := database.Pool, database.Pool
			if quota == "unreadable" {
				budget = storetest.SecondProcess(t, database).Pool
				budget.Close()
			}
			if quota == "minute" || quota == "hour" {
"""),
    ("""			writer := mergebotgithub.NewLandWrites(client, pool, &brokerGrants{})
			_, err := writer""", """			writer := mergebotgithub.NewLandWrites(client, budget, &brokerGrants{})
			_, err := writer"""),
    ("""			} else if err == nil || writes != 0 {
				t.Fatalf("refused post %s quota sent %d requests with error %v", quota, writes, err)
			}
""", """			} else if unsent := (*mergebot.CheckPostNotSent)(nil); !errors.As(err, &unsent) || writes != 0 {
				t.Fatalf("refused post %s quota sent %d requests with error %v, want none and an error that says so", quota, writes, err)
			}
"""),
    ("""			want := 1
			switch quota {
""", """			want := 1
			switch quota {
			case "unreadable":
				want = 0
"""),
    ("""	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
""", """	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
"""),
])
edit(P + "store/advisorystore/order.go", [
    ("""// This package's README.md states it between its order markers
// (TestTheREADMEStatesThePublishedOrder).
var Order = []string{
""", """var Order = []string{
"""),
])
edit(root + "ARCHITECTURE.md", [
    ("""  The transaction that stores GitHub's answer takes no such lock,""", """  The window finds the run of a lost answer again under that lock, and sends those statements as one batch, so its transaction is never idle.
  The transaction that stores GitHub's answer takes no such lock,"""),
])
edit(root + ".changes/unreleased/INFRA-10507-check-journal-Changed-20270101-050000.yaml", [
    ("so a return to the release before needs no step.\n", "so a return to the release before needs no step. Each run is stored with the id of its GitHub App, and a run that an earlier release stored gets it once GitHub shows that run.\n"),
])
