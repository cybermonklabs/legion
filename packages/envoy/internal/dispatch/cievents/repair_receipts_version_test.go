//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
)

type versionRig struct {
	t                   *testing.T
	pool                *store.Pool
	js                  natsgo.JetStreamContext
	copyEpoch           int64
	receiptSeq          uint64
	published           uint64
	step                *RepairStep
	graphQL, rest       atomic.Int32
	graphQLAt, restList func(context string) string
}

func newVersionRig(t *testing.T) *versionRig {
	t.Helper()
	ctx := t.Context()
	rig := &versionRig{t: t, pool: storetest.Open(t).Pool}
	_, url := testnats.Start(t)
	client := bustest.Client(t, url, bustest.Answered(t, bus.WithEnvironment(testnats.SeedOnly("")))...)
	js, err := client.Connection().JetStream()
	if err != nil {
		t.Fatal(err)
	}
	rig.js = js
	if err := bustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatal(err)
	}
	cfg := bus.StreamConfig()
	cfg.Replicas, cfg.MaxBytes = 1, 1<<20
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	for seq := uint64(1); seq <= 6; seq++ {
		if ack, err := js.Publish(cievidence.CopiesSubjectPrefix+"octo-org.octo-repo.status.success", []byte("copy")); err != nil || ack.Sequence != seq {
			t.Fatalf("store copy %d: %v, %v", seq, ack, err)
		}
	}
	info, err := client.CIStreamInfo(ctx, cievidence.CopiesStream)
	if err != nil {
		t.Fatal(err)
	}
	rig.copyEpoch = info.Epoch
	if _, err := rig.pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at)
		values ($1,0,$2,6,now(),now())`, bus.DispatchCICopiesPosition, rig.copyEpoch); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(ctx, `insert into ci_loss_recovery (stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase)
		values ($1,1,6,6,now(),now(),'ready')`, rig.copyEpoch); err != nil {
		t.Fatal(err)
	}
	app := newReaderRig(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method+" "+r.URL.Path == "GET /repos/octo-org/octo-repo/installation":
			fmt.Fprint(w, `{"id":1,"app_slug":"cievents","permissions":{"statuses":"read","metadata":"read"}}`)
		case r.Method+" "+r.URL.Path == "POST /app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"ghs_cievents","expires_at":%q,"permissions":{"statuses":"read","metadata":"read"}}`,
				time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case r.Method+" "+r.URL.Path == "POST /graphql":
			rig.graphQL.Add(1)
			var query struct {
				Variables map[string]any `json:"variables"`
			}
			if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
				t.Errorf("decode the GraphQL query: %v", err)
			}
			fmt.Fprint(w, rig.graphQLAt(fmt.Sprint(query.Variables["context"])))
		case r.Method+" "+r.URL.Path == "GET /repos/octo-org/octo-repo/commits/"+readerSHA+"/statuses":
			rig.rest.Add(1)
			fmt.Fprint(w, rig.restList(""))
		default:
			t.Errorf("unexpected repair request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	rig.step = NewRepairStep(rig.pool, &lanerepair.Publisher{Bus: client, GitHub: app.client, Readers: Readers(),
		RawStream: cievidence.CopiesStream}, nil)
	return rig
}

func statusContextAt(context, state string, created time.Time) string {
	return fmt.Sprintf(`{"data":{"repository":{"object":{"status":{"context":{"context":%q,"state":%q,`+
		`"description":null,"targetUrl":null,"createdAt":%q}}}}}}`, context, strings.ToUpper(state), created.UTC().Format(time.RFC3339))
}

func restStatus(id int64, context, state string, created time.Time) map[string]any {
	return map[string]any{"id": id, "context": context, "state": state, "created_at": created.UTC().Format(time.RFC3339),
		"description": nil, "target_url": nil}
}

func (rig *versionRig) receipt(delivery, context string, rawSeq uint64, created time.Time, id int64, version bool) {
	rig.t.Helper()
	payload := fmt.Sprintf(`{"repository":{"full_name":"octo-org/octo-repo","id":1},"head_sha":%q,"kind":"status","context":%q,`+
		`"raw_stream":%q,"raw_sequence":%d,"raw_epoch":%d,"receipt_first":true`, readerSHA, context, cievidence.CopiesStream, rawSeq, rig.copyEpoch)
	if version {
		payload += fmt.Sprintf(`,"status_created_at":%q,"status_id":%d`, created.UTC().Format(time.RFC3339), id)
	}
	rig.receiptSeq++
	raw := envelopeRaw(rig.t, contracts.Envelope{Source: "envoy", SourceEventID: delivery,
		Topic: cievidence.ReceiptsSubjectPrefix + "octo-org.octo-repo.status.failure", Payload: payload + "}",
		DedupeKey: contracts.GitHubCIReceiptDedupeKey(delivery)}, rig.copyEpoch+1, rig.receiptSeq)
	raw.Stream = cievidence.ReceiptsStream
	if r := applyCommitted(rig.t, rig.pool, NewRegistry(), raw)[0]; r.Refused != "" || r.Parked != "" {
		rig.t.Fatalf("apply the receipt of %s: %+v", delivery, r)
	}
}

func (rig *versionRig) debt(delivery string) lossReceipt {
	rig.t.Helper()
	page, err := rig.step.receiptPage(rig.t.Context(), rig.copyEpoch, 1, 6, lossPosition{}, 100)
	if err != nil {
		rig.t.Fatal(err)
	}
	for _, r := range page {
		if r.delivery == delivery {
			return r
		}
	}
	rig.t.Fatalf("the loss scan holds no receipt of %s", delivery)
	return lossReceipt{}
}

type versionRow struct {
	raw, claimed, answered int64
	attempts               int
	checked                bool
}

func (rig *versionRig) row(delivery string) versionRow {
	rig.t.Helper()
	var r versionRow
	if err := rig.pool.QueryRow(rig.t.Context(), `select raw_seq, claimed_through, answered_through, recovery_checked
		from ci_receipt_debts where delivery_guid = $1`, delivery).Scan(&r.raw, &r.claimed, &r.answered, &r.checked); err != nil {
		rig.t.Fatalf("read the receipt row of %s: %v", delivery, err)
	}
	return r
}

func (rig *versionRig) finish() {
	rig.t.Helper()
	ctx := rig.t.Context()
	for {
		answer, err := rig.js.GetMsg(bus.Stream, rig.published+1)
		if err != nil {
			return
		}
		rig.published++
		var envelope contracts.Envelope
		if err := json.Unmarshal(answer.Data, &envelope); err != nil {
			rig.t.Fatal(err)
		}
		msg := envelopeRaw(rig.t, envelope, rig.copyEpoch+100, rig.published)
		msg.Stream = bus.Stream
		decoded, err := Decode(msg)
		if err != nil {
			rig.t.Fatal(err)
		}
		if err := pgx.BeginFunc(ctx, rig.pool, func(tx pgx.Tx) error {
			return finishReceipt(ctx, tx, decoded, []Applied{{Repo: testRepo, SHA: readerSHA}})
		}); err != nil {
			rig.t.Fatal(err)
		}
	}
}

// The loss repair reads a status receipt's context through GitHub's GraphQL, which names the
// context's current status with no numeric id. Where that status has the receipt's own second,
// nothing GitHub documents says which status of that second it is, so the repair reads the commit's
// REST status list, one page, and the receipt settles on that answer only when the newest status of
// the context there is the receipt's or a newer one by id. An answer that does not settle a receipt
// gives its claim back, so a later pass reads it again, three reads in all for that status version.
// Mutants: an id-less tie settling the receipt (no REST read, and ci/x settles on the GraphQL answer
// alone; fails); the tie read skipped (ci/x stays unsettled; fails); a read that settles nothing
// keeping its claim (ci/y is read once; fails); no bound on the reads (ci/y is read a fourth time;
// fails).
func TestTheLossRepairReadsASameSecondStatusAgainByIDBeforeItSettles(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	tie := stamp(50)
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "failure", tie) }
	rig.restList = func(string) string {
		body, err := json.Marshal([]map[string]any{
			restStatus(102, "ci/x", "failure", tie), restStatus(101, "ci/x", "success", tie),
			restStatus(201, "ci/y", "success", tie),
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	rig.receipt("tie-x", "ci/x", 5, tie, 102, true)
	rig.receipt("tie-y", "ci/y", 6, tie, 202, true)

	if err := rig.step.readExpiredReceipt(ctx, rig.debt("tie-x").receiptDebt, false); err != nil {
		t.Fatalf("read the receipt of ci/x: %v", err)
	}
	rig.finish()
	if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 1 || rest != 1 {
		t.Fatalf("the repair of ci/x sent %d GraphQL reads and %d REST status list reads, want one of each", graphQL, rest)
	}
	if r := rig.row("tie-x"); r.answered < r.raw {
		t.Fatalf("the receipt of ci/x's status 102 stays unanswered (%+v) though the status list names 102 the newest of its second", r)
	}

	tieY := rig.debt("tie-y").receiptDebt
	for read := 1; read <= 4; read++ {
		_ = rig.step.readExpiredReceipt(ctx, tieY, false)
		rig.finish()
		r := rig.row("tie-y")
		if r.answered >= r.raw {
			t.Fatalf("after read %d the receipt of ci/y's status 202 is answered (%+v) by a list whose newest status of that second is 201", read, r)
		}
		if read < 3 && r.claimed != 0 {
			t.Fatalf("after read %d, which settled nothing, the receipt of ci/y keeps its claim through %d; want it given back for a later read", read, r.claimed)
		}
		if read >= 3 && r.claimed == 0 {
			t.Fatalf("after read %d the receipt of ci/y gave its claim back; want it kept after three reads", read)
		}
	}
	if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 4 || rest != 4 {
		t.Fatalf("the repair sent %d GraphQL reads and %d REST status list reads in all, want 4 of each: one for ci/x and three for ci/y", graphQL, rest)
	}
}

// A repair claim covers the receipts of the status version it reads, not every receipt of the
// context: an answer can settle a receipt only up to the status it shows, so a claim of an older
// status's receipt that also covered a newer one would keep the newer one out of every later scan.
// Mutants: the claim taken for every version (the newer receipt is claimed with the older; fails);
// the scan's prior claim not scoped by version (the newer receipt reads as covered; fails).
func TestAnOlderStatusVersionsClaimLeavesANewerReceiptToItsOwnRead(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	rig.receipt("older", "ci/z", 5, stamp(10), 301, true)
	rig.receipt("newer", "ci/z", 6, stamp(20), 302, true)
	older := rig.debt("older")
	claimed, err := rig.step.claimExpiredReceipt(ctx, older.receiptDebt, 6, false)
	if err != nil || !claimed {
		t.Fatalf("claim the older status's receipt: %t, %v", claimed, err)
	}
	if r := rig.row("newer"); r.claimed != 0 {
		t.Fatalf("the claim of status 301's receipt through copy 6 also claimed status 302's receipt (%+v)", r)
	}
	if newer := rig.debt("newer"); newer.skippable {
		t.Fatalf("the loss scan reads status 302's receipt as covered by status 301's claim")
	}
}

// A Dispatch of the release before this one settles a dedicated receipt on any answer that holds
// its object, whatever status the answer shows. A receipt row that names a status version moves its
// answer only in a transaction of this release, so after a roll back past it the older repair
// leaves such a row unanswered, while it still settles a row that names none.
// Mutant: the guard on the receipt rows dropped (the older release's settle answers the versioned
// row; fails).
func TestAnEarlierReleasesSettleLeavesAVersionedReceiptUnanswered(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	rig.receipt("versioned", "ci/v", 5, stamp(30), 401, true)
	rig.receipt("unversioned", "ci/u", 5, time.Time{}, 0, false)
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set claimed_through = 6 where delivery_guid in ('versioned', 'unversioned')`); err != nil {
		t.Fatal(err)
	}
	for _, statusContext := range []string{"ci/v", "ci/u"} {
		if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set answered_through = greatest(answered_through, $8)
			where repo = lower($1) and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
				and stream_epoch = $7 and answered_through < $8 and raw_seq <= $8
				and ((raw_stream = $9 and $10) or
					(raw_stream = $11 and $12 and claimed_through = $8 and exists (select 1 from ci_event_positions
						where durable = $13 and worker = 0 and stream_epoch = $7)))`,
			testRepo, readerSHA, contracts.GithubStatusKind, 0, statusContext, 0, rig.copyEpoch, 6,
			bus.Stream, false, cievidence.CopiesStream, true, bus.DispatchCICopiesPosition); err != nil {
			t.Fatalf("run the earlier release's settle of %s: %v", statusContext, err)
		}
	}
	if r := rig.row("unversioned"); r.answered != 6 {
		t.Fatalf("control: the earlier release's settle left the receipt that names no status version at %+v, want answered through 6", r)
	}
	if r := rig.row("versioned"); r.answered != 0 {
		t.Fatalf("the earlier release's settle answered the receipt of status 401 through %d; want it unanswered", r.answered)
	}
}

// A receipt that names the status version where the delivery's row named none opens the row's
// debt again: it gives back a claim and an answer an earlier read took, opens the row to the loss
// scan again though the scan had passed it, and keeps the lowest copy sequence any receipt named.
// Mutants: the scan's mark kept (the row stays out of the loss scan; fails); the lower bound of the
// receipt that names the version dropped while the row was claimed (the row keeps copy 6; fails).
func TestALearnedStatusVersionOpensTheDebtToTheLossScanAgain(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	rig.receipt("learned", "ci/w", 6, time.Time{}, 0, false)
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set claimed_through = 6, recovery_checked = true where delivery_guid = 'learned'`); err != nil {
		t.Fatal(err)
	}
	rig.receipt("learned", "ci/w", 4, stamp(40), 501, true)
	if r := rig.row("learned"); r.raw != 4 || r.claimed != 0 || r.checked {
		t.Fatalf("after a receipt naming status 501 and copy 4 the row holds copy %d, claim %d, scanned %t; want copy 4, no claim, open to the scan", r.raw, r.claimed, r.checked)
	}
}
