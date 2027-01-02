package cievents

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func lockReceiptObject(ctx context.Context, tx pgx.Tx, receipt string) error {
	_, err := advisorystore.LockCILosses([]string{receipt}).Exec(ctx, tx)
	return err
}

// TestReceiptsOfABatchAreStoredAsOneByOne applies a batch of receipts in one insert and one by one,
// each in a database of its own, and wants the same rows and the same results: a receipt that comes
// twice is stored as its first copy, one whose delivery is applied is not stored and one whose
// delivery is applied and held back is, and each receipt of an object takes the reads that the
// object's receipts had before the batch, in its own epoch.
// Mutants: the insert takes the last of two copies; it takes no earlier reads; it stores the receipt
// of an applied delivery.
func TestReceiptsOfABatchAreStoredAsOneByOne(t *testing.T) {
	t.Parallel()
	together, apart := storetest.Open(t), storetest.Open(t)
	sent := &storetest.SentStatements{}
	recorded := storetest.SentStore(t, together, sent, storetest.SentStoreWithMaxConns(1)).Pool
	for _, pool := range []*store.Pool{together.Pool, apart.Pool} {
		if _, err := pool.Exec(t.Context(), `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt,
				delivery_guid, stream_epoch, raw_seq, received_at, claimed_through, answered_through, receipt_seq, raw_stream)
			values ('octo-org/octo-repo', 1, $1, 'check_run', 91, '', 0, 'stored', 700, 20, now(), 40, 30, 1, 'ENVOY_CI_COPIES')`, readerSHA); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(t.Context(), `insert into applied_deliveries (delivery_id, effect) values ('applied', 'ci_check_run'), ('held', 'ci_check_run')`); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(t.Context(), `insert into ci_event_held (delivery_id, effect) values ('held', 'ci_check_run')`); err != nil {
			t.Fatal(err)
		}
	}
	batch := []struct {
		raw    Raw
		stored string
	}{
		{splitReceipt(t, 91, "first", 700, 50, 11, 900), "91 first 700:50 by 11, claimed 40, answered 30"},
		{splitReceipt(t, 91, "first", 700, 51, 12, 900), ""},
		{splitReceipt(t, 91, "second", 700, 52, 13, 900), "91 second 700:52 by 13, claimed 40, answered 30"},
		{splitReceipt(t, 92, "applied", 700, 53, 14, 900), ""},
		{splitReceipt(t, 92, "held", 700, 54, 15, 900), "92 held 700:54 by 15, claimed 0, answered 0"},
		{splitReceipt(t, 91, "stored", 700, 55, 16, 900), ""},
		{splitReceipt(t, 91, "epoch", 701, 56, 17, 900), "91 epoch 701:56 by 17, claimed 0, answered 0"},
		{splitReceipt(t, 93, "refused", 0, 57, 18, 900), ""},
	}
	var raws []Raw
	want := []string{"91 stored 700:20 by 1, claimed 40, answered 30"}
	for _, receipt := range batch {
		raws = append(raws, receipt.raw)
		if receipt.stored != "" {
			want = append(want, receipt.stored)
		}
	}
	slices.Sort(want)

	from := sent.RoundTripCount()
	inOne, back := applyAsTheIntake(t, recorded, NewRegistry(), raws)
	inserts := 0
	for _, trip := range sent.RoundTripsSince(from) {
		for _, statement := range trip.Statements {
			if strings.Contains(statement.SQL, "insert into ci_receipt_debts") {
				inserts++
			}
		}
	}
	if inserts != 1 || back != "" {
		t.Errorf("the batch's receipts took %d inserts and went back for %q, want one insert and no way back", inserts, back)
	}
	alone := applyOneByOne(t, apart.Pool, NewRegistry(), raws)
	for i, receipt := range batch {
		if len(inOne[i].Applied) != min(len(receipt.stored), 1) {
			t.Errorf("receipt %d = %s, want it stored: %t", i, resultText(inOne[i]), receipt.stored != "")
		}
		if got, single := resultText(inOne[i]), resultText(alone[i]); got != single {
			t.Errorf("receipt %d in the batch = %s, alone = %s", i, got, single)
		}
	}
	for where, pool := range map[string]*store.Pool{"in one insert": together.Pool, "one by one": apart.Pool} {
		rows, err := pool.Query(t.Context(), `select object_id, delivery_guid, stream_epoch, raw_seq, receipt_seq, claimed_through, answered_through from ci_receipt_debts`)
		if err != nil {
			t.Fatal(err)
		}
		stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
			var object, epoch, raw, receipt, claimed, answered int64
			var guid string
			err := row.Scan(&object, &guid, &epoch, &raw, &receipt, &claimed, &answered)
			return fmt.Sprintf("%d %s %d:%d by %d, claimed %d, answered %d", object, guid, epoch, raw, receipt, claimed, answered), err
		})
		slices.Sort(stored)
		if err != nil || !slices.Equal(stored, want) {
			t.Errorf("%s the receipts are stored as\n  %s\n(%v), want\n  %s", where, strings.Join(stored, "\n  "), err, strings.Join(want, "\n  "))
		}
	}
}

// TestABatchDoesNotKeepAClaimThatIsGivenBackMeanwhile gives an object's claim back, under the
// object's lock, while a batch with two new receipts of the object goes in, and wants no receipt of
// the object to hold the claim after both have committed.
// Mutant: the batch goes in without the objects' locks.
func TestABatchDoesNotKeepAClaimThatIsGivenBackMeanwhile(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), storetest.Open(t).Pool
	if _, err := pool.Exec(ctx, `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt,
			delivery_guid, stream_epoch, raw_seq, received_at, claimed_through, answered_through, receipt_seq, raw_stream, claimed_at)
		values ('octo-org/octo-repo', 1, $1, 'check_run', 91, '', 0, 'claimed', 700, 20, now(), 40, 0, 1, $2, now())`,
		readerSHA, cievidence.CopiesStream); err != nil {
		t.Fatal(err)
	}
	release, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = release.Rollback(context.WithoutCancel(ctx)) }()
	object := lanerepair.Object{Kind: contracts.GithubCheckRun, Repo: "octo-org/octo-repo", HeadSHA: readerSHA, ID: 91}
	if err := lockReceiptObject(ctx, release, receiptLockKey(cievidence.CopiesStream, 700, object)); err != nil {
		t.Fatal(err)
	}
	if _, err := release.Exec(ctx, `update ci_receipt_debts set claimed_through = 0, claimed_at = null where object_id = 91`); err != nil {
		t.Fatal(err)
	}
	var batch []Message
	for i, delivery := range []string{"first", "second"} {
		batch = append(batch, Message{PublishedAt: time.Now(), StreamSeq: uint64(1000 + i), Receipt: &contracts.GitHubCIReceipt{
			Repository: contracts.GitHubCIReceiptRepository{FullName: object.Repo, ID: 1}, HeadSHA: readerSHA, Kind: object.Kind,
			ObjectID: 91, DeliveryGUID: delivery, RawStream: cievidence.CopiesStream, RawSequence: uint64(50 + i), RawEpoch: 700,
		}})
	}
	applied := make(chan error, 1)
	go func() {
		applied <- pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			_, err := applyReceipts(ctx, tx, batch)
			return err
		})
	}()
	for wentOn := false; !wentOn; {
		select {
		case err := <-applied:
			applied <- err
			wentOn = true
		case <-time.After(10 * time.Millisecond):
			if err := pool.QueryRow(ctx, `select exists (select 1 from pg_locks l join pg_database d on d.oid = l.database
				where d.datname = current_database() and l.locktype = 'advisory' and not l.granted)`).Scan(&wentOn); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := release.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-applied; err != nil {
		t.Fatal(err)
	}
	var receipts, claimed int
	if err := pool.QueryRow(ctx, `select count(*), count(*) filter (where claimed_through <> 0 or claimed_at is not null)
		from ci_receipt_debts where object_id = 91`).Scan(&receipts, &claimed); err != nil {
		t.Fatal(err)
	}
	if receipts != 3 || claimed != 0 {
		t.Errorf("%d of the object's %d receipts hold the claim that was given back, want none of 3", claimed, receipts)
	}
}

// TestTheRepairGetsNoLockOfABatchThatGoesIn tries the lock of a receipt's object, as the claim of a
// page does, while the transaction of a batch with that receipt is open and after it has ended.
// Mutant: the batch locks the object's key without the registry's prefix (the first try gets it).
func TestTheRepairGetsNoLockOfABatchThatGoesIn(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), storetest.Open(t).Pool
	object := lanerepair.Object{Kind: contracts.GithubCheckRun, Repo: "octo-org/octo-repo", HeadSHA: readerSHA, ID: 91}
	granted := func() (keys []string) {
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			rows, err := advisorystore.TryCILosses([]string{receiptLockKey(cievidence.CopiesStream, 700, object)}).Query(ctx, tx)
			if err != nil {
				return err
			}
			keys, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return keys
	}
	batch, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = batch.Rollback(context.WithoutCancel(ctx)) }()
	applied, err := applyReceipts(ctx, batch, []Message{{PublishedAt: time.Now(), StreamSeq: 1000, Receipt: &contracts.GitHubCIReceipt{
		Repository: contracts.GitHubCIReceiptRepository{FullName: object.Repo, ID: 1}, HeadSHA: readerSHA, Kind: object.Kind,
		ObjectID: 91, DeliveryGUID: "first", RawStream: cievidence.CopiesStream, RawSequence: 50, RawEpoch: 700,
	}}})
	if err != nil || !applied[0].Changed {
		t.Fatalf("the batch stored %+v (%v), want its receipt", applied, err)
	}
	if keys := granted(); len(keys) != 0 {
		t.Errorf("beside the open batch the repair gets the lock of %q, want none", keys)
	}
	if err := batch.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if keys := granted(); len(keys) != 1 {
		t.Errorf("after the batch the repair gets the locks %q, want the object's", keys)
	}
}

// TestABatchAndTheRepairDoNotDeadlockOverTheirReceipts lets the repair and a batch wait at the same
// time for the locks of the same two claimed objects, whose receipts stand in the batch in the
// opposite order of their lock keys, and wants both to end, also where another message of the batch
// stands between the two receipts, which are then two inserts.
// The case that takes the batch's locks one by one, in the order of its receipts, is the control: it
// ends in a deadlock.
func TestABatchAndTheRepairDoNotDeadlockOverTheirReceipts(t *testing.T) {
	t.Parallel()
	between := decodeRaw(rawOf(t, runDelivery(t, 93, 501, readerSHA, "build", stamp(1), time.Time{}, 1002)))
	for name, test := range map[string]struct {
		take func(ctx context.Context, pool *store.Pool, tx pgx.Tx, batch []Message, keys []string) error
		want string
	}{
		"a batch with a message between its receipts": {take: func(ctx context.Context, pool *store.Pool, tx pgx.Tx, batch []Message, _ []string) error {
			messages, results := []decoded{{msg: batch[0]}, between, {msg: batch[1]}}, make([]Result, 3)
			if err := lockBatch(ctx, tx, NewRegistry(), messages); err != nil {
				return err
			}
			_, err := applyMessages(ctx, pool, tx, NewRegistry(), messages, results)
			if err == nil && (len(results[0].Applied) != 1 || len(results[2].Applied) != 1) {
				err = fmt.Errorf("the batch answers %+v, want both receipts stored", results)
			}
			return err
		}},
		"the batch as it is applied": {take: func(ctx context.Context, _ *store.Pool, tx pgx.Tx, batch []Message, _ []string) error {
			applied, err := applyReceipts(ctx, tx, batch)
			if err == nil && (!applied[0].Changed || !applied[1].Changed) {
				err = fmt.Errorf("the batch stored %+v, want both receipts", applied)
			}
			return err
		}},
		"one lock after the other": {want: pgerrcode.DeadlockDetected, take: func(ctx context.Context, _ *store.Pool, tx pgx.Tx, _ []Message, keys []string) error {
			for _, key := range keys {
				if err := lockReceiptObject(ctx, tx, key); err != nil {
					return err
				}
			}
			return nil
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, pool := t.Context(), storetest.Open(t).Pool
			repair := &RepairStep{Publisher: &lanerepair.Publisher{}}
			stream := repair.Publisher.CopyStream()
			objects := map[string]lanerepair.Object{}
			var keys []string
			for _, id := range []int64{91, 92} {
				object := lanerepair.Object{Kind: contracts.GithubCheckRun, Repo: "octo-org/octo-repo", HeadSHA: readerSHA, ID: id}
				key := receiptLockKey(stream, 700, object)
				objects[key], keys = object, append(keys, key)
				if _, err := pool.Exec(ctx, `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt,
						delivery_guid, stream_epoch, raw_seq, received_at, claimed_through, answered_through, receipt_seq, raw_stream, claimed_at)
					values ($1, 1, $2, 'check_run', $3, '', 0, 'claimed-' || $3::bigint, 700, 20, now(), 40, 0, $3, $4, now())`,
					object.Repo, readerSHA, id, stream); err != nil {
					t.Fatal(err)
				}
			}
			if err := pool.QueryRow(ctx, `select array_agg(key order by hashtextextended('ci-loss:' || key, 0) desc) from unnest($1::text[]) as k(key)`,
				keys).Scan(&keys); err != nil {
				t.Fatal(err)
			}
			var batch []Message
			for i, key := range keys {
				batch = append(batch, Message{PublishedAt: time.Now(), StreamSeq: uint64(1000 + i), Receipt: &contracts.GitHubCIReceipt{
					Repository: contracts.GitHubCIReceiptRepository{FullName: objects[key].Repo, ID: 1}, HeadSHA: readerSHA, Kind: objects[key].Kind,
					ObjectID: uint64(objects[key].ID), DeliveryGUID: fmt.Sprintf("new-%d", i), RawStream: stream, RawSequence: uint64(50 + i), RawEpoch: 700,
				}})
			}

			gate, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = gate.Rollback(context.WithoutCancel(ctx)) }()
			if err := lockReceiptObject(ctx, gate, keys[1]); err != nil {
				t.Fatal(err)
			}
			ended := make(chan error, 2)
			start := func(who string, waiting int, take func(tx pgx.Tx) error) {
				go func() { ended <- pgx.BeginFunc(ctx, pool, take) }()
				testwait.Until(t, who+" to wait for a lock", func() (int, bool) {
					var blocked int
					if err := pool.QueryRow(ctx, `select count(*) from pg_locks l join pg_database d on d.oid = l.database
						where d.datname = current_database() and l.locktype = 'advisory' and not l.granted`).Scan(&blocked); err != nil {
						t.Fatal(err)
					}
					return blocked, blocked == waiting
				})
			}
			start("the repair", 1, func(tx pgx.Tx) error {
				return repair.lockReceiptObjects(ctx, tx, 700, []lanerepair.Object{objects[keys[1]], objects[keys[0]]})
			})
			start("the batch", 2, func(tx pgx.Tx) error { return test.take(ctx, pool, tx, batch, keys) })
			if err := gate.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			var codes []string
			for range 2 {
				err := testwait.Receive(t, "the repair and the batch to end", ended)
				var refused *pgconn.PgError
				switch {
				case errors.As(err, &refused):
					codes = append(codes, refused.Code)
				case err != nil:
					t.Error(err)
				}
			}
			if want := slices.DeleteFunc([]string{test.want}, func(code string) bool { return code == "" }); !slices.Equal(codes, want) {
				t.Errorf("the repair and the batch end with the SQLSTATEs %q, want %q", codes, want)
			}
		})
	}
}
