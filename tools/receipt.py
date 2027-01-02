"""receipt.py <repository> <commit> <folder>: the window test of a receipt stored while the recovery waits."""
import os
import re
import subprocess
import sys

repo, commit, out = sys.argv[1:4]
E = "packages/envoy/"
W = E + "internal/dispatch/mergewindow/journal_tables_test.go"
S = E + "internal/dispatch/store/check_run_journal_mirror_migration_test.go"
A = E + "ARCHITECTURE.md"


def put(path, changes):
    text = subprocess.run(["git", "-C", repo, "show", f"{commit}:{path}"], check=True, capture_output=True, text=True).stdout
    for old, new in changes:
        if text.count(old) != 1:
            sys.exit(f"{path}: {text.count(old)} times {old[:70]!r}")
        text = text.replace(old, new)
    os.makedirs(os.path.dirname(f"{out}/{path}"), exist_ok=True)
    open(f"{out}/{path}", "w", encoding="utf-8").write(text)


put(W, [
    ('\t"slices"\n\t"strings"\n\t"sync/atomic"\n', '\t"slices"\n\t"strings"\n\t"sync"\n\t"sync/atomic"\n'),
    ("func TestTheWindowPrunesItsRowsOfClosedHeadsInBothJournals(", '''type beforeStatement struct {
	statement string
	act       func()
	once      sync.Once
}

func (b *beforeStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, b.statement) {
		b.once.Do(b.act)
	}
	return ctx
}

func (*beforeStatement) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// The release before this one stores the receipt of a create after the pass has read the create as
// unanswered, so the recovery waits for that transaction and then finds the receipt there.
func TestARecoveryKeepsTheReceiptThatItWaitedFor(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newPair(t)
	h, ctx := x.h, t.Context()
	receipt, err := h.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = receipt.Rollback(context.Background()) })
	const receivedRun = 61
	stored := make(chan error, 1)
	h.Evaluator.Pool = storetest.TracedStore(t, h.Store, &beforeStatement{
		statement: "update check_run_post_attempts set received_run_id=$2 where",
		act: func() {
			tag, err := receipt.Exec(ctx, `update merge_window_post_attempts set received_run_id = $1, observe_after = null
				where head_sha = $2 and unresolved and received_run_id = 0`, receivedRun, x.p)
			if err == nil && tag.RowsAffected() != 1 {
				err = fmt.Errorf("the receipt changed %d attempts, want one", tag.RowsAffected())
			}
			stored <- err
		},
	}).Pool
	h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.p, Conclusion: "success", LoseResponse: true})
	h.Pass()
	x.w.require(t, "the run whose answer is lost", create(x.p, "success", freeTitle(1)))
	h.Clock.Advance(time.Minute)
	passed := make(chan struct{})
	go func() {
		defer close(passed)
		h.Pass()
	}()
	select {
	case err := <-stored:
		if err != nil {
			t.Fatal(err)
		}
	case <-passed:
		t.Fatal("the pass never recovered the lost create")
	}
	storetest.WaitForLockWaiters(t, receipt, 1)
	if err := receipt.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	<-passed
	for _, table := range []string{"check_run_post_attempts", "merge_window_post_attempts"} {
		var run int64
		if err := h.Store.Pool.QueryRow(ctx, `select received_run_id from `+table+` where head_sha = $1`, x.p).Scan(&run); err != nil || run != receivedRun {
			t.Errorf("%s holds the run %d of the create (%v), want the receipt's %d", table, run, err, receivedRun)
		}
	}
}

func TestTheWindowPrunesItsRowsOfClosedHeadsInBothJournals('''),
    ('import (\n\t"context"\n', 'import (\n\t"context"\n\t"fmt"\n'),
])
text = subprocess.run(["git", "-C", repo, "show", f"{commit}:{S}"], check=True, capture_output=True, text=True).stdout
gone = re.search(r"^func TestARecoveryKeepsTheReceiptThatItWaitedFor\(.*?^\}\n\n", text, re.S | re.M).group(0)
put(S, [(gone, "")])
put(A, [
    ("lets the window post a failure again.\n",
     "lets the window post a failure again.\n"
     "  One write of that release has the other order: its reservation deletes settled attempts over an hour old from `check_run_post_attempts` first.\n"
     "  Only another reservation of the same installation deletes those, and the budget's lock of the installation keeps the two apart.\n"),
    ("and a verdict that the earlier release wrote has `app_id` 0, which stands for the App that the server signs as.\n",
     "and a verdict that the earlier release wrote has `app_id` 0, which stands for the App that the server signs as, until GitHub shows its run.\n"),
])
