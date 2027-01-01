package cievents

import (
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// readHead compares the two reads of each head.
func TestTheEvidenceOfAHeadIsWhatItsRecordHolds(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	start := mins(0)
	receipt := func(sha, kind, context string) {
		w.exec(`insert into ci_receipt_debts
			(repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, received_at)
			values ($1, $2, $3, $4, 0, $5, 0, 'receipt of ' || $3 || $5, $6, 10, now())`, testRepo, testRepoID, sha, kind, context, testEpoch)
	}
	attempt := func(id int64, sha string) {
		w.attempt(attemptSeed{run: id + 1000, attempt: 1, suite: id, sha: sha, status: "in_progress", startedAt: &start, updatedAt: start, firstStored: start})
	}
	for i, row := range []struct {
		name     string
		seed     func(id int64, sha string)
		known    bool
		runs     []string
		statuses []string
	}{
		{"nothing", func(int64, string) {}, false, nil, nil},
		{"a run", func(id int64, sha string) {
			w.run(runRow{ID: id, HeadSHA: sha, runState: runState{Name: "build", Status: "queued"}, FirstDeliveryAt: &start})
		}, true, []string{"build"}, nil},
		{"a run under the repository's earlier name", func(id int64, sha string) {
			w.run(runRow{ID: id, Repo: "octo-org/earlier", HeadSHA: sha, runState: runState{Name: "build", Status: "queued"}, FirstDeliveryAt: &start})
		}, true, []string{"build"}, nil},
		{"a run with no state yet", func(id int64, sha string) {
			w.run(runRow{ID: id, HeadSHA: sha, BodyOmitted: true, FirstDeliveryAt: &start})
		}, true, nil, nil},
		{"a stub of a run", func(id int64, sha string) {
			w.run(runRow{ID: id, HeadSHA: sha, Stub: true, FirstStoredAt: start})
		}, false, nil, nil},
		{"a suite", func(id int64, sha string) {
			w.suite(suiteSeed{id: id, sha: sha, status: "queued", updatedAt: start, firstStored: start})
		}, true, nil, nil},
		{"a stub of a suite", func(id int64, sha string) {
			w.suite(suiteSeed{id: id, sha: sha, stub: true, firstStored: start})
		}, false, nil, nil},
		{"a stub of a suite with a workflow run attempt", func(id int64, sha string) {
			w.suite(suiteSeed{id: id, sha: sha, stub: true, firstStored: start})
			attempt(id, sha)
		}, true, nil, nil},
		{"a workflow run attempt of no stored suite", attempt, false, nil, nil},
		{"two statuses", func(_ int64, sha string) {
			statusAt(t, w.pool, sha, "ci/b", 2, start, uint64(w.nextSeq()))
			statusAt(t, w.pool, sha, "ci/a", 1, start, uint64(w.nextSeq()))
		}, true, nil, []string{"ci/a", "ci/b"}},
		{"a status without its body", func(_ int64, sha string) { w.statusMarker(sha, "ci/a", start) }, true, nil, nil},
		{"a status with a newer receipt", func(_ int64, sha string) {
			statusAt(t, w.pool, sha, "ci/a", 1, start, uint64(w.nextSeq()))
			receipt(sha, "status", "ci/a")
		}, true, nil, nil},
		{"a status beside a receipt of another", func(_ int64, sha string) {
			statusAt(t, w.pool, sha, "ci/a", 1, start, uint64(w.nextSeq()))
			receipt(sha, "status", "ci/b")
			receipt(sha, "check_run", "")
		}, true, nil, []string{"ci/a"}},
		{"a receipt alone", func(_ int64, sha string) { receipt(sha, "status", "ci/a") }, false, nil, nil},
	} {
		id := int64(8200 + 10*i)
		sha := headSHA(int(id))
		row.seed(id, sha)
		head := readHead(t, w.pool, testRepo, sha)
		var runs, statuses []string
		for _, run := range head.Runs {
			runs = append(runs, run.Name)
		}
		for _, status := range head.Statuses {
			statuses = append(statuses, status.Context)
		}
		if head.Known != row.known || !slices.Equal(runs, row.runs) || !slices.Equal(statuses, row.statuses) {
			t.Errorf("%s: known %t, runs %v, statuses %v; want %t, %v, %v", row.name, head.Known, runs, statuses, row.known, row.runs, row.statuses)
		}
	}
}

func TestOnlyATransactionWithOneSnapshotReadsHeads(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	activatedLongAgo(t, database.Pool)
	sha := headSHA(8300)
	wholeSuite(t, database.Pool, &sequence{}, 8310, 9310, sha, "build")
	want := readHead(t, database.Pool, testRepo, sha)
	counter := &storetest.StatementCounter{}
	pool := storetest.TracedStore(t, database, counter).Pool
	for _, row := range []struct {
		isolation pgx.TxIsoLevel
		reads     bool
	}{
		{pgx.ReadUncommitted, false},
		{pgx.ReadCommitted, false},
		{pgx.RepeatableRead, true},
		{pgx.Serializable, true},
	} {
		err := pgx.BeginTxFunc(t.Context(), pool, pgx.TxOptions{IsoLevel: row.isolation}, func(tx pgx.Tx) error {
			before := counter.Count()
			evidence, err := ReadEvidence(t.Context(), tx, testRepo, sha)
			if sent := counter.Count() - before; err != nil || sent != 1 || !evidence.Known || len(evidence.Runs) != 1 {
				t.Errorf("%s: the evidence took %d statements and answers %+v (%v), want one statement and one run", row.isolation, sent, evidence, err)
			}
			head, err := Read(t.Context(), tx, testRepo, sha)
			if row.reads && (err != nil || !reflect.DeepEqual(head, want)) {
				t.Errorf("%s: the record reads\n%+v (%v)\nwant\n%+v", row.isolation, head, err, want)
			}
			if !row.reads && (err == nil || head.Known) {
				t.Errorf("%s: the record reads %+v, want a refusal", row.isolation, head)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("%s: %v", row.isolation, err)
		}
	}
}
