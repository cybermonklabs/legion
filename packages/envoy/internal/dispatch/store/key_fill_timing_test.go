//go:build testhooks

package store

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	keyFillRoot      = "TestKeyFillsFinishBlocksAndDearestRows"
	keyFillRootFills = 8
)

var keyFillOwnRoots = map[string]string{
	"artifacts":               "Artifacts",
	"asks":                    "Asks",
	"comments":                "Comments",
	"embedding_window_states": "EmbeddingWindowStates",
	"embeddings":              "Embeddings",
	"events":                  "Events",
	"going_events":            "GoingEvents",
	"going_request_posts":     "GoingRequestPosts",
	"going_request_sources":   "GoingRequestSources",
	"messages":                "Messages",
	"write_suggestions":       "WriteSuggestions",
}

// TestEveryKeyFillIsTimedByOneRoot: the tests that it lists allow a transaction a tenth more than its limit, because
// their clock also holds the commit and its answer.
func TestEveryKeyFillIsTimedByOneRoot(t *testing.T) {
	t.Parallel()
	var roots []string
	for _, root := range []func(*testing.T){
		TestKeyFillsFinishBlocksAndDearestRowsArtifacts,
		TestKeyFillsFinishBlocksAndDearestRowsAsks,
		TestKeyFillsFinishBlocksAndDearestRowsComments,
		TestKeyFillsFinishBlocksAndDearestRowsContent1,
		TestKeyFillsFinishBlocksAndDearestRowsContent10,
		TestKeyFillsFinishBlocksAndDearestRowsContent2,
		TestKeyFillsFinishBlocksAndDearestRowsContent3,
		TestKeyFillsFinishBlocksAndDearestRowsContent4,
		TestKeyFillsFinishBlocksAndDearestRowsContent5,
		TestKeyFillsFinishBlocksAndDearestRowsContent6,
		TestKeyFillsFinishBlocksAndDearestRowsContent7,
		TestKeyFillsFinishBlocksAndDearestRowsContent8,
		TestKeyFillsFinishBlocksAndDearestRowsContent9,
		TestKeyFillsFinishBlocksAndDearestRowsDocument1,
		TestKeyFillsFinishBlocksAndDearestRowsDocument2,
		TestKeyFillsFinishBlocksAndDearestRowsDocument3,
		TestKeyFillsFinishBlocksAndDearestRowsDocument4,
		TestKeyFillsFinishBlocksAndDearestRowsEmbeddingWindowStates,
		TestKeyFillsFinishBlocksAndDearestRowsEmbeddings,
		TestKeyFillsFinishBlocksAndDearestRowsEvents,
		TestKeyFillsFinishBlocksAndDearestRowsGoing1,
		TestKeyFillsFinishBlocksAndDearestRowsGoingEvents,
		TestKeyFillsFinishBlocksAndDearestRowsGoingRequestPosts,
		TestKeyFillsFinishBlocksAndDearestRowsGoingRequestSources,
		TestKeyFillsFinishBlocksAndDearestRowsMessages,
		TestKeyFillsFinishBlocksAndDearestRowsPost1,
		TestKeyFillsFinishBlocksAndDearestRowsPost2,
		TestKeyFillsFinishBlocksAndDearestRowsPost3,
		TestKeyFillsFinishBlocksAndDearestRowsPost4,
		TestKeyFillsFinishBlocksAndDearestRowsProject1,
		TestKeyFillsFinishBlocksAndDearestRowsProject10,
		TestKeyFillsFinishBlocksAndDearestRowsProject2,
		TestKeyFillsFinishBlocksAndDearestRowsProject3,
		TestKeyFillsFinishBlocksAndDearestRowsProject4,
		TestKeyFillsFinishBlocksAndDearestRowsProject5,
		TestKeyFillsFinishBlocksAndDearestRowsProject6,
		TestKeyFillsFinishBlocksAndDearestRowsProject7,
		TestKeyFillsFinishBlocksAndDearestRowsProject8,
		TestKeyFillsFinishBlocksAndDearestRowsServer1,
		TestKeyFillsFinishBlocksAndDearestRowsWriteSuggestions,
	} {
		name := runtime.FuncForPC(reflect.ValueOf(root).Pointer()).Name()
		roots = append(roots, name[strings.LastIndex(name, ".")+1:])
	}
	slices.Sort(roots)
	groups := groupedKeyFills(t)
	timed := 0
	var want []string
	for _, group := range slices.Sorted(maps.Keys(groups)) {
		want = append(want, keyFillRoot+group)
		timed += len(groups[group])
		names := make([]string, len(groups[group]))
		for index, fill := range groups[group] {
			names[index] = fill.progress
		}
		t.Logf("KEY FILL ROOT %s%s: %d fills %v", keyFillRoot, group, len(names), names)
	}
	if !slices.Equal(roots, want) {
		t.Fatalf("the tests of the key fills are %v, want one for each group %v", roots, want)
	}
	if scheduled := len(scheduledKeyFills(t)); timed != scheduled {
		t.Fatalf("the tests time %d key fills, want each of the %d scheduled once", timed, scheduled)
	}
	t.Logf("KEY FILL CENSUS: %d fills, each timed by one of %d tests", timed, len(roots))
}

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsArtifacts(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsAsks(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsComments(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsContent1(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsContent10(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsContent2(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsContent3(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsContent4(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsContent5(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsContent6(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsContent7(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsContent8(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsContent9(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsDocument1(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsDocument2(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsDocument3(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsDocument4(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsEmbeddingWindowStates(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsEmbeddings(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsEvents(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsGoing1(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsGoingEvents(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsGoingRequestPosts(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsGoingRequestSources(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsMessages(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsPost1(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsPost2(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsPost3(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsPost4(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsProject1(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsProject10(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsProject2(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsProject3(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsProject4(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsProject5(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsProject6(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsProject7(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsProject8(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsServer1(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestKeyFillsFinishBlocksAndDearestRowsWriteSuggestions(t *testing.T) { proveKeyFills(t) }

//nolint:paralleltest // it waits out the server's bound.
func TestAKeyFillNamesTheTableWhoseDearestRowCannotFit(t *testing.T) {
	fills := slices.DeleteFunc(scheduledKeyFills(t), func(fill keyFill) bool { return fill.progress != "handoffs" })
	if len(fills) != 1 {
		t.Fatalf("the schedule fills handoffs %d times, want once", len(fills))
	}
	proof := openKeyFillProof(t, fills)
	changeRow(t, proof.database, fmt.Sprintf(`create function dear_key_fill_row() returns trigger language plpgsql as $$
		begin
			perform pg_sleep(%f);
			return null;
		end $$;
		create trigger dear_key_fill_row after update on handoffs for each row execute function dear_key_fill_row()`, proof.limit.Seconds()*1.2))
	settled := unsettledKeyFillRows(t, proof.database, fills[0])
	run, err := proof.run(t, fills[0], keyFillDearest, keyFillDearest)
	if err == nil || !ReadSQLState(err).Is(pgerrcode.QueryCanceled) || !strings.Contains(err.Error(), "fill the keys of handoffs: one row of handoffs") {
		t.Fatalf("a row dearer than %s made the fill answer %v, want an error that names handoffs", proof.limit, err)
	}
	for _, batch := range run.batches {
		if batch.rows != 0 {
			t.Errorf("the fill committed %d rows in %s, want none of a row that takes %s", batch.rows, batch.took, proof.limit*6/5)
		}
	}
	if left := unsettledKeyFillRows(t, proof.database, fills[0]) - settled; run.changed != 1 || left != 1 {
		t.Errorf("the fill left %d of %d rows without their keys, want its one row", left, run.changed)
	}
}

//nolint:paralleltest // it measures wall-clock spans against the server's bound.
func TestAKeyFillWithALongerLimitForOneRowWritesNoOtherTable(t *testing.T) {
	fills := slices.DeleteFunc(scheduledKeyFills(t), func(fill keyFill) bool { return fill.rowLimit == 0 })
	if len(fills) == 0 {
		t.Fatal("no key fill has a longer limit for one row")
	}
	proof := openKeyFillProof(t, fills)
	for _, fill := range fills {
		if fed := RowSecurityClasses.fedBy(fill.table); len(fed) != 1 {
			t.Errorf("the fill %s passes keys on to %v, want it to write its own table alone: a lock that it asks for after a long computation can have a save that waits for its row cancelled",
				fill.progress, slices.Sorted(maps.Keys(fed)))
		}
		if _, err := proof.run(t, fill, keyFillDearest, keyFillDearest); err != nil {
			t.Errorf("fill one row of %s, where a write of another table stops the fill: %v", fill.over, err)
		}
	}
}

func scheduledKeyFills(t *testing.T) []keyFill {
	t.Helper()
	fills := rowSecurityKeyFills()
	seen := map[string]bool{}
	for index := range fills {
		fill := &fills[index]
		if fill.progress == "" {
			fill.progress = fill.table
		}
		if fill.over == "" {
			fill.over = fill.table
		}
		if seen[fill.progress] {
			t.Fatalf("two key fills record their place as %s", fill.progress)
		}
		seen[fill.progress] = true
	}
	return fills
}

func keyFillFamily(fill keyFill) string {
	class := RowSecurityClasses[fill.table]
	var parent string
	if len(class.Parents) != 0 {
		parent = class.Parents[0].Table
	}
	switch {
	case strings.HasPrefix(fill.table, "going_"):
		return "Going"
	case class.Class == RowSecurityProject:
		return "Project"
	case class.Class == RowSecurityServer:
		return "Server"
	case parent == "artifacts", parent == "artifact_versions":
		return "Document"
	case parent == "asks", parent == "comments", parent == "messages":
		return "Post"
	default:
		return "Content"
	}
}

func groupedKeyFills(t *testing.T) map[string][]keyFill {
	t.Helper()
	families, groups := map[string][]keyFill{}, map[string][]keyFill{}
	for _, fill := range scheduledKeyFills(t) {
		if own := keyFillOwnRoots[fill.progress]; own != "" {
			groups[own] = []keyFill{fill}
			continue
		}
		family := keyFillFamily(fill)
		families[family] = append(families[family], fill)
	}
	for family, fills := range families {
		roots := (len(fills) + keyFillRootFills - 1) / keyFillRootFills
		for index, fill := range fills {
			group := fmt.Sprintf("%s%d", family, index%roots+1)
			groups[group] = append(groups[group], fill)
		}
	}
	return groups
}

func proveKeyFills(t *testing.T) {
	t.Helper()
	group := strings.TrimPrefix(t.Name(), keyFillRoot)
	fills := groupedKeyFills(t)[group]
	if len(fills) == 0 {
		t.Fatalf("no key fill belongs to the group %s", group)
	}
	proof := openKeyFillProof(t, fills)
	var dear, complete []string
	for _, fill := range fills {
		t.Run(fill.progress, func(t *testing.T) {
			block, err := proof.run(t, fill, 1, keyFillPlanted)
			if err != nil {
				t.Fatalf("the fill %s did not finish a block of %d rows of %s in parts, after %d tries that committed %v: %v", fill.progress, block.rows, fill.over, block.tries, block.batches, err)
			}
			t.Logf("KEY FILL BLOCK fill=%s table=%s over=%s block=%d rows=%d filled=%d mean_row_bytes=%.0f tries=%d committed=%d longest=%s limit=%s batches=%v",
				fill.progress, fill.table, fill.over, block.number, block.rows, block.changed, block.width, block.tries, len(block.batches), block.longest(), proof.limit, block.batches)
			row, err := proof.run(t, fill, keyFillDearest, keyFillDearest)
			if err != nil {
				t.Fatalf("the dearest row of %s, with %d sources, does not fit alone in the fill %s: %v", fill.over, row.sources, fill.progress, err)
			}
			fixture := keyFillFixtureOf(fill, keyFillDearest)
			if want := fixture.sources; row.sources != want {
				t.Errorf("the dearest row of %s names %d sources, want %d", fill.over, row.sources, want)
			}
			t.Logf("KEY FILL DEAREST ROW fill=%s table=%s over=%s row=%s sources=%d not_named=%v filled=%d took=%s limit=%s batches=%v",
				fill.progress, fill.table, fill.over, row.place, row.sources, row.absent, row.changed, row.repairTook(), proof.limit, row.batches)
			if row.repairTook() > proof.limit/2 {
				dear = append(dear, fmt.Sprintf("%s %s", fill.progress, row.repairTook()))
			}
			if block.changed == 0 {
				complete = append(complete, fill.table)
			}
			if fixture.scaled {
				proof.reportScale(t, fill, row)
			}
		})
	}
	t.Logf("KEY FILL OVER HALF THE LIMIT group=%s limit=%s: %v", group, proof.limit, dear)
	t.Logf("KEY FILL NOTHING TO REPAIR group=%s: %v; every stored row held its complete key before the fill", group, complete)
}

func (p keyFillProof) reportScale(t *testing.T, fill keyFill, small keyFillRun) {
	t.Helper()
	t.Logf("KEY FILL STATED SCALE fill=%s varied_sources=%d all_sources=%d took=%s limit=%s; no schema or API cap makes this a maximum",
		fill.progress, keyFillScale, small.sources, small.repairTook(), p.limit)
	large, err := p.run(t, fill, keyFillLarge, keyFillLarge)
	if err != nil {
		t.Fatalf("a row of %s with %d varied sources, a stated scale and not a maximum, does not fit alone in the fill %s: %v", fill.over, keyFillLargeScale, fill.progress, err)
	}
	if want := keyFillFixtureOf(fill, keyFillLarge).sources; large.sources != want {
		t.Fatalf("the larger row of %s names %d sources, want %d", fill.over, large.sources, want)
	}
	t.Logf("KEY FILL STATED SCALE fill=%s varied_sources=%d all_sources=%d took=%s limit=%s; no schema or API cap makes this a maximum",
		fill.progress, keyFillLargeScale, large.sources, large.repairTook(), p.limit)
	grew := large.repairTook() - small.repairTook()
	if grew <= 0 {
		t.Logf("KEY FILL ESTIMATE fill=%s: none, since the time did not grow from %d to %d varied sources", fill.progress, keyFillScale, keyFillLargeScale)
		return
	}
	each := float64(grew) / (keyFillLargeScale - keyFillScale)
	crossing := keyFillLargeScale + float64(p.limit-large.repairTook())/each
	t.Logf("KEY FILL ESTIMATE fill=%s: a straight line through these two times passes %s at about %.0f varied sources; this is an estimate, not a measurement", fill.progress, p.limit, crossing)
}

type keyFillBatch struct {
	rows int64
	took time.Duration
}

func (b keyFillBatch) String() string { return fmt.Sprintf("%d/%s", b.rows, b.took) }

type keyFillMeter struct {
	mu            sync.Mutex
	began         time.Time
	open          bool
	filled, saved int64
	tries         int
	batches       []keyFillBatch
}

func (m *keyFillMeter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	m.mu.Lock()
	defer m.mu.Unlock()
	if data.SQL == keyFillTransactionSetting || data.SQL == keyFillRowTransactionSetting {
		m.began, m.open, m.saved = time.Now(), true, m.filled
		m.tries++
	}
	if m.open && strings.HasPrefix(strings.TrimSpace(data.SQL), "update key_fills set") {
		m.saved, _ = data.Args[3].(int64)
	}
	return ctx
}

func (m *keyFillMeter) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.open || data.Err != nil || data.CommandTag.String() != "COMMIT" {
		return
	}
	m.batches = append(m.batches, keyFillBatch{rows: m.saved - m.filled, took: time.Since(m.began)})
	m.filled, m.open = m.saved, false
}

func (m *keyFillMeter) take() (tries int, batches []keyFillBatch) {
	m.mu.Lock()
	defer m.mu.Unlock()
	tries, batches = m.tries, m.batches
	m.open, m.filled, m.saved, m.tries, m.batches = false, 0, 0, 0, nil
	return tries, batches
}

type keyFillProof struct {
	database *Store
	meter    *keyFillMeter
	limit    time.Duration
}

func openKeyFillProof(t *testing.T, fills []keyFill) keyFillProof {
	t.Helper()
	meter := &keyFillMeter{}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.Tracer = meter })
	clock := clocktest.New(time.Unix(0, 0))
	clock.MoveAtEachArm(t)
	database.locking.Clock = clock
	sources := keyFillSourceRows()
	clones := slices.Clone(sources)
	var stored []string
	for _, fill := range fills {
		fixture := keyFillFixtureOf(fill, keyFillDearest)
		clones = slices.Concat(clones, fixture.beside, fixture.named)
		stored = append(stored, fill.over)
	}
	for _, clone := range clones {
		stored = append(stored, clone.relation)
	}
	slices.Sort(stored)
	seedContentProjects(t, database)
	seedContentCatalog(t, database, slices.Compact(stored))
	ctx := testwait.Context(t)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		for _, source := range sources {
			if err := cloneKeyFillRows(ctx, tx, source, 1, max(source.rows, keyFillDearest)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("store the rows that the filled rows take their keys from: %v", err)
	}
	if err := database.fillKeys(ctx, discardLog, RowSecurityClasses, fills); err != nil {
		t.Fatalf("fill the catalog's own rows: %v", err)
	}
	return keyFillProof{database: database, meter: meter, limit: keyFillDeadlockTimeout(t, database) / 2}
}

type keyFillRun struct {
	number  int64
	rows    int
	width   float64
	place   string
	changed int64
	sources int
	absent  []string
	tries   int
	batches []keyFillBatch
}

func (r keyFillRun) longest() time.Duration {
	var longest time.Duration
	for _, batch := range r.batches {
		longest = max(longest, batch.took)
	}
	return longest
}

func (r keyFillRun) repairTook() time.Duration {
	for _, batch := range r.batches {
		if batch.rows != 0 {
			return batch.took
		}
	}
	return r.longest()
}

func (p keyFillProof) run(t *testing.T, fill keyFill, first, last int) (keyFillRun, error) {
	t.Helper()
	ctx := testwait.Context(t)
	settled := unsettledKeyFillRows(t, p.database, fill)
	run, repairs := p.plant(t, fill, first, last)
	run.changed = unsettledKeyFillRows(t, p.database, fill) - settled
	owed := int64(run.rows)
	if repairs := keyFillFixtureOf(fill, last).repairs; first == last && repairs != 0 {
		owed = int64(repairs)
	}
	switch {
	case repairs && run.changed != owed:
		t.Fatalf("the %d planted rows of %s lack %d keys that the fill %s gives them, want %d", run.rows, fill.over, run.changed, fill.progress, owed)
	case !repairs && (run.changed != 0 || settled != 0):
		t.Fatalf("%d stored and %d planted rows of %s lack their keys, want none of a table whose rows state their own", settled, run.changed, fill.over)
	}
	if first == last {
		run.sources, run.absent = p.sourcesOf(t, fill, run.place)
		p.database.Pool.pool.Reset()
	}
	changeRow(t, p.database, `insert into key_fills (table_name, next_block) values ($1, $2)
		on conflict (table_name) do update set next_block = excluded.next_block, stale = 0, filled = 0, done_at = null`, fill.progress, run.number)
	if fill.waitsFor != nil {
		endStepsBeforeDirectPosts(t, p.database)
	}
	p.meter.take()
	err := p.database.fillKeys(ctx, discardLog, RowSecurityClasses, []keyFill{fill})
	run.tries, run.batches = p.meter.take()
	if err != nil {
		return run, err
	}
	if left := unsettledKeyFillRows(t, p.database, fill) - settled; left != 0 {
		t.Errorf("the fill %s left %d of %d rows without their expected keys", fill.progress, left, run.changed)
	}
	if record := readKeyFill(t, p.database, fill.progress); !record.done || record.filled != run.changed {
		t.Errorf("the fill %s records %+v, want done with %d rows", fill.progress, record, run.changed)
	}
	var committed int64
	for _, batch := range run.batches {
		committed += batch.rows
		if batch.took >= p.limit+p.limit/10 {
			t.Errorf("a transaction of the fill %s on %s committed %d rows after %s, past its limit of %s", fill.progress, fill.over, batch.rows, batch.took, p.limit)
		}
	}
	if len(run.batches) == 0 || committed != run.changed {
		t.Errorf("the %d committed transactions of the fill %s hold %d rows, want %d", len(run.batches), fill.progress, committed, run.changed)
	}
	if cleanup := keyFillFixtureOf(fill, last).cleanup; cleanup != "" {
		changeRow(t, p.database, cleanup)
	}
	return run, nil
}

func (p keyFillProof) plant(t *testing.T, fill keyFill, first, last int) (run keyFillRun, repairs bool) {
	t.Helper()
	ctx := testwait.Context(t)
	fixture := keyFillFixtureOf(fill, last)
	row := map[string]string{}
	if !fixture.inPlace {
		row = keyFillIdentity(t, p.database, fill, fixture.row)
	}
	clones := fixture.beside
	if first == last {
		maps.Copy(row, fixture.dearest)
		clones = slices.Concat(clones, fixture.named)
	}
	repairs = fill.over != fill.table || fixture.keyed
	var emptied []string
	if !repairs {
		stripped := keyFillStrippedColumns(t, p.database, fill.table)
		for _, column := range stripped {
			row[column] = `null`
			emptied = append(emptied, pgx.Identifier{column}.Sanitize()+" = null")
		}
		repairs = len(stripped) != 0
	}
	table := pgx.Identifier{"public", fill.over}.Sanitize()
	const planted = `t.xmin = pg_current_xact_id()::xid`
	const block = `split_part(trim(both '()' from t.ctid::text), ',', 1)::bigint`
	err := pgx.BeginFunc(ctx, p.database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		if fixture.guard != "" {
			if _, err := tx.Exec(ctx, `alter table `+table+` disable trigger `+fixture.guard); err != nil {
				return err
			}
		}
		if fixture.clear != "" {
			if _, err := tx.Exec(ctx, fixture.clear); err != nil {
				return err
			}
		}
		if fixture.inPlace {
			if _, err := tx.Exec(ctx, `update `+table+` set `+strings.Join(emptied, ", ")); err != nil {
				return err
			}
		} else if err := cloneKeyFillRows(ctx, tx, keyFillClone{relation: fill.over, row: row}, first, last); err != nil {
			return err
		}
		for _, clone := range clones {
			from, to := first, last
			if clone.rows != 0 {
				from, to = 1, clone.rows
			}
			if err := cloneKeyFillRows(ctx, tx, clone, from, to); err != nil {
				return err
			}
		}
		if err := tx.QueryRow(ctx, `select `+block+`, count(*)::int, avg(pg_column_size(t))::float8, min(t.ctid::text)
			from `+table+` t where `+planted+` group by 1 order by 2 desc, 1 desc limit 1`).Scan(&run.number, &run.rows, &run.width, &run.place); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from `+table+` t where `+planted+` and `+block+` <> $1`, run.number); err != nil {
			return err
		}
		if fixture.guard != "" {
			if _, err := tx.Exec(ctx, `alter table `+table+` enable always trigger `+fixture.guard); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("plant rows %d to %d of %s for the fill %s: %v", first, last, fill.over, fill.progress, err)
	}
	return run, repairs
}

func keyFillStrippedColumns(t *testing.T, database *Store, table string) []string {
	t.Helper()
	if !slices.Contains(itemClaimTables, table) {
		_, stripped := rowSecurityStoredProtection(t, database, table)
		return stripped
	}
	var stripped []string
	for _, column := range rowSecurityStoredColumns(RowSecurityClasses, table) {
		stripped = append(stripped, column.Name)
	}
	return stripped
}

func (p keyFillProof) sourcesOf(t *testing.T, fill keyFill, place string) (named int, absent []string) {
	t.Helper()
	var places, missing []string
	source := func(table, on string) {
		from := " from public." + table + " p where " + on
		places = append(places, "select "+QuoteLiteral(table)+" || p.tableoid::text || p.ctid::text as place"+from)
		missing = append(missing, "case when not exists (select"+from+") then "+QuoteLiteral(table)+" end")
	}
	switch fill.progress {
	case "agent_sessions":
		places = []string{`select t.actor ->> 'id' as place`, `select t.actor -> 'act' ->> 'session'`}
	case "agent_sessions_projects":
		source("events", `p.actor ->> 'kind' = 'session' and p.actor ->> 'id' = t.id`)
	case "session_titles_writer":
		source("events", `p.actor ->> 'kind' = 'session' and p.actor ->> 'id' = t.session_id and p.created_at = t.titled_at`)
	case "comment_deliveries_error_author", "message_deliveries_error_author":
		source("events", errorReceipts[fill.table].of("t", "p"))
	case "comment_deliveries_error_receipts", "message_deliveries_error_receipts":
		source("events", errorReceipts[fill.over].of("t", "p"))
	case directPostBroadcastsStep, directPostRequestKeysStep:
		source("broadcasts", `p.id = t.broadcast_id`)
	case replyPreviewsStep:
		source("events", `p.type like 'message.%' and p.payload ->> 'id' = t.id::text and p.payload ? 'reply_body'`)
	case directPostsStep:
		source("events", `p.type = 'comment.created' and p.payload ->> 'id' = t.id::text`)
	case "definitions_answer_author":
		source("agent_sessions", `p.id = t.writer and p.placed_by_broker`)
	case "pull_request_heads_item_claims":
		source("issues", `p.key = any(t.commit_keys)`)
	case "delivery_pull_requests_item_claims":
		source("issues", `p.key = any(t.attribution_commit_keys)`)
	case "search_records":
		source("agent_sessions", `t.caller_kind = 'session' and p.id = t.caller_id`)
	case "search_opened_hits":
		source("search_records", `p.id = t.search_id`)
	default:
		for _, held := range RowSecurityClasses.stampSources(fill.over) {
			source(held.Table, held.On)
		}
	}
	if len(places) == 0 {
		return 0, nil
	}
	statement := `select (select count(distinct held.place) from (` + strings.Join(places, " union all ") + `) held)::int,
		array_remove(array[` + strings.Join(missing, ", ") + `]::text[], null)
		from ` + pgx.Identifier{"public", fill.over}.Sanitize() + ` t where t.ctid = $1::tid`
	if err := p.database.Pool.QueryRow(t.Context(), statement, place).Scan(&named, &absent); err != nil {
		t.Fatalf("count the sources of the row %s of %s: %v", place, fill.over, err)
	}
	return named, absent
}

func unsettledKeyFillRows(t *testing.T, database *Store, fill keyFill) int64 {
	t.Helper()
	var statement string
	switch fill.progress {
	case "agent_sessions":
		statement = `select count(distinct writer.session) from public.events t
			cross join lateral (values (case when t.actor ->> 'kind' = 'session' then t.actor ->> 'id' end), (t.actor -> 'act' ->> 'session')) writer(session)
			where writer.session <> '' and not exists (select from public.agent_sessions held
				where held.id = writer.session and (held.project_key is not null or held.owner = 'session:' || writer.session))`
	case "agent_sessions_projects":
		statement = `select count(*) from public.agent_sessions t where t.project_key is null and exists (select from public.events e
			join public.projects known on known.key = e.actor ->> 'project' where e.actor ->> 'kind' = 'session' and e.actor ->> 'id' = t.id)`
	case "session_titles_writer":
		statement = `select count(*) from public.session_titles t where exists (select from public.events e
			where e.actor ->> 'kind' = 'session' and e.actor ->> 'id' = t.session_id and e.created_at = t.titled_at
				and e.actor -> 'origin' ->> 'session_title' = t.title and t.writer_actor is distinct from e.actor)`
	case "comment_deliveries_error_author", "message_deliveries_error_author":
		statement = `select count(*) from public.` + fill.table + ` t where exists (select from public.events e
			where ` + errorReceipts[fill.table].of("t", "e") + ` and t.error_author is distinct from e.actor)`
	case "comment_deliveries_error_receipts", "message_deliveries_error_receipts":
		statement = `select count(*) from public.` + fill.over + ` t join public.events e on ` + errorReceipts[fill.over].of("t", "e") + `
			where not t.target_project_keys <@ e.target_project_keys`
	case directPostBroadcastsStep:
		statement = `select count(*) from public.broadcasts t where exists (select from public.comments c
			where c.broadcast_id = t.id and not t.target_project_keys @> array[c.project_key])`
	case directPostRequestKeysStep:
		statement = `select count(*) from public.request_keys t join public.broadcasts b on b.id::text = t.recovery ->> 'broadcast_id'
			where exists (select from public.comments c where c.broadcast_id = b.id) and not b.target_project_keys <@ t.target_project_keys`
	case replyPreviewsStep:
		statement = `select count(*) from public.messages t join public.messages p on p.id = t.in_reply_to
			join public.events e on e.type like 'message.%' and e.payload ->> 'id' = t.id::text and e.payload ? 'reply_body'
			where not p.project_key = any(e.target_project_keys || e.subject_project)`
	case directPostsStep:
		statement = `select count(*) from public.events t join public.comments c on c.id::text = t.payload ->> 'id' and c.direct_session_id is not null
			where t.type = 'comment.created' and t.subject_project is distinct from c.project_key`
	case "definitions_answer_author":
		statement = `select count(*) from public.definitions t join public.agent_sessions p on p.id = t.writer and p.placed_by_broker
			where t.agent_answer is not null and p.project_key is not null and not t.copied_project_keys @> array[p.project_key]`
	case "pull_request_heads_item_claims", "delivery_pull_requests_item_claims":
		statement = `select count(*) from public.` + fill.table + ` t where not exists (select from public.pull_request_items i
			where i.repo = ` + ItemRepositorySQL("t.repo") + ` and i.number = t.number and i.item_claim_issue_keys = t.item_claim_issue_keys)`
	case "pull_request_items", "pull_request_item_heads":
		statement = `select count(*) from public.` + fill.table + ` where target_project_keys is null`
	default:
		metadata := rowSecurityMetadataOf(t, fill.table)
		stored, expected := make([]string, len(metadata.Columns)), make([]string, len(metadata.Columns))
		for index, column := range metadata.Columns {
			stored[index] = "t." + pgx.Identifier{column.Name}.Sanitize()
			expected[index] = "k." + pgx.Identifier{"key_" + column.Name}.Sanitize()
		}
		statement = `select count(*) from ` + pgx.Identifier{"public", fill.table}.Sanitize() + ` t
			where row(` + strings.Join(stored, ", ") + `) is distinct from (select row(` + strings.Join(expected, ", ") + `) from (` + metadata.ExpectedKeys + `) k)
				or (` + metadata.Complete + `) is not true`
	}
	var rows int64
	if err := database.Pool.QueryRow(t.Context(), statement).Scan(&rows); err != nil {
		t.Fatalf("count the rows that the fill %s still owes their keys: %v", fill.progress, err)
	}
	return rows
}
