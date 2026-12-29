//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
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
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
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
	raw, answered, covered int64
	uncovered, owed        bool
}

func (rig *versionRig) row(delivery string) versionRow {
	rig.t.Helper()
	var r versionRow
	if err := rig.pool.QueryRow(rig.t.Context(), `select d.raw_seq, d.answered_through, d.covered_seq,
			exists (select from ci_receipt_uncovered u where u.delivery_guid = d.delivery_guid),
			exists (select from ci_receipt_owed o where o.delivery_guid = d.delivery_guid)
		from ci_receipt_debts d where d.delivery_guid = $1`, delivery).Scan(&r.raw, &r.answered, &r.covered, &r.uncovered, &r.owed); err != nil {
		rig.t.Fatalf("read the receipt row of %s: %v", delivery, err)
	}
	return r
}

func (rig *versionRig) claimThrough(context string) int64 {
	rig.t.Helper()
	var through int64
	err := rig.pool.QueryRow(rig.t.Context(), `select claim_through from ci_receipt_repairs
		where kind = 'status' and context = $1 and head_key = $2`, context, readerSHA).Scan(&through)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		rig.t.Fatalf("read the claim of %s: %v", context, err)
	}
	return through
}

func (rig *versionRig) ageClaims(d time.Duration) {
	rig.t.Helper()
	if _, err := rig.pool.Exec(rig.t.Context(), `update ci_receipt_repairs set claim_until = claim_until - $1::bigint * interval '1 microsecond'
		where claim_until is not null`, d.Microseconds()); err != nil {
		rig.t.Fatalf("move the claims %s back: %v", d, err)
	}
}

func (rig *versionRig) drain() []Raw {
	rig.t.Helper()
	var raws []Raw
	for {
		answer, err := rig.js.GetMsg(bus.Stream, rig.published+1)
		if err != nil {
			return raws
		}
		rig.published++
		var envelope contracts.Envelope
		if err := json.Unmarshal(answer.Data, &envelope); err != nil {
			rig.t.Fatal(err)
		}
		raw := envelopeRaw(rig.t, envelope, rig.copyEpoch+100, rig.published)
		raw.Stream = bus.Stream
		raws = append(raws, raw)
	}
}

func (rig *versionRig) finish() {
	rig.t.Helper()
	ctx := rig.t.Context()
	for _, raw := range rig.drain() {
		decoded, err := Decode(raw)
		if err != nil {
			rig.t.Fatal(err)
		}
		if err := pgx.BeginFunc(ctx, rig.pool, func(tx pgx.Tx) error {
			_, err := finishReceipt(ctx, tx, decoded, []Applied{{Repo: testRepo, SHA: readerSHA}})
			return err
		}); err != nil {
			rig.t.Fatal(err)
		}
	}
}

func (rig *versionRig) intake() {
	rig.t.Helper()
	for _, raw := range rig.drain() {
		if r := applyCommitted(rig.t, rig.pool, NewRegistry(StatusHandler()), raw)[0]; r.Refused != "" || r.Parked != "" {
			rig.t.Fatalf("apply the repair's answer: %+v", r)
		}
	}
}

// The loss repair reads a status receipt that names its status's version from the first page of
// the commit's REST status list, newest first, which names each status with its GitHub id: one
// request settles the receipt where the newest status of the context there is the receipt's or a
// newer one by id, whatever second it has, so a missed status costs one read. Only where that page
// holds no status of the context does the repair read the context through GitHub's GraphQL, which
// names the context's current status with no id and so settles only a receipt of an earlier second.
// An answer that does not settle a receipt ends its own claim when the CI intake applies it, so a
// later pass reads it again, 3 reads in all for that status version, after which
// the receipt is no longer owed and stays uncovered.
// Mutants: GraphQL read first (ci/x costs a GraphQL and a REST request; fails); the GraphQL read not
// made where the page holds no status of the context (ci/z stays uncovered; fails); an answer that
// settles nothing leaving its claim (ci/y is read once; fails); no bound on the reads (ci/y is read a
// fourth time; fails).
func TestTheLossRepairReadsAVersionedStatusFromTheRESTListFirst(t *testing.T) {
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
	rig.receipt("off-page-z", "ci/z", 6, stamp(40), 301, true)

	if _, err := rig.step.readExpiredReceipt(ctx, rig.debt("tie-x").receiptDebt, false); err != nil {
		t.Fatalf("read the receipt of ci/x: %v", err)
	}
	rig.finish()
	if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 0 || rest != 1 {
		t.Fatalf("the repair of ci/x sent %d GraphQL reads and %d REST status list reads, want one REST read alone", graphQL, rest)
	}
	if r := rig.row("tie-x"); r.uncovered {
		t.Fatalf("the receipt of ci/x's status 102 stays uncovered (%+v) though the status list names 102 the newest of its second", r)
	}

	tieY := rig.debt("tie-y").receiptDebt
	for read := 1; read <= 4; read++ {
		_, _ = rig.step.readExpiredReceipt(ctx, tieY, false)
		rig.finish()
		r := rig.row("tie-y")
		if !r.uncovered {
			t.Fatalf("after read %d the receipt of ci/y's status 202 is covered (%+v) by a list whose newest status of that second is 201", read, r)
		}
		if read < 3 && (!r.owed || rig.claimThrough("ci/y") != 0) {
			t.Fatalf("after read %d, which settled nothing, the receipt of ci/y is owed %t under a claim through %d; want it owed with no claim, for a later read",
				read, r.owed, rig.claimThrough("ci/y"))
		}
		if read >= 3 && r.owed {
			t.Fatalf("after read %d the receipt of ci/y is still owed; want its reads ended after 3", read)
		}
	}
	if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 0 || rest != 4 {
		t.Fatalf("after ci/y the repair sent %d GraphQL reads and %d REST status list reads in all, want 4 REST reads alone: one for ci/x and three for ci/y", graphQL, rest)
	}

	if _, err := rig.step.readExpiredReceipt(ctx, rig.debt("off-page-z").receiptDebt, false); err != nil {
		t.Fatalf("read the receipt of ci/z: %v", err)
	}
	rig.finish()
	if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 1 || rest != 5 {
		t.Fatalf("after ci/z the repair sent %d GraphQL reads and %d REST status list reads in all, want one GraphQL read for ci/z, which the page does not hold, after its REST read", graphQL, rest)
	}
	if r := rig.row("off-page-z"); r.uncovered {
		t.Fatalf("the receipt of ci/z's status 301 of an earlier second stays uncovered (%+v) after GraphQL named a later status", r)
	}
}

// A receipt whose copy the copy stream still retains past the loss range costs no GitHub read: the
// copy intake applies that copy, and only a copy proved gone leaves the receipt to the repair. The
// listener read the copy tail at 5 and receipted delivery late-6 at sequence 6, another listener's
// copy took 6, the loss range was captured through 6, then an unrelated delivery's copy was stored
// at 7 and late-6's copy at 8. While copy 8 is retained the repair reads nothing and claims nothing;
// once copy 8 is gone, the retained copy 7 of another delivery does not hold the receipt back, and
// the repair reads its status once.
// Mutants: no retained-copy check (the repair reads ci/late while copy 8 is retained; fails); the
// check matching any retained copy of the object's kind (copy 7 holds the receipt back; fails).
func TestARetainedCopyPastTheLossRangeCostsNoGitHubRead(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	created := stamp(60)
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "failure", created) }
	rig.restList = func(string) string {
		body, err := json.Marshal([]map[string]any{restStatus(701, "ci/late", "failure", created)})
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	rig.receipt("late-6", "ci/late", 6, created, 701, true)
	// The copy stream denies deleting one message, so late-6's copy is the only one under its
	// subject, and a purge of that subject removes it alone; the unrelated copy 7 is a status copy
	// of the same repository under another conclusion, inside the same retained-copy check.
	storeCopy := func(delivery, conclusion string, want uint64) {
		t.Helper()
		data, err := json.Marshal(contracts.Envelope{Source: "github", SourceEventID: delivery, Payload: "{}",
			Topic: contracts.GithubCICopySubject("octo-org", "octo-repo", "status", conclusion), DedupeKey: contracts.GithubCICopyDedupeKey(delivery)})
		if err != nil {
			t.Fatal(err)
		}
		if ack, err := rig.js.Publish(cievidence.CopiesSubjectPrefix+"octo-org.octo-repo.status."+conclusion, data); err != nil || ack.Sequence != want {
			t.Fatalf("store the copy of %s at %d: %v, %v", delivery, want, ack, err)
		}
	}
	storeCopy("unrelated-7", "success", 7)
	storeCopy("late-6", "failure", 8)
	debt := rig.debt("late-6").receiptDebt

	if _, err := rig.step.readExpiredReceipt(ctx, debt, false); err != nil {
		t.Fatalf("read the receipt of late-6 while its copy is retained: %v", err)
	}
	rig.finish()
	if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 0 || rest != 0 {
		t.Fatalf("the repair sent %d GraphQL and %d REST reads for late-6 while the stream retains its copy 8; want none", graphQL, rest)
	}
	if through := rig.claimThrough("ci/late"); through != 0 {
		t.Fatalf("the receipt of late-6 was claimed through %d while the stream retains its copy 8; want it left to the copy intake", through)
	}

	if err := rig.js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{
		Subject: cievidence.CopiesSubjectPrefix + "octo-org.octo-repo.status.failure"}); err != nil {
		t.Fatalf("purge copy 8: %v", err)
	}
	if _, err := rig.step.readExpiredReceipt(ctx, debt, false); err != nil {
		t.Fatalf("read the receipt of late-6 once its copy is gone: %v", err)
	}
	rig.finish()
	if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 0 || rest != 1 {
		t.Fatalf("once copy 8 is gone the repair sent %d GraphQL and %d REST reads for late-6; want one REST read, whatever copy 7 of another delivery holds", graphQL, rest)
	}
	if r := rig.row("late-6"); r.uncovered {
		t.Fatalf("the receipt of late-6 stays uncovered (%+v) after the read of its lost copy's status", r)
	}
}

// A claim of a status context hides none of its receipts: it only stops a second read of the
// context. While the claim of status 301's receipt lives, status 302's receipt of the same context
// stays owed and in the loss page, and it is read once the claim ends.
// Mutants: owed or the loss page reading claims (status 302's receipt leaves them; fails).
func TestAContextsClaimLeavesItsNewerReceiptOwed(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	rig.receipt("older", "ci/z", 5, stamp(10), 301, true)
	rig.receipt("newer", "ci/z", 6, stamp(20), 302, true)
	older := rig.debt("older")
	if _, claimed, err := rig.step.claimExpiredReceipt(ctx, older.receiptDebt, 6, false); err != nil || !claimed {
		t.Fatalf("claim the older status's receipt: %t, %v", claimed, err)
	}
	if through := rig.claimThrough("ci/z"); through != 6 {
		t.Fatalf("control: the claim of ci/z holds through %d, want 6", through)
	}
	if r := rig.row("newer"); !r.owed || !r.uncovered {
		t.Fatalf("under the claim of status 301's receipt, status 302's receipt is %+v; want it owed and uncovered", r)
	}
	if newer := rig.debt("newer"); newer.covered {
		t.Fatalf("the loss scan reads status 302's receipt as covered under status 301's claim")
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
// debt again: it drops the mark the scan wrote, so the row is owed and in the loss scan again
// though the scan had passed it, and it keeps the lowest copy sequence any receipt named.
// Mutants: the scan's mark kept (the row stays covered and out of the loss scan; fails); the lower
// bound of the receipt that names the version dropped (the row keeps copy 6; fails).
func TestALearnedStatusVersionOpensTheDebtToTheLossScanAgain(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	rig.receipt("learned", "ci/w", 6, time.Time{}, 0, false)
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set covered_seq = 6 where delivery_guid = 'learned'`); err != nil {
		t.Fatal(err)
	}
	if r := rig.row("learned"); r.uncovered {
		t.Fatalf("control: the scan's mark leaves the row %+v, want it covered", r)
	}
	rig.receipt("learned", "ci/w", 4, stamp(40), 501, true)
	if r := rig.row("learned"); r.raw != 4 || r.covered != 0 || !r.owed {
		t.Fatalf("after a receipt naming status 501 and copy 4 the row is %+v; want copy 4, no mark, owed", r)
	}
	if learned := rig.debt("learned"); learned.covered {
		t.Fatal("the loss scan reads the opened row as covered")
	}
}

// A status older than the held one says nothing about a body-omitted marker that stands after the
// held status, so it leaves the marker, whether a repair's answer or a delivery carries it. The
// record holds success 102 and a marker of the context's failure 103 of the same second; the first
// page of the REST status list still shows only status 101, so the repair of the lost receipt of
// 101 publishes that list, one read. The intake settles receipt 101 and keeps the marker, so the
// context serves no status; a later delivery of the failure clears it.
// Mutant: the marker cleared before the answer is ordered against the held status (the held
// success reads whole after the repair and after the older delivery; fails).
func TestAStatusOlderThanTheHeldOneLeavesTheContextsMarker(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	second := stamp(50)
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "failure", second) }
	rig.restList = func(string) string {
		body, err := json.Marshal([]map[string]any{restStatus(101, "ci/n", "pending", second)})
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	rig.receipt("lost-101", "ci/n", 3, second, 101, true)
	atCopy := func(msg Message) Message {
		msg.StreamEpoch = rig.copyEpoch
		return msg
	}
	held := testStatus{readerSHA, "ci/n", "success", 102, second, nil}
	applyEach(t, rig.pool, atCopy(held.delivery(t, 4)), atCopy(statusMarker(t, readerSHA, "ci/n", 5)))
	marked := func() bool {
		t.Helper()
		head := readHead(t, rig.pool, testRepo, readerSHA)
		gap, ok := head.Touched("ci/n")
		return ok && gap.Reason == GapBodyOmitted && len(statusesOf(head, "ci/n")) == 0
	}
	if !marked() {
		t.Fatal("control: the marker of failure 103 does not withhold the held success")
	}
	if _, err := rig.step.readExpiredReceipt(ctx, rig.debt("lost-101").receiptDebt, false); err != nil {
		t.Fatalf("read the receipt of status 101: %v", err)
	}
	rig.intake()
	if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 0 || rest != 1 {
		t.Fatalf("the repair sent %d GraphQL reads and %d REST status list reads, want one REST read alone: the page names status 101", graphQL, rest)
	}
	if r := rig.row("lost-101"); r.uncovered {
		t.Fatalf("control: the status list naming status 101 left its receipt uncovered (%+v)", r)
	}
	if !marked() {
		t.Errorf("an answer whose newest status of ci/n is 101, older than the held success 102, cleared the marker of the failure after it")
	}
	applyEach(t, rig.pool, atCopy(testStatus{readerSHA, "ci/n", "pending", 101, second, nil}.delivery(t, 7)))
	if !marked() {
		t.Errorf("a delivery of status 101, older than the held success 102, cleared the marker of the failure after it")
	}
	failure := testStatus{readerSHA, "ci/n", "failure", 103, second, nil}
	applyEach(t, rig.pool, atCopy(failure.delivery(t, 8)))
	head := readHead(t, rig.pool, testRepo, readerSHA)
	if marked() || !reflect.DeepEqual(statusesOf(head, "ci/n"), []cievidence.Status{failure.served()}) {
		t.Errorf("control: a delivery of the failure 103 left the marker (%t) and statuses %+v; want cleared and %+v",
			marked(), statusesOf(head, "ci/n"), failure.served())
	}
}

// A status list read whose GraphQL read the pass's request budget refuses keeps its claim until the
// claim's lease ends: its REST status list request went out, and only the lease bounds the next
// request for the key. The refused GraphQL read is never sent, so GitHub gave no answer to the
// context, and it takes none of the 3 reads of a status version. The status list holds no status of
// ci/b and each pass may send one request: the first pass sends the list and no GraphQL read; a second
// pass at once sends nothing; 31 minutes later the lease has ended, and each of two such passes 31
// minutes apart sends the list once, counted as a reread of a lapsed lease; 31 minutes after those a
// pass with budget left sends the list and the GraphQL read and covers the receipt. A claim released
// on the refusal lets the second pass send the list at once, uncounted (fails: 2 REST status list
// reads, want 1); the refused read counted as a read ends reads of the version after the third
// refused pass (fails: the pass with budget left sends nothing).
func TestAStatusListReadTheBudgetCutsShortKeepsItsClaim(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	rig.step.Rereads = RepairRereads(metrics.New())
	ctx := t.Context()
	second := stamp(70)
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "failure", stamp(71)) }
	rig.restList = func(string) string {
		body, err := json.Marshal([]map[string]any{restStatus(602, "ci/other", "success", second)})
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	rig.receipt("budget", "ci/b", 5, second, 601, true)
	if _, err := rig.step.Publisher.GitHub.RepositoryToken(ctx, "octo-org", "octo-repo"); err != nil {
		t.Fatalf("mint the token before the passes: %v", err)
	}
	debt := rig.debt("budget").receiptDebt
	sent := func(when string, graphQL, rest int32) {
		t.Helper()
		if g, r := rig.graphQL.Load(), rig.rest.Load(); g != graphQL || r != rest {
			t.Fatalf("%s the repair had sent %d GraphQL reads and %d REST status list reads in all, want %d and %d", when, g, r, graphQL, rest)
		}
	}
	cutShort := func() {
		t.Helper()
		if _, err := rig.step.readExpiredReceipt(githubreads.WithBudget(ctx, 1), debt, false); err != nil && !errors.Is(err, githubreads.ErrBudgetSpent) {
			t.Fatalf("a pass that may send one request: %v", err)
		}
		rig.finish()
	}
	cutShort()
	sent("after the first pass", 0, 1)
	cutShort()
	sent("after a second pass at once, inside the claim's lease,", 0, 1)
	for pass := 3; pass <= 4; pass++ {
		rig.ageClaims(31 * time.Minute)
		cutShort()
		sent(fmt.Sprintf("after pass %d, 31 minutes after the pass before,", pass), 0, int32(pass-1))
	}
	lapsed := int64(0)
	for _, sample := range rig.step.Rereads.Samples() {
		if slices.Contains(sample.Labels, [2]string{"reason", "lease"}) {
			lapsed = sample.Value
		}
	}
	if lapsed != 2 {
		t.Fatalf("the repair counted %d rereads of a lapsed lease, want 2: passes 3 and 4", lapsed)
	}
	if r := rig.row("budget"); !r.owed || !r.uncovered {
		t.Fatalf("after 3 passes whose GraphQL read the budget refused the receipt is %+v, want it owed and uncovered", r)
	}
	rig.ageClaims(31 * time.Minute)
	if _, err := rig.step.readExpiredReceipt(ctx, debt, false); err != nil {
		t.Fatalf("read the receipt with budget left: %v", err)
	}
	rig.finish()
	sent("after the pass with budget left", 1, 4)
	if r := rig.row("budget"); r.uncovered {
		t.Fatalf("GraphQL naming a later status of ci/b left the receipt of status 601 uncovered (%+v)", r)
	}
}

// A Dispatch of the release before this one claims a status receipt under its own rule, on the
// receipt's row, and its answer cannot settle a receipt that names a status version. This release
// reads no claim from receipt rows, so that claim keeps the receipt neither out of the loss scan nor
// from a read of this release, whose answer covers it.
// Mutant: the loss page or the claim reading the release before's claim (the loss scan holds no
// receipt of status 701; fails).
func TestAnEarlierReleasesClaimLeavesTheReceiptToThisReleasesRead(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "success", stamp(81)) }
	rig.restList = func(string) string { return "[]" }
	rig.receipt("earlier-claim", "ci/e", 5, stamp(80), 701, true)
	tag, err := rig.pool.Exec(ctx, `update ci_receipt_debts d set claimed_through = $9
		where d.repo = $1 and d.head_sha = $2 and d.kind = $3 and d.object_id = $4
			and d.context = $5 and d.attempt = $6 and d.stream_epoch = $7 and d.claimed_through < d.raw_seq and d.raw_seq <= $9
			and d.raw_stream = $14
			and exists (select 1 from ci_event_positions p where p.durable = $13 and p.worker = 0 and p.stream_epoch = $7)
			and ($11 or exists (select 1 from ci_loss_recovery l where l.stream_epoch = $7 and l.phase = 'ready'
				and $8 between l.first_seq and l.last_seq))
			and not exists (select 1 from ci_receipt_debts prior where prior.repo = $1
				and (prior.kind <> 'status' or prior.head_sha = $2) and prior.kind = $3 and prior.object_id = $4
				and prior.context = $5 and prior.attempt = $6 and prior.stream_epoch = $7
				and prior.raw_stream = $14
				and prior.claimed_through > 0 and prior.claimed_through >= $8)
			and not exists (select 1 from ci_event_parked p where p.delivery = $10 and p.kind = $3 and p.reason = 'no_handler')
			and exists (select 1 from ci_receipt_uncovered u where
				(u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch) =
				($1, $2, $3, $4, $5, $6, $7)
				and u.raw_seq = $8 and u.delivery_guid = $10 and u.claimed_through < u.raw_seq
				and u.raw_stream = $14
				and (not $11 or (u.receipt_seq = $12 and u.receipt_seq > u.raw_seq)))`,
		testRepo, readerSHA, contracts.GithubStatusKind, 0, "ci/e", 0, rig.copyEpoch, int64(5), int64(6), "earlier-claim", false,
		int64(0), bus.DispatchCICopiesPosition, cievidence.CopiesStream)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("run the earlier release's claim of status 701's receipt: %v, %v", tag, err)
	}
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set answered_through = greatest(answered_through, $8)
		where repo = lower($1) and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
			and stream_epoch = $7 and answered_through < $8 and raw_seq <= $8
			and ((raw_stream = $9 and $10) or
				(raw_stream = $11 and $12 and claimed_through = $8 and exists (select 1 from ci_event_positions
					where durable = $13 and worker = 0 and stream_epoch = $7)))`,
		testRepo, readerSHA, contracts.GithubStatusKind, 0, "ci/e", 0, rig.copyEpoch, 6,
		bus.Stream, false, cievidence.CopiesStream, true, bus.DispatchCICopiesPosition); err != nil {
		t.Fatalf("run the earlier release's settle of status 701's receipt: %v", err)
	}
	if r := rig.row("earlier-claim"); r.answered != 0 || !r.owed {
		t.Fatalf("control: after the earlier release's claim and settle the receipt of status 701 is %+v, want unanswered and owed", r)
	}
	if _, err := rig.step.readExpiredReceipt(ctx, rig.debt("earlier-claim").receiptDebt, false); err != nil {
		t.Fatalf("read the receipt of status 701 under the earlier release's claim: %v", err)
	}
	rig.finish()
	if graphQL := rig.graphQL.Load(); graphQL != 1 {
		t.Fatalf("the repair sent %d GraphQL reads, want one", graphQL)
	}
	if r := rig.row("earlier-claim"); r.uncovered {
		t.Fatalf("the read of status 701's context left its receipt uncovered (%+v)", r)
	}
}
