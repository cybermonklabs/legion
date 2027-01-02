package cievents

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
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
	githubRequests      atomic.Int32
	graphQLAt, restList func(context string) string
}

// newVersionRig holds copies 1 to 6 of one copy stream, all applied, and a ready loss range over
// them. Its GitHub answers each status context that a GraphQL status query asks for, of one context
// or of several, with graphQLAt's status object of the context. githubRequests counts every request
// but GET /rate_limit, which the repair's reading of GitHub's counts sends and which costs nothing.
func newVersionRig(t *testing.T) *versionRig {
	t.Helper()
	ctx := t.Context()
	rig := &versionRig{t: t, pool: storetest.Open(t).Pool}
	_, uri := testnats.Start(t)
	client := envoybustest.TestClient(t, uri, envoybustest.Answered(t, envoybustest.WithEnvironment(testnats.SeedOnly("")))...)
	js, err := client.Connection().JetStream()
	if err != nil {
		t.Fatal(err)
	}
	rig.js = js
	if err := envoybustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatal(err)
	}
	cfg := envoybustest.StreamConfig()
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
		values ($1,0,$2,6,now(),now())`, envoybustest.DispatchCICopiesPosition, rig.copyEpoch); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(ctx, `insert into ci_loss_recovery (stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase)
		values ($1,1,6,6,now(),now(),'ready')`, rig.copyEpoch); err != nil {
		t.Fatal(err)
	}
	app := newReaderRig(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method+" "+r.URL.Path == "GET /rate_limit" {
			reset := time.Now().Add(time.Hour).Unix()
			fmt.Fprintf(w, `{"resources":{"core":{"limit":15000,"used":1,"remaining":14999,"reset":%d},"graphql":{"limit":12500,"used":1,"remaining":12499,"reset":%d}}}`, reset, reset)
			return
		}
		rig.githubRequests.Add(1)
		switch {
		case r.Method+" "+r.URL.Path == "GET /repos/octo-org/octo-repo/installation":
			fmt.Fprint(w, `{"id":1,"app_slug":"cievents","permissions":{"statuses":"read","metadata":"read"}}`)
		case r.Method+" "+r.URL.Path == "POST /app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"ghs_cievents","expires_at":%q,"permissions":{"statuses":"read","metadata":"read"}}`,
				time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case r.Method+" "+r.URL.Path == "POST /graphql":
			rig.graphQL.Add(1)
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read the GraphQL query: %v", err)
			}
			_, _ = w.Write(rig.graphQLAnswer(body))
		case r.Method+" "+r.URL.Path == "GET /repos/octo-org/octo-repo/commits/"+readerSHA+"/statuses":
			rig.rest.Add(1)
			if rig.restList == nil {
				t.Error("the status repair unexpectedly read the REST status list")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, rig.restList(""))
		default:
			t.Errorf("unexpected repair request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}, githubapp.WithRateCounter(githubrate.NewCounter()))
	rig.step = NewRepairStep(rig.pool, &lanerepair.Publisher{Bus: client, GitHub: app.client, Readers: Readers()}, DefaultWaits, nil, metrics.New())
	return rig
}

// graphQLAnswer answers a GraphQL status query of one context or of several (askedStatuses), with
// graphQLAt's status object of each context it asks for, at the place the query asks for it.
func (rig *versionRig) graphQLAnswer(body []byte) []byte {
	data := map[string]any{"rateLimit": map[string]any{"cost": 1}}
	child := func(of map[string]any, key string) map[string]any {
		if of[key] == nil {
			of[key] = map[string]any{}
		}
		return of[key].(map[string]any)
	}
	for _, of := range askedStatuses(rig.t, body) {
		child(child(child(data, of.path[0]), of.path[1]), "status")[of.path[2]] = json.RawMessage(rig.graphQLAt(of.context))
	}
	answer, err := json.Marshal(map[string]any{"data": data})
	if err != nil {
		rig.t.Errorf("encode the GraphQL answer: %v", err)
	}
	return answer
}

// statusContextAt is the object of a status context's newest status that a GraphQL status query
// answers.
func statusContextAt(context, state string, created time.Time) string {
	return fmt.Sprintf(`{"context":%q,"state":%q,"description":null,"targetUrl":null,"createdAt":%q}`,
		context, strings.ToUpper(state), created.UTC().Format(time.RFC3339))
}

func restStatus(id int64, context, state string, created time.Time) map[string]any {
	return map[string]any{"id": id, "context": context, "state": state, "created_at": created.UTC().Format(time.RFC3339),
		"description": nil, "target_url": nil}
}

func (rig *versionRig) receipt(delivery, context string, rawSeq uint64, created time.Time, id int64, version bool) {
	rig.storeReceipt(delivery, context, rawSeq, created, id, version, true)
}

func (rig *versionRig) storeReceipt(delivery, context string, rawSeq uint64, created time.Time, id int64, version, accepted bool) {
	rig.t.Helper()
	payload := fmt.Sprintf(`{"repository":{"full_name":"octo-org/octo-repo","id":1},"head_sha":%q,"kind":"status","context":%q,`+
		`"raw_stream":%q,"raw_sequence":%d,"raw_epoch":%d,"receipt_first":true`, readerSHA, context, cievidence.CopiesStream, rawSeq, rig.copyEpoch)
	if version {
		payload += fmt.Sprintf(`,"status_created_at":%q,"status_id":%d`, created.UTC().Format(time.RFC3339), id)
	}
	if accepted {
		payload += `,"copy_accepted":true`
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
	page, err := rig.step.receiptPage(rig.t.Context(), "octo-org", rig.copyEpoch, 1, 8, lossPosition{}, 100, gitHubLimits{})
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

// versionClaim is a receipt row's claim: its boundary, whether its lease is held at 'infinity' (its
// answer stored) or was started within the last five minutes, and whether this release made it.
type versionClaim struct {
	through                    int64
	infinite, fresh, versioned bool
}

func (rig *versionRig) claim(delivery string) versionClaim {
	rig.t.Helper()
	var c versionClaim
	if err := rig.pool.QueryRow(rig.t.Context(), `select claimed_through, coalesce(claimed_at = 'infinity', false),
			coalesce(claimed_at < 'infinity' and claimed_at > now() - interval '5 minutes', false), claim_versioned
		from ci_receipt_debts where delivery_guid = $1`, delivery).Scan(&c.through, &c.infinite, &c.fresh, &c.versioned); err != nil {
		rig.t.Fatalf("read the claim of %s: %v", delivery, err)
	}
	return c
}

func (rig *versionRig) drain() []Raw {
	rig.t.Helper()
	var raws []Raw
	for {
		answer, err := rig.js.GetMsg(testnatsstream.NotificationsStream, rig.published+1)
		if err != nil {
			return raws
		}
		rig.published++
		var envelope contracts.Envelope
		if err := json.Unmarshal(answer.Data, &envelope); err != nil {
			rig.t.Fatal(err)
		}
		raw := envelopeRaw(rig.t, envelope, rig.copyEpoch+100, rig.published)
		raw.Stream = testnatsstream.NotificationsStream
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
			return finishReceipt(ctx, tx, decoded, []Applied{{Repo: testRepo, SHA: readerSHA}})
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

// reads is the installation's reads of a new loss pass, as the pass holds them once it knows the
// installation (settle), for a call of readExpiredReceipt outside a pass's turns.
func (rig *versionRig) reads() *installationReads {
	rig.t.Helper()
	p := newRepairPass(time.Now(), time.Minute)
	r := rig.step.installationOf(rig.t.Context(), p, "octo-org")
	rig.step.settle(p, r, 1)
	return r
}

// read reads the receipt that d names once, in a loss pass of its own.
func (rig *versionRig) read(d receiptDebt) error {
	rig.t.Helper()
	r := rig.reads()
	_, err := rig.step.readExpiredReceipt(r.ctx, r, d)
	return err
}

// cover makes the receipt coverage of the rig's loss range provable, as a loss pass reads it
// (readReceiptCoverage): the receipt durable as the topology declares it, acknowledged through the
// receipt stream's last receipt, and Dispatch's receipt position there, with a ledger from before
// the stream's first receipt. The range counts from then, on the hub's clock.
func (rig *versionRig) cover() {
	t := rig.t
	t.Helper()
	ctx := t.Context()
	if _, err := rig.js.AddConsumer(cievidence.ReceiptsStream, &natsgo.ConsumerConfig{
		Durable: cievidence.ReceiptsDurable, FilterSubject: cievidence.ReceiptsSubjects, AckPolicy: natsgo.AckExplicitPolicy,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.js.Publish(cievidence.ReceiptsSubjectPrefix+"octo-org.octo-repo.status.success", []byte("receipt")); err != nil {
		t.Fatal(err)
	}
	sub, err := rig.js.PullSubscribe(cievidence.ReceiptsSubjects, "", natsgo.Bind(cievidence.ReceiptsStream, cievidence.ReceiptsDurable))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	batch, err := sub.Fetch(1, natsgo.Context(ctx))
	if err != nil || len(batch) != 1 {
		t.Fatalf("fetch the receipt: %d messages, %v", len(batch), err)
	}
	if err := batch[0].AckSync(natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	bus := rig.step.Publisher.Bus
	receipts, err := bus.CIStreamInfo(ctx, cievidence.ReceiptsStream)
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := bus.CIConsumerInfoOn(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil || consumer.AckFloorStreamSeq != receipts.LastSeq {
		t.Fatalf("the receipt durable %+v, %v; want its floor at the receipt stream's last receipt %d", consumer, err, receipts.LastSeq)
	}
	if _, err := rig.pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at,consumer_created,ledger_from)
		values ($1,0,$2,$3,now(),now(),$4,0)`, cievidence.ReceiptsDurable, receipts.Epoch, int64(receipts.LastSeq), consumer.Created); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(ctx, `update ci_loss_recovery set earliest_at = $1, observed_at = $1`, receipts.Now); err != nil {
		t.Fatal(err)
	}
}

// pass runs one loss pass, and checks that it proved the receipt coverage of the rig's loss range,
// without which it reads nothing.
func (rig *versionRig) pass() {
	t := rig.t
	t.Helper()
	if err := rig.step.recoverLoss(t.Context(), newRepairPass(time.Now(), time.Minute)); err != nil {
		t.Fatalf("run a loss pass: %v", err)
	}
	var ranges, covered int
	if err := rig.pool.QueryRow(t.Context(), `select count(*), count(*) filter (where receipt_covered_epoch <> 0 and receipt_covered_at is not null)
		from ci_loss_recovery`).Scan(&ranges, &covered); err != nil {
		t.Fatal(err)
	}
	if ranges == 0 || covered != ranges {
		t.Fatalf("control: the loss pass proved the receipt coverage of %d of %d loss ranges; want all of them, or it reads nothing", covered, ranges)
	}
}

// A loss repair asks GraphQL for the named context once. An answer from the receipt's own second
// settles it, though it names no numeric status id, as main's answer does: GitHub answers the
// context's newest status, and the receipt names the status GitHub delivered. An answer older than
// that status, which a read begun after the delivery gets only from a stale copy of GitHub's data,
// leaves the receipt open, and the sent read keeps its claim across later passes, so that path costs
// no second request. A context absent from the first REST page still settles on a later GraphQL
// status with one request.
// Mutants: a REST list read before GraphQL (ci/z costs two requests; fails); releasing the claim
// after an older answer (ci/y costs more than one request; fails); leaving a same-second receipt
// unsettled on an ID-less answer (ci/x reads ci_copy_not_applied; fails).
func TestTheLossRepairReadsEachStatusContextOnce(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	tie := stamp(50)
	rig.graphQLAt = func(context string) string {
		if context == "ci/y" {
			return statusContextAt(context, "success", stamp(49))
		}
		return statusContextAt(context, "failure", tie)
	}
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
	activatedLongAgo(t, rig.pool)
	insertPullRequest(t, rig.pool, 1, readerSHA, "open")
	held := testStatus{readerSHA, "ci/x", "success", 101, tie, botA}
	applyEach(t, rig.pool, held.delivery(t, 4))
	insertLaneGap(t, rig.pool, stamp(51))
	if gap, ok := readHead(t, rig.pool, testRepo, readerSHA).Touched("ci/x"); !ok || gap.Reason != GapStatusBeforeLaneGap {
		t.Fatalf("control: ci/x before repair reads gap %+v (%t), want %s", gap, ok, GapStatusBeforeLaneGap)
	}
	rig.step.Publisher.Now = func() time.Time { return stamp(52) }
	rig.receipt("tie-x", "ci/x", 5, tie, 102, true)
	rig.receipt("tie-y", "ci/y", 6, tie, 202, true)
	rig.receipt("off-page-z", "ci/z", 6, stamp(40), 301, true)
	if _, err := rig.step.Publisher.GitHub.RepositoryToken(ctx, "octo-org", "octo-repo"); err != nil {
		t.Fatalf("mint the token before the passes: %v", err)
	}

	read := func(t *testing.T, delivery string, passes int) {
		t.Helper()
		debt := rig.debt(delivery).receiptDebt
		for pass := 1; pass <= passes; pass++ {
			if err := rig.read(debt); err != nil {
				t.Fatalf("pass %d of the repair of %s: %v", pass, delivery, err)
			}
			rig.intake()
		}
	}
	t.Run("same second", func(t *testing.T) {
		read(t, "tie-x", 4)
		if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 1 || rest != 0 {
			t.Errorf("ci/x sent %d GraphQL and %d REST reads, want one GraphQL read", graphQL, rest)
		}
		if r := rig.row("tie-x"); r.answered < r.raw {
			t.Errorf("ci/x holds %+v, want the receipt of status 102 answered by the answer of its own second", r)
		}
		head := readHead(t, rig.pool, testRepo, readerSHA)
		if slices.ContainsFunc(head.Touching("ci/x"), func(gap Gap) bool { return gap.Reason == GapCICopyNotApplied }) {
			t.Errorf("ci/x reads gaps %+v, want no %s once the answer of its own second settles the receipt", head.Touching("ci/x"), GapCICopyNotApplied)
		}
	})

	t.Run("older answer", func(t *testing.T) {
		graphQL, rest := rig.graphQL.Load(), rig.rest.Load()
		read(t, "tie-y", 4)
		if graphQL, rest := rig.graphQL.Load()-graphQL, rig.rest.Load()-rest; graphQL+rest != 1 {
			t.Errorf("ci/y sent %d GraphQL and %d REST reads across four passes, want one read total", graphQL, rest)
		}
		if r := rig.row("tie-y"); r.answered >= r.raw || r.claimed < r.raw {
			t.Errorf("ci/y holds %+v, want a claimed and unanswered receipt of status 202", r)
		}
	})

	t.Run("off-page context", func(t *testing.T) {
		graphQL, rest := rig.graphQL.Load(), rig.rest.Load()
		read(t, "off-page-z", 1)
		if graphQL, rest := rig.graphQL.Load()-graphQL, rig.rest.Load()-rest; graphQL != 1 || rest != 0 {
			t.Errorf("ci/z sent %d GraphQL and %d REST reads, want one GraphQL read", graphQL, rest)
		}
		if r := rig.row("off-page-z"); r.answered < r.raw {
			t.Errorf("GraphQL naming a later status of ci/z left the receipt of status 301 unanswered: %+v", r)
		}
	})
}

// GitHub gives each status the time it creates it and answers a read with the context's newest status,
// so a read begun after a delivery answers the delivered status or a later one. This test plays one
// context's statuses in the order GitHub creates them, 101 and 102 in one second and 103 a second later,
// with a receipt naming each, and reads each receipt's context with the statuses GitHub holds: after the
// delivery (a current read) or from a copy of its data taken before the delivery (a stale read). Each
// receipt costs one GraphQL query over three passes, as main's does. No current read answers a status
// older than its receipt's, and every one settles the receipt, so an older answer comes only from a stale
// read. A stale read of the receipt's own second settles it too, as the answer names no id; one of an
// earlier second leaves the receipt owed under the read's claim.
// Mutants: an answer of the receipt's own second without an id settling nothing (the current reads of 102
// leave it owed; fails); an older answer settling the receipt (the stale reads of 103 settle it; fails).
func TestOnlyAStaleReadAnswersAStatusOlderThanItsReceipt(t *testing.T) {
	t.Parallel()
	type status struct {
		id    int64
		at    time.Time
		state string
	}
	created := []status{{101, stamp(50), "pending"}, {102, stamp(50), "failure"}, {103, stamp(51), "success"}}
	rig := newVersionRig(t)
	holds := map[string][]status{}
	rig.graphQLAt = func(context string) string {
		seen := holds[context]
		newest := seen[len(seen)-1]
		return statusContextAt(context, newest.state, newest.at)
	}
	type read struct {
		context string
		named   status
		stale   bool
	}
	var reads []read
	for k, named := range created {
		for held := 1; held <= len(created); held++ {
			context := fmt.Sprintf("ci/%d-over-%d", named.id, created[held-1].id)
			holds[context] = created[:held]
			reads = append(reads, read{context, named, held <= k})
			rig.receipt(context, context, 5, named.at, named.id, true)
		}
	}
	var staleOlder int
	for _, r := range reads {
		newest := holds[r.context][len(holds[r.context])-1]
		older := newest.at.Before(r.named.at)
		if older && !r.stale {
			t.Fatalf("a read of %s after the delivery of status %d answers the older status %d", r.context, r.named.id, newest.id)
		}
		if older {
			staleOlder++
		}
		before := rig.graphQL.Load()
		debt := rig.debt(r.context).receiptDebt
		for pass := 1; pass <= 3; pass++ {
			if err := rig.read(debt); err != nil {
				t.Fatalf("pass %d of the repair of %s: %v", pass, r.context, err)
			}
			rig.intake()
		}
		if sent := rig.graphQL.Load() - before; sent != 1 {
			t.Errorf("the repair of %s sent %d GraphQL queries over three passes, want one, as main sends", r.context, sent)
		}
		if row := rig.row(r.context); (row.answered >= row.raw) == older {
			t.Errorf("the receipt of status %d read over status %d (stale %t) holds %+v, want it settled %t",
				r.named.id, newest.id, r.stale, row, !older)
		}
	}
	if staleOlder != 2 {
		t.Errorf("control: %d stale reads answered a status older than their receipt's, want the 2 reads of 103 over 101 and 102", staleOlder)
	}
}

// A receipt stored before its copy, whose copy the stream never accepted (the publish failed), has
// no exact copy sequence, so no loss range holds it: a loss pass over the range of lost copies, with
// the range's receipt coverage proved, sends GitHub nothing for it and leaves it unclaimed.
// Mutant: such a receipt placed at the lower bound it names (the pass reads ci/retry; fails).
func TestAFailedCopyPublishCostsNoGitHubReadAfterAnUnrelatedLoss(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "success", stamp(61)) }
	rig.storeReceipt("publish-failed", "ci/retry", 6, stamp(60), 701, true, false)
	if err := rig.js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: 7}); err != nil {
		t.Fatal(err)
	}
	rig.cover()
	rig.pass()
	if requests := rig.githubRequests.Load(); requests != 0 {
		t.Fatalf("a never-stored delivery made %d GitHub requests, want zero", requests)
	}
	if r := rig.row("publish-failed"); r.claimed != 0 {
		t.Errorf("the receipt for a never-stored copy was claimed: %+v", r)
	}
}

// A delivery of a context whose copy the stream accepted is read in a loss pass, with one GraphQL
// request, beside a receipt of that context whose copy the stream never accepted.
func TestAnUnacceptedReceiptCannotStarveAnotherDeliveryOfItsContext(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "success", stamp(61)) }
	rig.storeReceipt("publish-failed", "ci/retry", 5, stamp(50), 700, true, false)
	rig.receipt("publish-accepted", "ci/retry", 6, stamp(60), 701, true)
	if err := rig.js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: 7}); err != nil {
		t.Fatal(err)
	}
	rig.cover()
	rig.pass()
	if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 1 || rest != 0 {
		t.Fatalf("the accepted delivery cost %d GraphQL and %d REST requests, want one GraphQL request", graphQL, rest)
	}
}

// A context read claims its receipt through the copy boundary. Another receipt of the same
// context within that boundary can stay unanswered, but it cannot trigger a second read.
// Mutant: the claim guard checks for a prior claim by status ID (the newer receipt can be read; fails).
func TestAStatusContextClaimPreventsAnotherReadWithinItsBoundary(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	rig.receipt("older", "ci/z", 5, stamp(10), 301, true)
	rig.receipt("newer", "ci/z", 6, stamp(20), 302, true)
	older := rig.debt("older")
	claimed, err := rig.step.claimExpiredReceipt(ctx, older.receiptDebt, 6)
	if err != nil || !claimed {
		t.Fatalf("claim the older status's receipt: %t, %v", claimed, err)
	}
	if r := rig.row("newer"); r.answered >= r.raw {
		t.Fatalf("the claim of status 301's receipt also answered status 302's receipt: %+v", r)
	}
	newer := rig.debt("newer")
	if claimed, err := rig.step.claimExpiredReceipt(ctx, newer.receiptDebt, 6); err != nil || claimed {
		t.Fatalf("claim another read of ci/z through the same boundary: %t, %v; want false, nil", claimed, err)
	}
}

// The one context answer settles each receipt it proves within the read's copy boundary, also the
// receipt of the answer's own second, since the GraphQL answer names no id. A receipt of another
// context or beyond that boundary stays open.
func TestOneStatusContextAnswerSettlesTheVersionsItProves(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "success", stamp(30)) }
	rig.receipt("older", "ci/z", 5, stamp(10), 301, true)
	rig.receipt("newer", "ci/z", 6, stamp(20), 302, true)
	rig.receipt("tie", "ci/z", 6, stamp(30), 303, true)
	rig.receipt("other-context", "ci/w", 6, stamp(20), 304, true)
	rig.receipt("after-boundary", "ci/z", 7, stamp(20), 305, true)

	if err := rig.read(rig.debt("older").receiptDebt); err != nil {
		t.Fatalf("read ci/z: %v", err)
	}
	rig.finish()
	if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 1 || rest != 0 {
		t.Errorf("the repair sent %d GraphQL and %d REST reads for ci/z, want one GraphQL read", graphQL, rest)
	}
	for _, delivery := range []string{"older", "newer", "tie"} {
		if r := rig.row(delivery); r.answered < r.raw {
			t.Errorf("one answer proving %s left its receipt unanswered: %+v", delivery, r)
		}
	}
	for _, delivery := range []string{"other-context", "after-boundary"} {
		if r := rig.row(delivery); r.answered >= r.raw {
			t.Errorf("the answer settled %s without evidence: %+v", delivery, r)
		}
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
			testnatsstream.NotificationsStream, false, cievidence.CopiesStream, true, envoybustest.DispatchCICopiesPosition); err != nil {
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
// debt again, and keeps the lowest copy sequence any receipt named. A row the loss scan passed with
// no claim is open to the scan again. A row whose claim's read is still to answer keeps its claim, as
// finishReceipt judges that answer by the learned version. A row answered of no known version gives
// back its answer and its claim, and is open to the scan again. None of these rows named a status
// version before, so none has a status version of its answer (answered_status_*), and each learns one
// with no error.
// Mutants: the scan's mark kept (the unclaimed row stays out of the loss scan; fails); a claimed row
// with no answer giving back its claim (fails); the lower bound of the receipt that names the version
// dropped while the row was claimed (the row keeps copy 6; fails).
func TestALearnedStatusVersionOpensTheDebtToTheLossScanAgain(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	for _, row := range []struct {
		delivery, set string
		want          versionRow
	}{
		{"unclaimed", "recovery_checked = true", versionRow{raw: 4, claimed: 0, answered: 0, checked: false}},
		{"claimed", "claimed_through = 6, claimed_at = now(), recovery_checked = true", versionRow{raw: 4, claimed: 6, answered: 0, checked: true}},
		{"answered", "claimed_through = 6, claimed_at = now(), answered_through = 6, recovery_checked = true", versionRow{raw: 4, claimed: 0, answered: 0, checked: false}},
	} {
		rig.receipt(row.delivery, "ci/w-"+row.delivery, 6, time.Time{}, 0, false)
		if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set `+row.set+` where delivery_guid = $1`, row.delivery); err != nil {
			t.Fatal(err)
		}
		var answeredVersion *time.Time
		if err := rig.pool.QueryRow(ctx, `select answered_status_created_at from ci_receipt_debts where delivery_guid = $1`, row.delivery).
			Scan(&answeredVersion); err != nil || answeredVersion != nil {
			t.Fatalf("control: the %s row's answer names status version %v (%v), want none", row.delivery, answeredVersion, err)
		}
		rig.receipt(row.delivery, "ci/w-"+row.delivery, 4, stamp(40), 501, true)
		if got := rig.row(row.delivery); got != row.want {
			t.Errorf("after a receipt naming status 501 and copy 4 the %s row holds %+v, want %+v", row.delivery, got, row.want)
		}
	}
}

// A second receipt of a delivery that names the status version its row lacked, stored while the read
// that claimed the row is still to answer, costs no GitHub read: the row keeps that claim, and the
// answer that follows, of a newer status than the learned one, settles the row. So the passes send
// what they send had the delivery's first receipt named the version.
// Mutant: the claim given back where the claim's read is still to answer (the next pass reads ci/v
// again, one request more; fails).
func TestAVersionLearntBeforeTheClaimsAnswerCostsNoRead(t *testing.T) {
	t.Parallel()
	passes := func(t *testing.T, learnLate bool) (*versionRig, int32) {
		t.Helper()
		rig := newVersionRig(t)
		rig.graphQLAt = func(context string) string { return statusContextAt(context, "success", stamp(60)) }
		if learnLate {
			rig.receipt("learned", "ci/v", 5, time.Time{}, 0, false)
		} else {
			rig.receipt("learned", "ci/v", 5, stamp(50), 601, true)
		}
		if err := rig.js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: 7}); err != nil {
			t.Fatal(err)
		}
		rig.cover()
		rig.pass()
		if r := rig.row("learned"); r.claimed < r.raw || r.answered >= r.raw {
			t.Fatalf("control: the first pass left the receipt of ci/v %+v, want it claimed and its answer still to apply", r)
		}
		if learnLate {
			rig.receipt("learned", "ci/v", 5, stamp(50), 601, true)
		}
		rig.pass()
		rig.intake()
		for range 2 {
			rig.pass()
			rig.intake()
		}
		return rig, rig.githubRequests.Load()
	}
	_, named := passes(t, false)
	if named == 0 {
		t.Fatalf("control: the passes of a receipt that named its status version sent no GitHub request")
	}
	rig, learned := passes(t, true)
	if learned != named {
		t.Errorf("the passes after a receipt naming status 601 before the claim's answer sent %d GitHub requests, want %d as when the first receipt named it", learned, named)
	}
	if r := rig.row("learned"); r.answered < r.raw {
		t.Errorf("the row that learned status 601 before the answer of a newer status holds %+v, want it answered", r)
	}
}

// A second receipt of a delivery that names the status version its row lacked costs no GitHub read
// when the row's answer came from that version's own second: that answer holds no older status (the
// GraphQL answer names no id), so the row learns the version and keeps its answer, as it would had its
// first receipt named the version, and the passes after it send what they send without the second
// receipt.
// Mutant: an answer of the version's own second without an id taken as no proof (the row is owed
// again; fails).
func TestASameEpochReceiptNamingTheAnsweredStatusVersionReadsNothingMore(t *testing.T) {
	t.Parallel()
	tie := stamp(50)
	passes := func(t *testing.T, learn bool) (*versionRig, int32) {
		t.Helper()
		rig := newVersionRig(t)
		rig.graphQLAt = func(context string) string { return statusContextAt(context, "failure", tie) }
		rig.receipt("learned", "ci/x", 5, time.Time{}, 0, false)
		if err := rig.js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: 7}); err != nil {
			t.Fatal(err)
		}
		rig.cover()
		rig.pass()
		rig.intake()
		if r := rig.row("learned"); r.answered < r.raw {
			t.Fatalf("control: the first pass left the unversioned receipt of ci/x unanswered (%+v), so nothing is learned below", r)
		}
		if learn {
			rig.receipt("learned", "ci/x", 5, tie, 102, true)
		}
		for range 3 {
			rig.pass()
			rig.intake()
		}
		return rig, rig.githubRequests.Load()
	}
	_, without := passes(t, false)
	if without == 0 {
		t.Fatalf("control: the passes without the second receipt sent no GitHub request")
	}
	rig, with := passes(t, true)
	if with != without {
		t.Errorf("the passes after a receipt naming status 102 of the answer's second sent %d GitHub requests, want %d as without it", with, without)
	}
	if r := rig.row("learned"); r.answered < r.raw {
		t.Errorf("the row that learned status 102 holds %+v, want it answered by the answer of that status's second", r)
	}
	var created *time.Time
	var id *int64
	if err := rig.pool.QueryRow(t.Context(), `select status_created_at, status_id from ci_receipt_debts where delivery_guid = 'learned'`).
		Scan(&created, &id); err != nil {
		t.Fatal(err)
	}
	if created == nil || !created.Equal(tie) || id == nil || *id != 102 {
		t.Errorf("the row names status %v at %v, want 102 at %s", id, created, tie)
	}
}

// A loss page reads a receipt row as one to skip by the state it saw, as when a sibling receipt of
// the same object and status version holds a claim through the row's copy (claimed). A receipt that names the
// row's status version after that page opens the row's debt again, so the page's skip must not mark
// the row scanned: the row it judged has changed, and every later loss page would pass it. A repair
// that claims the row after the page changes it too.
// Mutants: the skip written by the delivery's key alone (the opened row is marked scanned; fails);
// the skip not conditioned on the version (late-ci/s marked scanned; fails); the skip not conditioned
// on the row's sequence, claim and answer (late-ci/u marked scanned; fails).
func TestAStaleSkipLeavesADebtAReceiptOpenedAfterThePage(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	for _, statusContext := range []string{"ci/s", "ci/t", "ci/u"} {
		rig.receipt("sibling-"+statusContext, statusContext, 5, time.Time{}, 0, false)
		rig.receipt("late-"+statusContext, statusContext, 5, time.Time{}, 0, false)
	}
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set claimed_through = 6 where delivery_guid like 'sibling-%'`); err != nil {
		t.Fatal(err)
	}
	stale, unchanged, claimed := rig.debt("late-ci/s"), rig.debt("late-ci/t"), rig.debt("late-ci/u")
	if !stale.claimed || !unchanged.claimed || !claimed.claimed {
		t.Fatalf("control: the page reads the receipts of late-ci/s (%t), late-ci/t (%t) and late-ci/u (%t) as open though their siblings' claims cover them",
			stale.claimed, unchanged.claimed, claimed.claimed)
	}
	rig.receipt("late-ci/s", "ci/s", 5, stamp(40), 601, true)
	if err := rig.step.skipLossReceipt(ctx, stale.receiptDebt); err != nil {
		t.Fatal(err)
	}
	if r := rig.row("late-ci/s"); r.checked {
		t.Errorf("the page's skip marked the receipt of late-ci/s scanned after a receipt naming status 601 opened its debt again (%+v)", r)
	}
	// A repair claims late-ci/u after the page read it open: a skip marking it scanned would keep it
	// out of every later scan once that claim is given back.
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set claimed_through = 6 where delivery_guid = 'late-ci/u'`); err != nil {
		t.Fatal(err)
	}
	if err := rig.step.skipLossReceipt(ctx, claimed.receiptDebt); err != nil {
		t.Fatal(err)
	}
	if r := rig.row("late-ci/u"); r.checked {
		t.Errorf("the page's skip marked the receipt of late-ci/u scanned after a repair claimed it (%+v)", r)
	}
	if err := rig.step.skipLossReceipt(ctx, unchanged.receiptDebt); err != nil {
		t.Fatal(err)
	}
	if r := rig.row("late-ci/t"); !r.checked {
		t.Errorf("control: the page's skip left the unchanged receipt of late-ci/t open to the scan (%+v)", r)
	}
}

// A request refused by the pass's budget is never sent and gives its claim back. A later pass
// with budget for one request reads the named context and settles its receipt.
// Mutant: a refused request keeps its claim (the later pass skips the receipt; fails).
func TestAStatusRepairGivesBackAClaimWhenTheBudgetRefusesTheRead(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	second := stamp(70)
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "failure", stamp(71)) }
	rig.receipt("budget", "ci/b", 5, second, 601, true)
	if _, err := rig.step.Publisher.GitHub.RepositoryToken(ctx, "octo-org", "octo-repo"); err != nil {
		t.Fatalf("mint the token before the passes: %v", err)
	}
	debt := rig.debt("budget").receiptDebt
	for pass := 1; pass <= 3; pass++ {
		r := rig.reads()
		r.ctx = githubreads.WithBudget(r.ctx, 0)
		_, err := rig.step.readExpiredReceipt(r.ctx, r, debt)
		if !errors.Is(err, githubreads.ErrBudgetSpent) {
			t.Fatalf("budget refused pass %d: error %v; want the budget error", pass, err)
		}
		if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 0 || rest != 0 {
			t.Fatalf("after pass %d the repair sent %d GraphQL reads and %d REST status list reads, want none", pass, graphQL, rest)
		}
		if r := rig.row("budget"); r.claimed != 0 || r.answered >= r.raw {
			t.Fatalf("after pass %d the receipt holds %+v; want no claim and no answer", pass, r)
		}
	}
	r := rig.reads()
	r.ctx = githubreads.WithBudget(r.ctx, 1)
	if _, err := rig.step.readExpiredReceipt(r.ctx, r, debt); err != nil {
		t.Fatalf("read the receipt with budget left: %v", err)
	}
	rig.finish()
	if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 1 || rest != 0 {
		t.Fatalf("the pass with budget sent %d GraphQL reads and %d REST status list reads, want one GraphQL read", graphQL, rest)
	}
	if r := rig.row("budget"); r.answered < r.raw {
		t.Fatalf("GraphQL naming a later status of ci/b left the receipt of status 601 unanswered (%+v)", r)
	}
}

// A Dispatch of the release before this one claims a status receipt under its own rule, and its
// answer cannot settle a receipt that names a status version. Once it stores its answer it holds the
// claim at claimed_at 'infinity', which no lease reaches, so the claim would keep the receipt out of
// every later loss scan. After the roll forward a pass gives such a claim of a versioned receipt,
// which this release did not make and whose answer ci_repair_outbox no longer holds, a fresh
// claimed_at, and frees it once CIRepairClaimLease has passed, opening the row to the loss scan
// again; a read of this release then answers the receipt. A claim this release made stays, as does
// an earlier claim whose answer the outbox still holds, and an older claim on an unversioned sibling
// stays without blocking that read.
// Mutants: no fresh claimed_at for such a claim (the claim of status 701's receipt is never freed;
// fails); a fresh claimed_at for every claim at 'infinity' (the claim this release made on status
// 702's receipt, or the one whose answer waits in the outbox, gets one; fails); a freed claim that
// leaves the row out of the loss scan (the loss scan holds no receipt of status 701; fails); any old
// claim blocks every version (the unversioned sibling blocks the read of status 701; fails).
func TestAnEarlierReleasesClaimOnAVersionedReceiptIsTakenBackAfterTheRollForward(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	rig.graphQLAt = func(context string) string { return statusContextAt(context, "success", stamp(81)) }
	rig.receipt("earlier-claim", "ci/e", 5, stamp(80), 701, true)
	rig.receipt("earlier-unversioned", "ci/e", 6, time.Time{}, 0, false)
	rig.receipt("own-claim", "ci/o", 5, stamp(80), 702, true)
	rig.receipt("outbox-claim", "ci/q", 5, stamp(80), 703, true)
	if claimed, err := rig.step.claimExpiredReceipt(ctx, rig.debt("own-claim").receiptDebt, 6); err != nil || !claimed {
		t.Fatalf("claim the receipt of status 702 under this release: %t, %v", claimed, err)
	}
	// This release stored the answer of its read of status 702's context, and published it.
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set claimed_at = 'infinity' where delivery_guid = 'own-claim'`); err != nil {
		t.Fatal(err)
	}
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
		int64(0), envoybustest.DispatchCICopiesPosition, cievidence.CopiesStream)
	if err != nil || tag.RowsAffected() != 2 {
		t.Fatalf("run the earlier release's claim of both ci/e receipts: %v, %v", tag, err)
	}
	// The earlier release stored the answers of its reads: each claim stays, its lease through its boundary.
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set claimed_at = 'infinity', lease_through = claimed_through where context = 'ci/e'`); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set answered_through = greatest(answered_through, $8)
		where repo = lower($1) and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
			and stream_epoch = $7 and answered_through < $8 and raw_seq <= $8
			and ((raw_stream = $9 and $10) or
				(raw_stream = $11 and $12 and claimed_through = $8 and exists (select 1 from ci_event_positions
					where durable = $13 and worker = 0 and stream_epoch = $7)))`,
		testRepo, readerSHA, contracts.GithubStatusKind, 0, "ci/e", 0, rig.copyEpoch, 6,
		testnatsstream.NotificationsStream, false, cievidence.CopiesStream, true, envoybustest.DispatchCICopiesPosition); err != nil {
		t.Fatalf("run the earlier release's settle of status 701's receipt: %v", err)
	}
	if r := rig.row("earlier-claim"); r.claimed != 6 || r.answered != 0 {
		t.Fatalf("control: after the earlier release's claim and settle the receipt of status 701 holds %+v, want claimed through 6 and unanswered", r)
	}
	if r := rig.row("earlier-unversioned"); r.claimed != 6 || r.answered != 6 {
		t.Fatalf("control: the earlier release must claim and settle the unversioned sibling (%+v)", r)
	}
	// The earlier release also claimed status 703's receipt, and the answer of that read still waits
	// in ci_repair_outbox.
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set claimed_through = 6, claimed_at = 'infinity', lease_through = 6
		where delivery_guid = 'outbox-claim'`); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(ctx, `insert into ci_repair_outbox (message_id, subject, answer, repo, head_sha, kind, object_id, context,
			attempt, stream_epoch, raw_stream, claimed_through)
		values ('outbox-claim-answer', $1, '{}'::bytea, lower($2), $3, $4, 0, 'ci/q', 0, $5, $6, 6)`,
		contracts.GithubCIRepairSubject("octo-org", "octo-repo"), testRepo, readerSHA, contracts.GithubStatusKind, rig.copyEpoch,
		cievidence.CopiesStream); err != nil {
		t.Fatal(err)
	}
	if err := rig.step.releaseLapsedClaims(ctx); err != nil {
		t.Fatalf("release lapsed claims after the roll forward: %v", err)
	}
	if c := rig.claim("earlier-claim"); c.through != 6 || !c.fresh || c.versioned {
		t.Fatalf("after the roll forward the earlier release's claim of status 701's receipt is %+v; want it through 6, with a fresh claimed_at, and not this release's", c)
	}
	if c := rig.claim("own-claim"); c.through != 6 || !c.infinite || !c.versioned {
		t.Errorf("the pass changed the claim this release made on status 702's receipt (%+v)", c)
	}
	if c := rig.claim("outbox-claim"); c.through != 6 || !c.infinite {
		t.Errorf("control: the pass gave a fresh claimed_at to the earlier release's claim of status 703's receipt, whose answer ci_repair_outbox still holds (%+v)", c)
	}
	// The lease passes, and a loss scan has passed the row while the claim held it.
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set claimed_at = claimed_at - $1::bigint * interval '1 microsecond',
			recovery_checked = true
		where delivery_guid = 'earlier-claim'`, (CIRepairClaimLease + time.Minute).Microseconds()); err != nil {
		t.Fatal(err)
	}
	if err := rig.step.releaseLapsedClaims(ctx); err != nil {
		t.Fatalf("release lapsed claims after the lease: %v", err)
	}
	if r, c := rig.row("earlier-claim"), rig.claim("earlier-claim"); r.claimed != 0 || c.versioned || r.checked {
		t.Fatalf("once its lease passed the earlier release's claim of status 701's receipt holds %+v (versioned %t); want it freed and open to the loss scan", r, c.versioned)
	}
	if c := rig.claim("own-claim"); c.through != 6 || !c.infinite {
		t.Errorf("the pass freed the claim this release made on status 702's receipt (%+v)", c)
	}
	if r := rig.row("earlier-unversioned"); r.claimed != 6 || r.answered != 6 {
		t.Errorf("the pass changed the settled unversioned sibling (%+v)", r)
	}
	if c := rig.claim("outbox-claim"); c.through != 6 || !c.infinite {
		t.Errorf("the pass freed the earlier release's claim of status 703's receipt, whose answer ci_repair_outbox still holds (%+v)", c)
	}
	if err := rig.read(rig.debt("earlier-claim").receiptDebt); err != nil {
		t.Fatalf("read the receipt of status 701 after the roll forward: %v", err)
	}
	rig.finish()
	if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 1 || rest != 0 {
		t.Fatalf("the repair sent %d GraphQL reads and %d REST status list reads after the roll forward, want one GraphQL read", graphQL, rest)
	}
	if r := rig.row("earlier-claim"); r.answered < r.raw {
		t.Fatalf("after the roll forward the read of status 701's context left its receipt unanswered (%+v)", r)
	}
}

func TestAnAppliedStatusAnswerKeepsTheGreatestProvedVersion(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	rig := versionRig{t: t, pool: pool, copyEpoch: testEpoch}
	const name = "ci/proof"
	rig.receipt("legacy", name, 5, time.Time{}, 0, false)
	rig.receipt("versioned", name, 5, stamp(10), 101, true)
	held := testStatus{readerSHA, name, "success", 900, stamp(30), botA}
	applyEach(t, pool, held.delivery(t, 4))

	for i, tc := range []struct {
		name         string
		observedAt   int
		observedID   *int64
		context      string
		status       int
		boundary     uint64
		wantBoundary int64
		wantAt       *time.Time
		wantID       *int64
	}{
		{"request failed", 30, new(int64(100)), name, http.StatusBadGateway, 6, 0, nil, nil},
		{"context absent", 30, new(int64(100)), "ci/other", http.StatusOK, 6, 0, nil, nil},
		{"ID absent at held second", 30, nil, name, http.StatusOK, 6, 6, new(stamp(30)), nil},
		{"same second gains ID", 30, new(int64(202)), name, http.StatusOK, 7, 7, new(stamp(30)), new(int64(202))},
		{"boundary does not advance", 30, new(int64(250)), name, http.StatusOK, 7, 7, new(stamp(30)), new(int64(202))},
		{"older despite larger ID", 25, new(int64(999)), name, http.StatusOK, 8, 8, new(stamp(30)), new(int64(202))},
		{"lower ID at same second", 30, new(int64(201)), name, http.StatusOK, 9, 9, new(stamp(30)), new(int64(202))},
		{"late answer has no ID", 30, nil, name, http.StatusOK, 10, 10, new(stamp(30)), new(int64(202))},
		{"higher ID at same second", 30, new(int64(203)), name, http.StatusOK, 11, 11, new(stamp(30)), new(int64(203))},
		{"newer second without ID", 40, nil, name, http.StatusOK, 12, 12, new(stamp(40)), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observed := testStatus{readerSHA, tc.context, "failure", 0, stamp(tc.observedAt), nil}.rest()
			observed.ID = tc.observedID
			readAt := stamp(100 + i)
			raw := envelopeRaw(t, contracts.GithubCIRepairEnvelope(contracts.RepairInput{
				Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: name, HeadSHA: readerSHA,
				Reason: contracts.RepairColdStart, Boundary: tc.boundary, BoundaryEpoch: rig.copyEpoch,
				ReadAt: readAt, BackfillStartedAt: readAt, Status: tc.status, Phase: contracts.RepairPhaseObject,
				Body: contracts.StatusListAnswerBody([]contracts.StatusListEntry{observed}),
			}), rig.copyEpoch+100, uint64(100+i))
			raw.Stream = testnatsstream.NotificationsStream
			if r := applyCommitted(t, pool, NewRegistry(StatusHandler()), raw)[0]; r.Refused != "" || r.Parked != "" {
				t.Fatalf("apply the status answer: %+v", r)
			}
			for _, delivery := range []string{"versioned", "legacy"} {
				var boundary int64
				var createdAt *time.Time
				var id *int64
				if err := pool.QueryRow(ctx, `select answered_through, answered_status_created_at, answered_status_id
					from ci_receipt_debts where delivery_guid = $1`, delivery).Scan(&boundary, &createdAt, &id); err != nil {
					t.Fatalf("read the proof for %s: %v", delivery, err)
				}
				if boundary != tc.wantBoundary {
					t.Fatalf("%s answered through %d, want %d", delivery, boundary, tc.wantBoundary)
				}
				if !sameInstant(createdAt, tc.wantAt) || !reflect.DeepEqual(id, tc.wantID) {
					t.Errorf("%s proof = (%v, %v), want (%v, %v)", delivery, createdAt, id, tc.wantAt, tc.wantID)
				}
			}
		})
	}
}

// A status receipt whose claim is refused, because a versioned claim of its context already reaches
// it, must not take its context's place from a later lost status in the same pass.
// Mutant: the page skips only a claim of the same version (the later status stays unread).
func TestARefusedClaimLeavesALaterStatusOfItsContextToTheSamePass(t *testing.T) {
	for _, withTie := range []bool{false, true} {
		t.Run(fmt.Sprintf("a status of the same second before it %t", withTie), func(t *testing.T) {
			rig := newVersionRig(t)
			ctx := t.Context()
			rig.graphQLAt = func(context string) string { return statusContextAt(context, "success", stamp(50)) }
			rig.receipt("first", "ci/x", 5, stamp(50), 101, true)
			if withTie {
				rig.receipt("tie", "ci/x", 6, stamp(50), 102, true)
			}
			if err := rig.read(rig.debt("first").receiptDebt); err != nil {
				t.Fatal(err)
			}
			rig.finish()
			if _, err := rig.js.Publish(cievidence.CopiesSubjectPrefix+"octo-org.octo-repo.status.failure", []byte("copy")); err != nil {
				t.Fatal(err)
			}
			rig.receipt("later", "ci/x", 7, stamp(55), 103, true)
			if err := rig.js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: 8}); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.pool.Exec(ctx, `update ci_loss_recovery set last_seq = 7, retained_through = 7`); err != nil {
				t.Fatal(err)
			}
			rig.cover()
			rig.graphQLAt = func(context string) string { return statusContextAt(context, "failure", stamp(56)) }
			for i := 1; i <= 4; i++ {
				rig.pass()
				rig.finish()
			}
			if r := rig.row("later"); r.answered < r.raw || rig.graphQL.Load() != 2 {
				t.Errorf("after four passes the later status is %+v with %d reads in all; want it answered by the second read", r, rig.graphQL.Load())
			}
		})
	}
}

// A receipt that names a status version, stored at a new stream epoch, opens its delivery again, also
// when the delivery's row at the old epoch is answered, as main stores the receipt of a redelivery.
// Mutant: any answered row at another epoch drops the receipt (fails).
func TestAVersionLearntAfterAReplacementReopensTheDelivery(t *testing.T) {
	for _, versioned := range []bool{false, true} {
		t.Run(fmt.Sprintf("the earlier receipt versioned %t", versioned), func(t *testing.T) {
			rig := newVersionRig(t)
			ctx := t.Context()
			rig.receipt("again", "ci/x", 5, stamp(50), 602, versioned)
			if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set claimed_through = 6, answered_through = 6 where delivery_guid = 'again' and not $1`, versioned); err != nil {
				t.Fatal(err)
			}
			first := rig.copyEpoch
			rig.copyEpoch += 1000
			rig.receipt("again", "ci/x", 1, stamp(50), 602, true)
			var rows int
			if err := rig.pool.QueryRow(ctx, `select count(*) from ci_receipt_debts where delivery_guid = 'again' and stream_epoch > $1`, first).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if rows != 1 {
				t.Errorf("the redelivery's receipt at the new epoch has %d rows, want 1", rows)
			}
		})
	}
}

// Two receipts of one delivery applied at once, one naming the copy's lower bound 6 and no status
// version, one naming the lower bound 4 and status 102, leave one row with both, whichever commits
// first: the second insert waits on the first's row, finds it on conflict, and learns from it under
// the object's lock (learnReceipt).
// Mutant: no learn after an insert that found the row (the row keeps copy 6 or no version; fails).
func TestTwoReceiptsOfADeliveryAppliedAtOnceLeaveOneRowWithBoth(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	epoch := time.Now().Add(-time.Hour).UnixMicro()
	created := stamp(50).UTC()
	receipt := func(raw uint64, version bool, seq uint64) Message {
		r := &contracts.GitHubCIReceipt{Repository: contracts.GitHubCIReceiptRepository{FullName: testRepo, ID: 1}, HeadSHA: readerSHA,
			Kind: contracts.GithubStatusKind, Context: "ci/x", DeliveryGUID: "both", RawStream: cievidence.CopiesStream,
			RawSequence: raw, RawEpoch: epoch, ReceiptFirst: true}
		if version {
			r.StatusCreatedAt, r.StatusID = created.Format(time.RFC3339), 102
		}
		return Message{PublishedAt: time.Now(), StreamSeq: seq, Receipt: r}
	}
	for _, versionFirst := range []bool{false, true} {
		if _, err := pool.Exec(ctx, `delete from ci_receipt_debts`); err != nil {
			t.Fatal(err)
		}
		first, second := receipt(6, false, 1), receipt(4, true, 2)
		if versionFirst {
			first, second = second, first
		}
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := applyReceipt(ctx, tx, first); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			done <- pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				_, err := applyReceipt(ctx, tx, second)
				return err
			})
		}()
		testwait.Until(t, "the second receipt's insert waiting on the first's row", func() (int, bool) {
			var waiting int
			err := pool.QueryRow(ctx, `select count(*) from pg_stat_activity
				where datname = current_database() and wait_event_type = 'Lock'`).Scan(&waiting)
			return waiting, err == nil && waiting > 0
		})
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatalf("apply the second receipt: %v", err)
		}
		var rows int
		var raw int64
		var at *time.Time
		var id *int64
		if err := pool.QueryRow(ctx, `select count(*), min(raw_seq), min(status_created_at), min(status_id)
			from ci_receipt_debts where delivery_guid = 'both'`).Scan(&rows, &raw, &at, &id); err != nil {
			t.Fatal(err)
		}
		if rows != 1 || raw != 4 || at == nil || !at.Equal(created) || id == nil || *id != 102 {
			t.Errorf("with the versioned receipt first %t, the delivery holds %d rows, copy %d, status %v at %v; want one row, copy 4, status 102 at %s",
				versionFirst, rows, raw, id, at, created)
		}
	}
}

// A status receipt stored before its copy, whose copy the broker never accepts (copy_seq 0), holds its context
// as main's one receipt at the same position of the receipt stream holds it, until the receipt intake has
// applied a receipt published more than a minute after it (or the prune removes its row 72 hours after it was
// stored, on a stream that carries no later receipt); main stores no receipt for a copy that the broker never
// accepted, so this is a named limit. While
// it holds, need 12 leaves the context out, as it leaves out main's receipt, and the loss recovery reads
// nothing for it (it is in no loss range), so the reads after the gap read nothing and end with the ERROR that
// counts the held head. Once a later receipt is applied, the receipt holds nothing, need 12 reads the status
// that the gap holds once, as main reads it with no receipt, the answer serves it and the reads end. The hold
// adds no read of this context and repeats none: one read in all, after the hold.
// Mutants: the receipt holds whatever the intake applies (no read after the later receipt; fails); need 12
// reads the context of a receipt with no accepted copy (a read while the receipt holds; fails); the reads owe
// such a receipt by its lower bound (the reads do not end while it holds; fails).
func TestAStatusReceiptWhoseCopyIsNeverAcceptedIsReadOnceItsHoldEnds(t *testing.T) {
	t.Parallel()
	s := newLossSeed(t)
	s.gap(s.epoch, s.after(-30), true)
	s.exec(`update ci_loss_recovery set phase = 'finished'`)
	s.exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid,
			stream_epoch, raw_seq, received_at, receipt_seq, raw_stream, copy_seq, status_created_at, status_id,
			first_receipt_at, first_receipt_epoch, first_receipt_seq)
		values ($1, $2, $3, $4, 0, 'ci/lost', 0, 'never-accepted', $5, 3, $6, 1, $7, 0, $8, 900, $6, 900, 1)`,
		testRepo, testRepoID, s.sha, contracts.GithubStatusKind, s.epoch, s.after(-35), cievidence.CopiesStream,
		time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC))
	receiptsApplied(t, s.pool, "never-accepted", 0)
	s.set(s.read, githubFailure("ci/lost"))
	notApplied := func() bool {
		t.Helper()
		return slices.ContainsFunc(readHead(t, s.pool, testRepo, s.sha).Touching("ci/lost"),
			func(gap Gap) bool { return gap.Reason == GapCICopyNotApplied })
	}
	held := []string{"INFO started 1", "ERROR ended 1"}
	s.wantPass("the first pass", s.after(0), nil, held[:1])
	s.wantPass("the next pass", s.after(5), nil, held)
	if !notApplied() {
		t.Fatalf("control: while B's first receipt holds, ci/lost does not read %s", GapCICopyNotApplied)
	}
	receiptsApplied(t, s.pool, "never-accepted", 2*time.Minute)
	s.wantPass("once the intake applied a receipt published 2 minutes after it", s.after(10), []string{s.read}, append(slices.Clone(held), "INFO started 1"))
	s.applyWithReceipts()
	s.wantPass("after the answer is applied", s.after(15), nil, append(slices.Clone(held), "INFO started 1", "INFO ended 0"))
	if notApplied() || s.heldByGap(s.sha, "ci/lost") {
		t.Errorf("after the answer ci/lost reads ci_copy_not_applied %t and status_before_lane_gap %t, want both false",
			notApplied(), s.heldByGap(s.sha, "ci/lost"))
	}
}

// receiptsApplied records that the receipt intake (cievidence.ReceiptsDurable) has applied a receipt
// published after the first receipt that stored delivery's row (received_at, its publish time;
// applied_receipt_published_at, which only the intake's commit writes), and that its watch has seen the
// acknowledgement at the same time.
func receiptsApplied(t *testing.T, pool *store.Pool, delivery string, after time.Duration) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq,
			last_applied_published_at, last_commit_at, applied_receipt_published_at)
		select $1, 0, 900, 1, at, now(), at
		from (select (select min(received_at) from ci_receipt_debts where delivery_guid = $2) + $3::interval as at) published
		on conflict (durable, worker) do update set last_applied_published_at = excluded.last_applied_published_at,
			applied_receipt_published_at = excluded.applied_receipt_published_at`,
		cievidence.ReceiptsDurable, delivery, after); err != nil {
		t.Fatal(err)
	}
}

// statusReceiptRaw is a receipt of the status delivery on context ci/x of readerSHA in the copy stream of
// epoch, naming the copy's lower bound rawSeq (its accepted sequence where accepted) and the status created
// at created with id.
func statusReceiptRaw(t *testing.T, delivery string, epoch int64, rawSeq, receiptSeq uint64, created time.Time, id int64, accepted bool) Raw {
	t.Helper()
	marks := ""
	if accepted {
		marks = `,"copy_accepted":true`
	}
	payload := fmt.Sprintf(`{"repository":{"full_name":"octo-org/octo-repo","id":1},"head_sha":%q,"kind":"status","context":"ci/x",`+
		`"raw_stream":%q,"raw_sequence":%d,"raw_epoch":%d,"receipt_first":true%s,"status_created_at":%q,"status_id":%d}`,
		readerSHA, cievidence.CopiesStream, rawSeq, epoch, marks, created.UTC().Format(time.RFC3339), id)
	raw := envelopeRaw(t, contracts.Envelope{Source: "envoy", SourceEventID: delivery,
		Topic: cievidence.ReceiptsSubjectPrefix + "octo-org.octo-repo.status.failure", Payload: payload,
		DedupeKey: contracts.GitHubCIReceiptDedupeKey(delivery)}, 900, receiptSeq)
	raw.Stream = cievidence.ReceiptsStream
	// A receipt with no accepted copy holds its context until the intake applies a receipt published a
	// minute after it.
	raw.PublishedAt = time.Now().UTC()
	return raw
}

// A status receipt takes the answer that a row of its context holds where that answer holds no status older
// than the receipt's, as main's receipt takes every answer of its context. Copy A of status 1 is lost and a
// need-11 read answers it through sequence 10 with a status of a later second than status 2; the receipt of
// status 2, whose copy is 5, reaches the intake after that answer and is answered through 10, so it holds
// nothing. The receipt of status 3, newer than the answer, takes nothing and stays owed.
// Mutants: only a row of the same version gives its answer (the receipt of status 2 stays owed; fails);
// every row gives its answer (the receipt of status 3 is answered; fails).
func TestAStatusReceiptTakesTheAnswerThatHoldsItsStatus(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(ctx, `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt,
			delivery_guid, stream_epoch, raw_seq, received_at, receipt_seq, raw_stream, copy_seq, status_created_at, status_id,
			claimed_through, answered_through, answered_status_created_at)
		values ('octo-org/octo-repo', 1, $1, 'status', 0, 'ci/x', 0, 'lost-a', 700, 3, now(), 1, $2, 3, $3, 101, 10, 10, $4)`,
		readerSHA, cievidence.CopiesStream, stamp(10), stamp(30)); err != nil {
		t.Fatal(err)
	}
	owed := func(delivery string) (int64, bool) {
		t.Helper()
		var answered int64
		var uncovered bool
		if err := pool.QueryRow(ctx, `select answered_through, exists (select from ci_receipt_uncovered u where u.delivery_guid = $1)
			from ci_receipt_debts where delivery_guid = $1`, delivery).Scan(&answered, &uncovered); err != nil {
			t.Fatalf("read the receipt of %s: %v", delivery, err)
		}
		return answered, uncovered
	}
	for _, raw := range []Raw{
		statusReceiptRaw(t, "status-2", 700, 5, 2, stamp(20), 102, true),
		statusReceiptRaw(t, "status-3", 700, 6, 3, stamp(40), 103, true),
	} {
		if r := applyCommitted(t, pool, NewRegistry(), raw)[0]; r.Refused != "" || r.Parked != "" {
			t.Fatalf("apply the receipt at %d: %+v", raw.StreamSeq, r)
		}
	}
	if answered, uncovered := owed("status-2"); answered != 10 || uncovered {
		t.Errorf("the receipt of status 2 holds answered through %d, uncovered %t; want the answer through 10, covered", answered, uncovered)
	}
	if answered, uncovered := owed("status-3"); answered != 0 || !uncovered {
		t.Errorf("the receipt of status 3 holds answered through %d, uncovered %t; want no answer, owed", answered, uncovered)
	}
}

// A read can answer a status context while the first receipt of a newer status of that context is stored
// in a transaction not yet committed, so the read's answer cannot settle that receipt's row. The receipt
// that names the copy's exact sequence, main's one receipt, then gives the row that answer, as main's
// insert of that receipt takes every answer of its context: the receipt of the accepted copy, or the one
// receipt of a copy-first listener that a redelivery reaches while listeners of both releases run. Status
// A's copy 3 is lost; B's first receipt, naming the lower bound 5, waits uncommitted while a read's answer
// through 10 that holds B's status commits. B's first receipt then holds no answer and holds its context,
// as main's one receipt at that position of the receipt stream holds it; B's receipt of copy 5 then leaves B
// answered through 10. The same order with an answer older than B's status leaves B owed.
// Mutants: no answer taken at the exact receipt (B stays owed; fails); every answer taken (the older
// answer settles B; fails); the answer taken only at a receipt marked copy_accepted (B stays owed after
// the copy-first listener's receipt; fails).
func TestTheAcceptedReceiptTakesTheAnswerItsFirstReceiptMissed(t *testing.T) {
	t.Parallel()
	for _, exact := range []struct {
		name string
		raw  func(t *testing.T) Raw
	}{
		{"accepted copy", func(t *testing.T) Raw { return statusReceiptRaw(t, "status-b", testEpoch, 5, 2, stamp(40), 102, true) }},
		{"copy-first listener", func(t *testing.T) Raw {
			return copyFirstStatusReceiptRaw(t, "status-b", testEpoch, 5, 2, stamp(40), 102)
		}},
	} {
		for _, tc := range []struct {
			name     string
			answerAt time.Time
			taken    bool
		}{
			{"an answer holding B's status", stamp(40), true},
			{"an answer older than B's status", stamp(20), false},
		} {
			t.Run(exact.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				pool, ctx := testPool(t)
				if _, err := pool.Exec(ctx, `insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at)
					values ($1, 0, $2, 1, now(), now())`, copyPositionKey(cievidence.CopiesStream), testEpoch); err != nil {
					t.Fatal(err)
				}
				applyEach(t, pool, testStatus{readerSHA, "ci/x", "success", 900, stamp(5), botA}.delivery(t, 2))
				if _, err := pool.Exec(ctx, `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt,
						delivery_guid, stream_epoch, raw_seq, received_at, receipt_seq, raw_stream, copy_seq, status_created_at, status_id)
					values ('octo-org/octo-repo', 1, $1, 'status', 0, 'ci/x', 0, 'status-a', $2, 3, now(), 1, $3, 3, $4, 101)`,
					readerSHA, testEpoch, cievidence.CopiesStream, stamp(10)); err != nil {
					t.Fatal(err)
				}
				observed := testStatus{readerSHA, "ci/x", "failure", 0, tc.answerAt, nil}.rest()
				observed.ID = new(int64(102))
				readAt := stamp(60)
				answer := envelopeRaw(t, contracts.GithubCIRepairEnvelope(contracts.RepairInput{
					Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: "ci/x", HeadSHA: readerSHA,
					Reason: contracts.RepairColdStart, Boundary: 10, BoundaryEpoch: testEpoch, ReadAt: readAt, BackfillStartedAt: readAt,
					Status: http.StatusOK, Phase: contracts.RepairPhaseObject,
					Body: contracts.StatusListAnswerBody([]contracts.StatusListEntry{observed}),
				}), testEpoch+100, 10)
				answer.Stream = testnatsstream.NotificationsStream
				firstReceipt := &contracts.GitHubCIReceipt{Repository: contracts.GitHubCIReceiptRepository{FullName: testRepo, ID: 1},
					HeadSHA: readerSHA, Kind: contracts.GithubStatusKind, Context: "ci/x", DeliveryGUID: "status-b",
					RawStream: cievidence.CopiesStream, RawSequence: 5, RawEpoch: testEpoch, ReceiptFirst: true,
					StatusCreatedAt: stamp(40).UTC().Format(time.RFC3339), StatusID: 102}
				first, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := applyReceipt(ctx, first, Message{PublishedAt: time.Now(), StreamSeq: 1, Receipt: firstReceipt}); err != nil {
					_ = first.Rollback(ctx)
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() {
					done <- pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
						results, err := ApplyBatch(ctx, tx, NewRegistry(StatusHandler()), []Raw{answer})
						if err == nil && (results[0].Refused != "" || results[0].Parked != "") {
							err = fmt.Errorf("the answer was not applied: %+v", results[0])
						}
						return err
					})
				}()
				select {
				case err := <-done:
					if err != nil {
						_ = first.Rollback(ctx)
						t.Fatalf("apply the read's answer: %v", err)
					}
				case <-time.After(30 * time.Second):
					_ = first.Rollback(ctx)
					t.Fatalf("the read's answer waited on the first receipt's transaction")
				}
				if err := first.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				answered := func() (through int64, owed bool) {
					t.Helper()
					if err := pool.QueryRow(ctx, `select answered_through, exists (select from ci_receipt_uncovered u
							where u.delivery_guid = d.delivery_guid and u.stream_epoch = d.stream_epoch)
						from ci_receipt_debts d where d.delivery_guid = 'status-b'`).Scan(&through, &owed); err != nil {
						t.Fatal(err)
					}
					return through, owed
				}
				var a int64
				if err := pool.QueryRow(ctx, `select answered_through from ci_receipt_debts where delivery_guid = 'status-a'`).Scan(&a); err != nil || a != 10 {
					t.Fatalf("control: the read answered A through %d, %v; want 10", a, err)
				}
				if through, owed := answered(); through != 0 || !owed {
					t.Fatalf("control: B's first receipt holds answered through %d, owed %t; want no answer, as the read could not see it, and owed, as main's receipt at that position holds the context", through, owed)
				}
				if r := applyCommitted(t, pool, NewRegistry(), exact.raw(t))[0]; r.Refused != "" || r.Parked != "" {
					t.Fatalf("apply B's receipt of copy 5: %+v", r)
				}
				through, owed := answered()
				if tc.taken && (through != 10 || owed) || !tc.taken && (through != 0 || !owed) {
					t.Errorf("B's row holds answered through %d, owed %t; want the answer through 10 taken %t", through, owed, tc.taken)
				}
			})
		}
	}
}

// copyFirstStatusReceiptRaw is the one receipt that a copy-first listener stores for the status delivery on
// context ci/x of readerSHA, once the copy stream of epoch accepted its copy at rawSeq: it has no
// receipt_first mark and names the copy's own sequence.
func copyFirstStatusReceiptRaw(t *testing.T, delivery string, epoch int64, rawSeq, receiptSeq uint64, created time.Time, id int64) Raw {
	t.Helper()
	payload := fmt.Sprintf(`{"repository":{"full_name":"octo-org/octo-repo","id":1},"head_sha":%q,"kind":"status","context":"ci/x",`+
		`"raw_stream":%q,"raw_sequence":%d,"raw_epoch":%d,"status_created_at":%q,"status_id":%d}`,
		readerSHA, cievidence.CopiesStream, rawSeq, epoch, created.UTC().Format(time.RFC3339), id)
	raw := envelopeRaw(t, contracts.Envelope{Source: "envoy", SourceEventID: delivery,
		Topic: cievidence.ReceiptsSubjectPrefix + "octo-org.octo-repo.status.failure", Payload: payload,
		DedupeKey: contracts.GitHubCIReceiptDedupeKey(delivery)}, 900, receiptSeq)
	raw.Stream = cievidence.ReceiptsStream
	return raw
}

// A receipt stored before its copy names a copy that only the copy stream of its epoch can accept. Once
// the copy intake reads a later stream, a row of an earlier stream with no accepted copy can get none,
// and main holds no receipt for a copy that its stream never accepted: the row keeps no context of the head
// from serving, so a status that a later read repairs serves before the redelivery comes. A row of the
// stream that the intake reads still does, and so does one where the intake has no position, and one of a
// later stream than the intake still reads (the receipt intake passed the replacement first; main's
// receipt of the new copy holds the context while the copy is not applied).
// A receipt of main's release, or of a copy-first listener, names its copy's own sequence (no copy_seq) and
// holds its context at any epoch, as on main.
// Mutants: a row with no accepted copy held whatever its epoch (ci/x still reads ci_copy_not_applied once
// the intake reads the replaced stream; fails); a row dropped at any other epoch than the intake's (ci/x
// serves while the intake still reads the stream before B's; fails); a row with no copy_seq dropped as one
// with no accepted copy (the comparison with 0 is unknown for it; C's row holds nothing; fails).
func TestAnIntentOfAReplacedCopyStreamHoldsNoContext(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	applyEach(t, pool, testStatus{readerSHA, "ci/x", "success", 900, stamp(5), botA}.delivery(t, 2))
	if r := applyCommitted(t, pool, NewRegistry(), statusReceiptRaw(t, "status-b", testEpoch, 5, 1, stamp(40), 102, false))[0]; r.Refused != "" || r.Parked != "" {
		t.Fatalf("apply B's first receipt: %+v", r)
	}
	notApplied := func() bool {
		t.Helper()
		gap, ok := readHead(t, pool, testRepo, readerSHA).Touched("ci/x")
		return ok && gap.Reason == GapCICopyNotApplied
	}
	position := func(epoch int64) {
		t.Helper()
		if _, err := pool.Exec(ctx, `delete from ci_event_positions where durable = $1 and worker = 0`, copyPositionKey(cievidence.CopiesStream)); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at)
			values ($1, 0, $2, 1, now(), now())`, copyPositionKey(cievidence.CopiesStream), epoch); err != nil {
			t.Fatal(err)
		}
	}
	if !notApplied() {
		t.Fatalf("control: with no copy intake position, ci/x with B's unanswered first receipt does not read %s", GapCICopyNotApplied)
	}
	position(testEpoch)
	if !notApplied() {
		t.Fatalf("control: while the copy intake reads B's stream, ci/x with B's unanswered first receipt does not read %s", GapCICopyNotApplied)
	}
	position(testEpoch - 1)
	if !notApplied() {
		t.Errorf("while the copy intake still reads the stream before B's, ci/x with B's unanswered first receipt does not read %s", GapCICopyNotApplied)
	}
	position(testEpoch + 1)
	if notApplied() {
		t.Errorf("once the copy intake reads a replaced stream, ci/x reads %s for a first receipt whose copy no stream can accept now", GapCICopyNotApplied)
	}
	var rows int
	if err := pool.QueryRow(ctx, `select count(*) from ci_receipt_debts where delivery_guid = 'status-b' and copy_seq = 0`).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("B's first receipt is stored %d times (%v), want its row kept", rows, err)
	}
	if _, err := pool.Exec(ctx, `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid,
		stream_epoch, raw_seq, received_at, raw_stream) values ('octo-org/octo-repo', 1, $1, 'status', 0, 'ci/x', 0, 'status-c', $2, 6, now(), $3)`,
		readerSHA, testEpoch, cievidence.CopiesStream); err != nil {
		t.Fatal(err)
	}
	if !notApplied() {
		t.Errorf("once the copy intake reads a replaced stream, ci/x does not read %s for C's receipt, which names its copy's own sequence, as main's receipt does", GapCICopyNotApplied)
	}
}

// On a receipt stream that carries no later receipt (no receipt intake position here), a status receipt stored
// before its copy, whose copy the broker never accepts (copy_seq 0), holds its context as main's one receipt
// at the same position of the receipt stream holds it, at any age, until its row goes: the view reads no
// clock, and the prune deletes the row 72 hours (contracts.GitHubCIReceiptTTL) after it was stored and marks
// its head owed in the same commit (delivery.PruneAppliedDeliveries, tested there). Then it holds nothing, as
// main, which stores no receipt for that copy, holds nothing. A receipt of the copy that a redelivery gets
// accepted later names that copy, and its row holds its context as main's receipt does, at any age.
// Control: with the row gone, ci/x serves (the reader sees the hold end).
// Mutants: the view ends the hold by the row's age (ci/x serves past the 72 hours while the row stands, so a
// head's hold ends with no commit that marks it; fails); a receipt of an accepted copy holds nothing once old
// (fails).
func TestAReceiptWhoseCopyIsNeverAcceptedHoldsItsContextUntilItsRowGoes(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	applyEach(t, pool, testStatus{readerSHA, "ci/x", "success", 900, stamp(5), botA}.delivery(t, 2))
	if r := applyCommitted(t, pool, NewRegistry(), statusReceiptRaw(t, "status-b", testEpoch, 5, 1, stamp(40), 102, false))[0]; r.Refused != "" || r.Parked != "" {
		t.Fatalf("apply B's first receipt: %+v", r)
	}
	notApplied := func() bool {
		t.Helper()
		gap, ok := readHead(t, pool, testRepo, readerSHA).Touched("ci/x")
		return ok && gap.Reason == GapCICopyNotApplied
	}
	age := func(by time.Duration) {
		t.Helper()
		if _, err := pool.Exec(ctx, `update ci_receipt_debts set received_at = $1 where delivery_guid = 'status-b'`, time.Now().Add(-by)); err != nil {
			t.Fatal(err)
		}
	}
	if !notApplied() {
		t.Errorf("with B's first receipt just published, ci/x does not read %s; want it held, as main's receipt at that position holds it", GapCICopyNotApplied)
	}
	age(contracts.GitHubCIReceiptTTL + time.Minute)
	if !notApplied() {
		t.Errorf("a minute after B's first receipt is 72 hours old, with its row still stored, ci/x does not read %s; want it held until the prune removes the row and marks its head", GapCICopyNotApplied)
	}
	if _, err := pool.Exec(ctx, `delete from ci_receipt_debts where delivery_guid = 'status-b'`); err != nil {
		t.Fatal(err)
	}
	if notApplied() {
		t.Errorf("control: with B's row gone, ci/x reads %s; want it served, as main, which stores no receipt for a copy the broker never accepted, serves it", GapCICopyNotApplied)
	}
	if r := applyCommitted(t, pool, NewRegistry(), statusReceiptRaw(t, "status-b", testEpoch, 7, 2, stamp(40), 102, true))[0]; r.Refused != "" || r.Parked != "" {
		t.Fatalf("apply B's accepted receipt: %+v", r)
	}
	age(contracts.GitHubCIReceiptTTL + time.Minute)
	if !notApplied() {
		t.Errorf("once B's receipt names the copy that a redelivery got accepted, ci/x does not read %s; want it held until the copy applies, as main's receipt holds it", GapCICopyNotApplied)
	}
}

// A status receipt stored before its copy, whose copy the broker never accepts, holds its context until the
// receipt intake has applied a receipt published more than a minute after it. The listener publishes the
// receipt of an accepted copy within 10 seconds of its first receipt (internal/webhook/github.go:92, 97,
// 263), so once a receipt published later is applied, a copy that the broker accepted has its receipt applied
// too, and a row with no accepted copy then has none: main stores no receipt for it and holds nothing. During
// a copies-stream outage, receipts of other deliveries and the redelivery sweep's retries keep arriving, so a
// held head holds about a minute. A receipt that names the accepted copy holds the context whatever the
// intake applied, as main's receipt does.
// Mutants: the hold ignores the receipt intake (ci/x still reads ci_copy_not_applied once a receipt 61 seconds
// later is applied; fails); the hold ends at any later receipt (ci/x serves once a receipt 59 seconds later
// is applied; fails); the intake's progress also ends a receipt that names its accepted copy (ci/x serves
// after B's accepted receipt; fails).
func TestAReceiptWhoseCopyIsNeverAcceptedHoldsItsContextUntilAReceiptAMinuteLaterIsApplied(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	applyEach(t, pool, testStatus{readerSHA, "ci/x", "success", 900, stamp(5), botA}.delivery(t, 2))
	if r := applyCommitted(t, pool, NewRegistry(), statusReceiptRaw(t, "status-b", testEpoch, 5, 1, stamp(40), 102, false))[0]; r.Refused != "" || r.Parked != "" {
		t.Fatalf("apply B's first receipt: %+v", r)
	}
	notApplied := func() bool {
		t.Helper()
		gap, ok := readHead(t, pool, testRepo, readerSHA).Touched("ci/x")
		return ok && gap.Reason == GapCICopyNotApplied
	}
	receiptsApplied(t, pool, "status-b", 0)
	if !notApplied() {
		t.Errorf("with the receipt intake at B's first receipt, ci/x does not read %s; want it held, as main's receipt at that position holds it", GapCICopyNotApplied)
	}
	receiptsApplied(t, pool, "status-b", 59*time.Second)
	if !notApplied() {
		t.Errorf("once the intake applied a receipt published 59 seconds after B's first, ci/x does not read %s; want it held, as B's receipt of an accepted copy can still come", GapCICopyNotApplied)
	}
	receiptsApplied(t, pool, "status-b", 61*time.Second)
	if notApplied() {
		t.Errorf("once the intake applied a receipt published 61 seconds after B's first, ci/x reads %s; want it served, as main, which stores no receipt for a copy the broker never accepted, serves it", GapCICopyNotApplied)
	}
	if r := applyCommitted(t, pool, NewRegistry(), statusReceiptRaw(t, "status-b", testEpoch, 7, 2, stamp(40), 102, true))[0]; r.Refused != "" || r.Parked != "" {
		t.Fatalf("apply B's accepted receipt: %+v", r)
	}
	receiptsApplied(t, pool, "status-b", time.Hour)
	if !notApplied() {
		t.Errorf("once B's receipt names its accepted copy, ci/x does not read %s with the intake an hour on; want it held until the copy applies, as main's receipt holds it", GapCICopyNotApplied)
	}
}

// The intake can apply a later receipt before B's receipt of its accepted copy: the receipt of the accepted
// copy was handed back and is delivered again. Main's one receipt, which takes the position of B's first, is
// applied and holds ci/x; this release's first receipt holds nothing once the later receipt is applied, so
// ci/x serves until the intake applies B's receipt of the accepted copy, which then holds it as main's does,
// and both serve once the copy is applied. That moment is a failure path of the named limit: it lasts from the
// later receipt until the handed-back receipt is applied.
// Mutant: the hold ignores the receipt intake (ci/x stays held while the receipt is handed back; fails).
func TestAReceiptOfTheAcceptedCopyHandedBackHoldsItsContextOnceApplied(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	applyEach(t, pool, testStatus{readerSHA, "ci/x", "success", 900, stamp(5), botA}.delivery(t, 2))
	if r := applyCommitted(t, pool, NewRegistry(), statusReceiptRaw(t, "delivery-7", testEpoch, 5, 1, stamp(40), 102, false))[0]; r.Refused != "" || r.Parked != "" {
		t.Fatalf("apply B's first receipt: %+v", r)
	}
	notApplied := func() bool {
		t.Helper()
		gap, ok := readHead(t, pool, testRepo, readerSHA).Touched("ci/x")
		return ok && gap.Reason == GapCICopyNotApplied
	}
	if !notApplied() {
		t.Fatalf("control: B's first receipt does not hold ci/x")
	}
	receiptsApplied(t, pool, "delivery-7", 2*time.Minute)
	if notApplied() {
		t.Errorf("while B's receipt of the accepted copy is handed back and a receipt 2 minutes later is applied, ci/x reads %s; want it served (the named failure path)", GapCICopyNotApplied)
	}
	if r := applyCommitted(t, pool, NewRegistry(), statusReceiptRaw(t, "delivery-7", testEpoch, 7, 2, stamp(40), 102, true))[0]; r.Refused != "" || r.Parked != "" {
		t.Fatalf("apply B's handed-back receipt of the accepted copy: %+v", r)
	}
	if !notApplied() {
		t.Errorf("once the intake applies B's handed-back receipt of the accepted copy, ci/x does not read %s; want it held, as main's receipt holds it", GapCICopyNotApplied)
	}
	applyEach(t, pool, testStatus{readerSHA, "ci/x", "failure", 102, stamp(40), botA}.delivery(t, 7))
	if _, err := pool.Exec(ctx, `insert into applied_deliveries (delivery_id, effect) values ('delivery-7', $1)`, statusEffect); err != nil {
		t.Fatal(err)
	}
	if notApplied() {
		t.Errorf("once B's copy is applied, ci/x reads %s; want it served", GapCICopyNotApplied)
	}
}

// Where the broker accepts the copy, this release's receipts and main's one receipt hold the same context at
// each position of the receipt stream, and the context serves when the copy is applied on both: B's first
// receipt at position 1 holds ci/x as main's receipt of the accepted copy does there; B's receipt of the
// accepted copy at position 2 holds it, also once 72 hours pass and the receipt intake applies later receipts
// with the copy not applied, as main's receipt does; and both serve B once the copy is applied. The intake's
// progress ends only a receipt whose copy the broker never accepted, and the view reads no age.
// Mutants: the row's age ends a receipt that names its accepted copy (this release serves ci/x while main
// holds it; fails); the intake's progress also ends it (the same; fails).
func TestAnAcceptedCopyHoldsItsContextExactlyWhereMainsReceiptDoes(t *testing.T) {
	t.Parallel()
	for _, build := range []string{"receipt first", "main"} {
		t.Run(build, func(t *testing.T) {
			t.Parallel()
			pool, ctx := testPool(t)
			applyEach(t, pool, testStatus{readerSHA, "ci/x", "success", 900, stamp(5), botA}.delivery(t, 2))
			held := func(step string, want bool) {
				t.Helper()
				gap, ok := readHead(t, pool, testRepo, readerSHA).Touched("ci/x")
				if got := ok && gap.Reason == GapCICopyNotApplied; got != want {
					t.Errorf("%s: ci/x reads %s %t, want %t", step, GapCICopyNotApplied, got, want)
				}
			}
			apply := func(raw Raw) {
				t.Helper()
				if r := applyCommitted(t, pool, NewRegistry(), raw)[0]; r.Refused != "" || r.Parked != "" {
					t.Fatalf("apply the receipt: %+v", r)
				}
			}
			held("before any receipt of B", false)
			if build == "main" {
				apply(copyFirstStatusReceiptRaw(t, "delivery-7", testEpoch, 7, 1, stamp(40), 102))
			} else {
				apply(statusReceiptRaw(t, "delivery-7", testEpoch, 5, 1, stamp(40), 102, false))
			}
			held("at receipt position 1", true)
			if build != "main" {
				apply(statusReceiptRaw(t, "delivery-7", testEpoch, 7, 2, stamp(40), 102, true))
			}
			held("at receipt position 2", true)
			if _, err := pool.Exec(ctx, `update ci_receipt_debts set received_at = $1 where delivery_guid = 'delivery-7'`,
				time.Now().Add(-contracts.GitHubCIReceiptTTL-time.Hour)); err != nil {
				t.Fatal(err)
			}
			held("72 hours on, with the copy not applied", true)
			receiptsApplied(t, pool, "delivery-7", contracts.GitHubCIReceiptTTL+2*time.Hour)
			held("with the receipt intake past later receipts and the copy not applied", true)
			applyEach(t, pool, testStatus{readerSHA, "ci/x", "failure", 102, stamp(40), botA}.delivery(t, 7))
			if _, err := pool.Exec(ctx, `insert into applied_deliveries (delivery_id, effect) values ('delivery-7', $1)`, statusEffect); err != nil {
				t.Fatal(err)
			}
			held("once the copy is applied", false)
		})
	}
}

// A row of a delivery in a replaced copy stream refuses no receipt of that delivery in the new stream, also
// where a need-11 answer reached the row's copy: the redelivery's receipt is stored in the new stream as main
// stores it. The new row takes no answer of the old stream, but the old row's answer proves the status version
// the receipt names, so the row is stored already marked settled (delivery_settled_at), which outlives the old
// row, and the new copy is not owed, where main owes it and reads the object again. A row that named no status version, answered with a status older than
// the one the redelivery names, settles nothing, and that redelivery is owed as main's is.
// Mutants: a guard on a row answered through its copy (the redelivery of copied adds no row; fails); a guard
// on any answered row (neither redelivery adds a row; fails); the new row stored without the mark (never-copied
// reads unmarked; fails); a settlement whatever the answer's status version (older-answer reads settled; fails).
func TestAReceiptInAReplacedStreamIsStoredAsMainStoresIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	versioned := stamp(10)
	for _, row := range []struct {
		delivery string
		copySeq  int64
		version  *time.Time
		answered time.Time
	}{{"never-copied", 0, &versioned, stamp(30)}, {"copied", 4, &versioned, stamp(30)}, {"older-answer", 4, nil, stamp(5)}} {
		if _, err := pool.Exec(ctx, `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt,
				delivery_guid, stream_epoch, raw_seq, received_at, receipt_seq, raw_stream, copy_seq, status_created_at, status_id,
				claimed_through, answered_through, answered_status_created_at)
			values ('octo-org/octo-repo', 1, $1, 'status', 0, 'ci/x', 0, $2, 700, 4, now(), 1, $3, $4, $5::timestamptz,
				case when $5::timestamptz is not null then 101 end, 10, 10, $6)`,
			readerSHA, row.delivery, cievidence.CopiesStream, row.copySeq, row.version, row.answered); err != nil {
			t.Fatal(err)
		}
	}
	seq := uint64(0)
	for _, delivery := range []string{"never-copied", "copied", "older-answer"} {
		for _, accepted := range []bool{false, true} {
			seq++
			raw := statusReceiptRaw(t, delivery, 701, 2, seq, stamp(10), 101, accepted)
			if r := applyCommitted(t, pool, NewRegistry(), raw)[0]; r.Refused != "" || r.Parked != "" {
				t.Fatalf("apply the receipt of %s at epoch 701: %+v", delivery, r)
			}
		}
	}
	for delivery, wantOwed := range map[string]bool{"never-copied": false, "copied": false, "older-answer": true} {
		var rows int
		var owed, marked bool
		if err := pool.QueryRow(ctx, `select count(*), coalesce(bool_or(exists (select from ci_receipt_uncovered u
				where u.delivery_guid = d.delivery_guid and u.stream_epoch = d.stream_epoch)), false),
				coalesce(bool_or(d.delivery_settled_at is not null), false)
			from ci_receipt_debts d where d.delivery_guid = $1 and d.stream_epoch = 701`, delivery).Scan(&rows, &owed, &marked); err != nil {
			t.Fatal(err)
		}
		if rows != 1 || owed != wantOwed || marked == wantOwed {
			t.Errorf("the redelivery of %s in the replaced copy stream has %d rows, owed %t, marked %t; want one row, owed %t, marked %t",
				delivery, rows, owed, marked, wantOwed, !wantOwed)
		}
	}
}
