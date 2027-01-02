"""An event read at a past time holds both views in one snapshot, and the context of a statement chooses between them, as on the pool."""
import subprocess
D = "packages/envoy/internal/dispatch/"


def edit(*pairs):
    def f(t):
        for old, new in pairs:
            assert t.count(old) == 1, (t.count(old), old[:90])
            t = t.replace(old, new)
        return subprocess.run(["gofmt"], input=t, capture_output=True, text=True, check=True).stdout
    return f


decorator = edit(
    ("type cutTx struct {\n\tpgx.Tx\n\tcut Cut\n}\n",
     "type cutTx struct {\n\tpgx.Tx\n\tcut       Cut\n\tbyContext bool\n}\n"),
    ("func At(tx pgx.Tx, cut Cut) pgx.Tx { return &cutTx{Tx: tx, cut: cut} }\n",
     "func At(tx pgx.Tx, cut Cut) pgx.Tx { return &cutTx{Tx: tx, cut: cut} }\n\n"
     "// InSnapshot runs read in one snapshot of pool, and the context of each statement chooses its time, as it does\n"
     "// on a pool under the cut decorator: a statement under ctx's cut is bound to the cut, and one under\n"
     "// WithoutCut(ctx) reads the present. Where ctx carries no cut, it is store.Pool.InSnapshot. A transaction that\n"
     "// store.Pool.InSnapshot opens under a cut binds each statement to it, one under WithoutCut too.\n"
     "func InSnapshot(ctx context.Context, pool *store.Pool, read func(pgx.Tx) error) error {\n"
     "\tcut, atCut := CutFrom(ctx)\n"
     "\treturn pool.InSnapshot(WithoutCut(ctx), func(tx pgx.Tx) error {\n"
     "\t\tif atCut {\n\t\t\ttx = &cutTx{Tx: tx, cut: cut, byContext: true}\n\t\t}\n"
     "\t\treturn read(tx)\n\t})\n}\n\n"
     "func (t *cutTx) readsThePresent(ctx context.Context) bool {\n"
     "\tif !t.byContext {\n\t\treturn false\n\t}\n"
     "\t_, atCut := CutFrom(ctx)\n\treturn !atCut\n}\n\n"
     "func (t *cutTx) bind(ctx context.Context, sql string) (string, error) {\n"
     "\tif t.readsThePresent(ctx) {\n\t\treturn sql, nil\n\t}\n"
     "\treturn Bind(sql, t.cut)\n}\n"),
    ("\treturn &cutTx{Tx: savepoint, cut: t.cut}, nil\n",
     "\treturn &cutTx{Tx: savepoint, cut: t.cut, byContext: t.byContext}, nil\n"),
    ("func (t *cutTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {\n\tbound, err := Bind(sql, t.cut)\n",
     "func (t *cutTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {\n\tbound, err := t.bind(ctx, sql)\n"),
    ("func (t *cutTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {\n\tbound, err := Bind(sql, t.cut)\n",
     "func (t *cutTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {\n\tbound, err := t.bind(ctx, sql)\n"),
    ("func (t *cutTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {\n\tbound, err := Bind(sql, t.cut)\n",
     "func (t *cutTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {\n\tbound, err := t.bind(ctx, sql)\n"),
    ("func (t *cutTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {\n",
     "func (t *cutTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {\n"
     "\tif t.readsThePresent(ctx) {\n\t\treturn t.Tx.SendBatch(ctx, batch)\n\t}\n"),
)
one_trip = edit(
    ("\tbound, err := bindOneTrip(batch, t.cut)\n",
     "\tif t.readsThePresent(ctx) {\n\t\treturn d.inner.SendTxBatchInOneTrip(ctx, t.Tx, batch)\n\t}\n\tbound, err := bindOneTrip(batch, t.cut)\n"),
    ("\ttext, err := Bind(sql, t.cut)\n",
     "\tif t.readsThePresent(ctx) {\n\t\treturn d.inner.PlanTxStatement(ctx, t.Tx, bound, sql, args, open...)\n\t}\n\ttext, err := Bind(sql, t.cut)\n"),
)
handler = edit(("s.Deps.Store.Pool.InSnapshot(r.Context(), func(tx pgx.Tx) error {", "asof.InSnapshot(r.Context(), s.Deps.Store.Pool, func(tx pgx.Tx) error {"))

QUESTION = "\tquestion := plantDocumentQuestion(t, f, f.Hidden.Document)\n"
POST = 'map[string]any{"comment_id": plantDirectComment(t, f, "person:alice", seen), "direct_session_id": seen'


def sight(t):
    def one(old, new, times=1):
        nonlocal t
        assert t.count(old) == times, (t.count(old), old[:90])
        t = t.replace(old, new, 1)
    one(QUESTION, QUESTION +
        '\tfailedPost, retriedPost := plantDirectComment(t, f, "person:alice", seen), plantDirectComment(t, f, "person:alice", seen)\n'
        '\tplantEvents(t, f, []plantedEvent{\n'
        '\t\t{name: "the record of the question", document: f.Hidden.Document, kind: "ask.opened", payload: map[string]any{"id": question, "question": "Which one?"}},\n'
        '\t\t{name: "the record of one direct post", kind: "comment.created", payload: map[string]any{"id": failedPost, "direct_session_id": seen, "body": "A note"}},\n'
        '\t\t{name: "the record of the other direct post", kind: "comment.created", payload: map[string]any{"id": retriedPost, "direct_session_id": seen, "body": "A note"}},\n'
        '\t})\n')
    for post, left in (("failedPost", 2), ("retriedPost", 1)):
        one(POST, 'map[string]any{"comment_id": ' + post + ', "direct_session_id": seen', left)
    one('\tfor _, path := range slices.Collect(maps.Keys(lists)) {\n\t\tif strings.HasPrefix(path, "/api/v2/") {\n'
        '\t\t\tlists[testserver.WithAsOf(t, path, cut)] = lists[path]\n\t\t}\n\t}\n',
        '\tfor _, path := range slices.Collect(maps.Keys(lists)) {\n\t\tlists[testserver.WithAsOf(t, path, cut)] = lists[path]\n\t}\n')
    return subprocess.run(["gofmt"], input=t, capture_output=True, text=True, check=True).stdout


EDIT = {
    D + "asof/decorator.go": decorator,
    D + "asof/one_trip.go": one_trip,
    D + "api/access/v2_logs.go": handler,
    D + "api/issues/v2_logs.go": handler,
    D + "api/documents/v2_logs.go": handler,
    D + "api/tests/sight/event_lists_test.go": sight,
}

UNIT = '''
func TestASnapshotAtACutReadsAsTheContextOfEachStatementSays(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedTheCut(t, database)
	atCut := asof.WithCut(t.Context(), mustCut(t, "2026-11-10T00:00:00Z"))
	for what, want := range map[string]struct {
		ctx  context.Context
		then int
	}{"at a cut": {atCut, 1}, "with no cut": {t.Context(), 2}} {
		if err := asof.InSnapshot(want.ctx, database.Pool, func(tx pgx.Tx) error {
			savepoint, err := tx.Begin(want.ctx)
			if err != nil {
				return err
			}
			defer savepoint.Rollback(want.ctx)
			for name, q := range map[string]pgx.Tx{"the snapshot": tx, "a savepoint": savepoint} {
				for _, read := range []struct {
					ctx  context.Context
					want int
				}{{want.ctx, want.then}, {asof.WithoutCut(want.ctx), 2}} {
					var batched, inOneTrip int
					batch, trip := &pgx.Batch{}, &pgx.Batch{}
					batch.Queue(countEvents).QueryRow(func(row pgx.Row) error { return row.Scan(&batched) })
					trip.Queue(countEvents).QueryRow(func(row pgx.Row) error { return row.Scan(&inOneTrip) })
					if err := q.SendBatch(read.ctx, batch).Close(); err != nil {
						return err
					}
					if err := database.Pool.SendTxBatchInOneTrip(read.ctx, q, trip).Close(); err != nil {
						return err
					}
					if row := countOf(t, name, q.QueryRow(read.ctx, countEvents)); row != read.want || batched != read.want || inOneTrip != read.want {
						t.Errorf("%s, %s: a row counts %d events, a batch %d and a batch in one trip %d, want %d", what, name, row, batched, inOneTrip, read.want)
					}
				}
			}
			return nil
		}); err != nil {
			t.Errorf("read a snapshot %s: %v", what, err)
		}
	}
}
'''
EDIT[D + "asof/decorator_test.go"] = lambda t: subprocess.run(["gofmt"], input=t.rstrip("\n") + "\n" + UNIT, capture_output=True, text=True, check=True).stdout
