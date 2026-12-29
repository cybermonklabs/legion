//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// keyAccount/keyRepo is the one repository of the key rig: its check runs 70000 and on, and the
// commit statuses at readerSHA, which the App installation keyInstallation reads.
const (
	keyAccount      = "acme"
	keyRepo         = keyAccount + "/app"
	keyInstallation = int64(101)
	// keyPass is the deadline of a pass the rig runs, the delivery reconcile's interval.
	keyPass = 5 * time.Minute
)

type keySetup struct {
	// objects is how many check runs the rig's one lost range names: receipt-N, of copy N, names
	// check run 70000+N-1.
	objects int
	// cuts splits the rig's one lost range after each of these sequences.
	cuts []int
	// store, where set, is the rig's database in place of a fresh one at this tree's last migration.
	store *store.Store
}

// keyRig is a CI repair whose copies 1 to objects of the copy stream were purged unread, with one
// receipt row for each and one proved range holding them all. The copy stream then holds one more
// copy past the range, so the range's copies are proved applied or lost, and a read's boundary is
// that copy's sequence or higher. Its GitHub answers the check runs and the commit statuses of
// keyRepo; its CI intake (intake) applies the answers the repair stores, as the delivery intake does,
// through ApplyBatch.
type keyRig struct {
	t      *testing.T
	epoch  int64
	pool   *store.Pool
	client *bus.Client
	js     natsgo.JetStreamContext
	github *keyGitHub
	step   *RepairStep
	// applied is the last notification stream sequence the rig's intake applied.
	applied uint64
	// receiptSeq is the last receipts stream sequence a receipt the rig applied took.
	receiptSeq uint64
	// crafted is how many answers the rig built by hand (keyAnswer).
	crafted uint64
}

func newKeyRig(t *testing.T, objects int) *keyRig {
	t.Helper()
	return newKeyRigWith(t, keySetup{objects: objects})
}

func newKeyRigWith(t *testing.T, setup keySetup) *keyRig {
	t.Helper()
	ctx := t.Context()
	database := setup.store
	if database == nil {
		database = storetest.Open(t)
	}
	rig := &keyRig{t: t, pool: database.Pool}
	_, url := testnats.Start(t)
	rig.client = bustest.Client(t, url, bustest.Answered(t, bus.WithEnvironment(testnats.SeedOnly("")))...)
	js, err := rig.client.Connection().JetStream()
	if err != nil {
		t.Fatal(err)
	}
	rig.js = js
	if err := bustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatal(err)
	}
	cfg := bus.StreamConfig()
	cfg.Replicas, cfg.MaxBytes = 1, 256<<20
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddConsumer(cievidence.ReceiptsStream, &natsgo.ConsumerConfig{
		Durable: cievidence.ReceiptsDurable, FilterSubject: cievidence.ReceiptsSubjects, AckPolicy: natsgo.AckExplicitPolicy,
	}); err != nil {
		t.Fatal(err)
	}
	// One receipt the receipts durable took and acknowledged, so the receipts stream's first
	// sequence is 1 and the durable's floor covers its tail (readReceiptCoverage).
	if _, err := js.Publish(cievidence.ReceiptsSubjectPrefix+keyAccount+".app.check_run.completed", []byte("receipt")); err != nil {
		t.Fatal(err)
	}
	sub, err := js.PullSubscribe(cievidence.ReceiptsSubjects, cievidence.ReceiptsDurable, natsgo.Bind(cievidence.ReceiptsStream, cievidence.ReceiptsDurable))
	if err != nil {
		t.Fatal(err)
	}
	taken, err := sub.Fetch(1, natsgo.Context(ctx))
	if err != nil || len(taken) != 1 {
		t.Fatalf("take the rig's first receipt: %d, %v", len(taken), err)
	}
	if err := taken[0].AckSync(); err != nil {
		t.Fatal(err)
	}
	receipts, err := rig.client.CIStreamInfo(ctx, cievidence.ReceiptsStream)
	if err != nil {
		t.Fatal(err)
	}
	total := setup.objects
	copyTopic := cievidence.CopiesSubjectPrefix + keyAccount + ".app.check_run.completed"
	rig.copies(total + 1)
	if err := js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: uint64(total + 1)}); err != nil {
		t.Fatal(err)
	}
	copies, err := rig.client.CIStreamInfo(ctx, cievidence.CopiesStream)
	if err != nil || copies.FirstSeq != uint64(total+1) || copies.LastSeq != uint64(total+1) {
		t.Fatalf("the copy stream after the purge: %+v, %v; want sequence %d alone", copies, err, total+1)
	}
	rig.epoch = copies.Epoch
	consumer, err := rig.client.CIConsumerInfoOn(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil {
		t.Fatal(err)
	}
	ids, seqs := make([]int64, total), make([]int64, total)
	for i := range total {
		ids[i], seqs[i] = int64(70000+i), int64(i+1)
	}
	if _, err := rig.pool.Exec(ctx, `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context,
		attempt, delivery_guid, stream_epoch, raw_seq, received_at, receipt_seq, raw_stream)
		select $1, 1, $2, $3, t.id, '', 0, 'receipt-' || t.seq, $4, t.seq, now(), t.seq, $5
		from unnest($6::bigint[], $7::bigint[]) as t(id, seq)`,
		keyRepo, readerSHA, contracts.GithubCheckRun, copies.Epoch, cievidence.CopiesStream, ids, seqs); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,
			last_applied_published_at,last_commit_at,consumer_created,ledger_from)
		values ($1,0,$2,0,now(),now(),0,null), ($3,0,$4,$5,now(),now(),$6,0)`,
		bus.DispatchCICopiesPosition, copies.Epoch, cievidence.ReceiptsDurable, receipts.Epoch, int64(receipts.LastSeq), consumer.Created); err != nil {
		t.Fatal(err)
	}
	var unknown string
	if err := pgx.BeginFunc(ctx, rig.pool, func(tx pgx.Tx) error {
		unknown, err = CaptureCILoss(ctx, tx, bus.DispatchCIDurable, copies.Epoch, 0, receipts.Now, copies)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var waiting int
	if err := rig.pool.QueryRow(ctx, `select count(*) from ci_loss_recovery where phase = 'waiting' and first_seq = 1 and last_seq = $1`,
		total).Scan(&waiting); err != nil || unknown != "" || waiting != 1 {
		t.Fatalf("the rig's loss of copies 1 to %d: %d waiting ranges, unknown %q, %v; want one proved range", total, waiting, unknown, err)
	}
	for _, cut := range setup.cuts {
		if _, err := rig.pool.Exec(ctx, `with last as (update ci_loss_recovery set last_seq = $1 where last_seq = $2 returning *)
			insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase)
			select stream_epoch, $1 + 1, $2, retained_through, earliest_at, observed_at, phase from last`, cut, total); err != nil {
			t.Fatal(err)
		}
	}
	// The copy past the range: the range's copies left the stream below its first sequence.
	if _, err := js.Publish(copyTopic, []byte("copy")); err != nil {
		t.Fatal(err)
	}
	if err := js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: uint64(total + 2)}); err != nil {
		t.Fatal(err)
	}
	rig.github = &keyGitHub{t: t, objects: map[string]int{}, dropped: map[string]bool{}, mismatched: map[string]bool{},
		status: map[string]int{}, graph: map[string]string{}}
	base := githubtest.Server(t, githubtest.Spec{Handle: rig.github.serve})
	_, key := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.cievents", PEM: key}, base,
		githubapp.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t)))
	if err != nil {
		t.Fatal(err)
	}
	rig.step = NewRepairStep(rig.pool, &lanerepair.Publisher{Bus: rig.client, GitHub: client, Readers: Readers(),
		RawStream: cievidence.CopiesStream}, nil)
	rig.step.Rereads = RepairRereads(metrics.New())
	if _, err := client.RepositoryToken(ctx, keyAccount, "app"); err != nil {
		t.Fatalf("mint %s's token: %v", keyRepo, err)
	}
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	rig.applied = info.State.LastSeq
	return rig
}

// pass runs one repair pass of step, the rig's own where step is nil.
func (rig *keyRig) pass(step *RepairStep) {
	rig.t.Helper()
	if step == nil {
		step = rig.step
	}
	step.Run(rig.t.Context(), time.Now().Add(keyPass))
}

// keyGitHub is the GitHub of the key rig: the App is installed on keyAccount, installation
// keyInstallation. It answers the check runs of keyRepo and the commit statuses at readerSHA.
type keyGitHub struct {
	t  *testing.T
	mu sync.Mutex
	// objects counts the requests for an object GitHub answered, cut off answers included, by check
	// run id or "status:<context>" for a GraphQL read and "statuses" for a REST list read.
	objects map[string]int
	// drops counts the answers GitHub cut off.
	drops int
	// dropped names check runs whose answer GitHub cuts off before the body ends.
	dropped map[string]bool
	// mismatched names check runs GitHub answers with 200 and another check run's body.
	mismatched map[string]bool
	// status names check runs GitHub answers with this HTTP status and a message.
	status map[string]int
	// padded names check runs GitHub answers with a details_url this many bytes long.
	padded map[string]int
	// rest is the REST status list at readerSHA; graph the GraphQL answer by context, a context
	// GitHub holds no status of where absent.
	rest  []map[string]any
	graph map[string]string
}

func (g *keyGitHub) serve(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/repos/"+keyRepo+"/installation":
		fmt.Fprintf(w, `{"id":%d,"app_slug":"cievents","permissions":{"checks":"read","statuses":"read","metadata":"read"}}`, keyInstallation)
	case r.Method == http.MethodPost && r.URL.Path == fmt.Sprintf("/app/installations/%d/access_tokens", keyInstallation):
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_key","expires_at":%q,"permissions":{"checks":"read","statuses":"read","metadata":"read"}}`,
			time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	case r.Method == http.MethodGet && len(parts) == 5 && parts[0] == "repos" && parts[1] == keyAccount && parts[2] == "app" &&
		parts[3] == "check-runs":
		id := parts[4]
		g.mu.Lock()
		g.objects[id]++
		if g.dropped[id] {
			g.drops++
			g.mu.Unlock()
			w.Header().Set("Content-Length", "1000")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":`))
			return
		}
		answerID, status, pad := id, g.status[id], g.padded[id]
		if g.mismatched[id] {
			answerID = "1" + id
		}
		g.mu.Unlock()
		if status != 0 {
			http.Error(w, `{"message":"GitHub said so"}`, status)
			return
		}
		fmt.Fprintf(w, `{"id":%s,"name":"build","head_sha":%q,"status":"completed","conclusion":"success",`+
			`"details_url":"https://example.invalid/%s",`+
			`"app":{"id":15368,"slug":"github-actions"},"check_suite":{"id":900}}`, answerID, readerSHA, strings.Repeat("x", pad))
	case r.Method == http.MethodGet && r.URL.Path == "/repos/"+keyRepo+"/commits/"+readerSHA+"/statuses":
		g.mu.Lock()
		g.objects["statuses"]++
		body, err := json.Marshal(g.rest)
		if err != nil || g.rest == nil {
			body = []byte("[]")
		}
		g.mu.Unlock()
		_, _ = w.Write(body)
	case r.Method == http.MethodPost && r.URL.Path == "/graphql":
		var query struct {
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
			g.t.Errorf("decode the GraphQL query: %v", err)
		}
		context := fmt.Sprint(query.Variables["context"])
		g.mu.Lock()
		g.objects["status:"+context]++
		answer, held := g.graph[context]
		g.mu.Unlock()
		if !held {
			answer = `{"data":{"repository":{"object":{"status":{"context":null}}}}}`
		}
		fmt.Fprint(w, answer)
	default:
		g.t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.Path)
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}
}

// reads is how many requests for the object GitHub answered, cut off answers included: a check run
// id, "statuses" for the REST status list, or "status:<context>" for a GraphQL read.
func (rig *keyRig) reads(object string) int {
	rig.github.mu.Lock()
	defer rig.github.mu.Unlock()
	return rig.github.objects[object]
}

func (rig *keyRig) drops() int {
	rig.github.mu.Lock()
	defer rig.github.mu.Unlock()
	return rig.github.drops
}

// drop makes GitHub cut off, or no longer cut off, the answers to reads of check run id.
func (rig *keyRig) drop(id string, cut bool) {
	rig.github.mu.Lock()
	defer rig.github.mu.Unlock()
	rig.github.dropped[id] = cut
}

// answerWith makes GitHub answer reads of check run id with HTTP status, or, at 0, with the run.
func (rig *keyRig) answerWith(id string, status int) {
	rig.github.mu.Lock()
	defer rig.github.mu.Unlock()
	rig.github.status[id] = status
}

// mismatch makes GitHub answer reads of check run id with another run's body, or no longer.
func (rig *keyRig) mismatch(id string, other bool) {
	rig.github.mu.Lock()
	defer rig.github.mu.Unlock()
	rig.github.mismatched[id] = other
}

// statuses sets GitHub's REST status list at readerSHA and its GraphQL answers by context.
func (rig *keyRig) statuses(rest []map[string]any, graph map[string]string) {
	rig.github.mu.Lock()
	defer rig.github.mu.Unlock()
	rig.github.rest, rig.github.graph = rest, graph
	if rig.github.graph == nil {
		rig.github.graph = map[string]string{}
	}
}

// keyCheckRunHandler applies a check run message as one that changes no stored check run: the key
// rig's tests are of the receipt repair, which the intake runs after a message's handlers.
func keyCheckRunHandler() Handler {
	return Handler{Kind: contracts.GithubCheckRun, Effect: checkRunEffect, Version: 2,
		Apply: func(_ context.Context, _ pgx.Tx, msg Message) (Applied, error) {
			if msg.Repair != nil {
				return Applied{Repo: strings.ToLower(msg.Repair.Repo), SHA: msg.Repair.HeadSHA}, nil
			}
			return Applied{Repo: keyRepo, SHA: readerSHA}, nil
		}}
}

func keyRegistry() *Registry { return NewRegistry(keyCheckRunHandler(), StatusHandler()) }

// stored is each message the notification stream stored after the last one the rig's intake took,
// as the CI intake reads it.
func (rig *keyRig) stored() []Raw {
	rig.t.Helper()
	var raws []Raw
	for seq := rig.applied + 1; ; seq++ {
		msg, err := rig.js.GetMsg(bus.Stream, seq)
		if err != nil {
			return raws
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			rig.t.Fatalf("stored message %d is no envelope: %v", seq, err)
		}
		raw := envelopeRaw(rig.t, envelope, rig.epoch+100, seq)
		raw.Stream = bus.Stream
		raws = append(raws, raw)
	}
}

// storedAnswers is how many repair answers the notification stream holds past the rig intake's.
func (rig *keyRig) storedAnswers() int {
	rig.t.Helper()
	return len(rig.stored())
}

// intake applies, in one batch (ApplyBatch), every answer the repair stored that the rig's intake
// has not applied, and answers their results.
func (rig *keyRig) intake() []Result {
	rig.t.Helper()
	raws := rig.stored()
	if len(raws) == 0 {
		return nil
	}
	results := applyCommitted(rig.t, rig.pool, keyRegistry(), raws...)
	for i, r := range results {
		if r.Refused != "" || r.Parked != "" {
			rig.t.Fatalf("the intake refused or parked answer %d: %+v", i, r)
		}
	}
	rig.applied = raws[len(raws)-1].StreamSeq
	return results
}

// intakeAlone applies each answer the repair stored as the intake does a message it applies alone
// (ApplyAlone), each in a transaction of its own.
func (rig *keyRig) intakeAlone() []Result {
	rig.t.Helper()
	ctx := rig.t.Context()
	var results []Result
	for _, raw := range rig.stored() {
		var result Result
		if err := pgx.BeginFunc(ctx, rig.pool, func(tx pgx.Tx) error {
			var err error
			result, err = ApplyAlone(ctx, tx, keyRegistry(), raw)
			return err
		}); err != nil {
			rig.t.Fatalf("apply answer %d alone: %v", raw.StreamSeq, err)
		}
		results = append(results, result)
		rig.applied = raw.StreamSeq
	}
	return results
}

// skipStored leaves every stored answer unapplied for good, as an intake that lost them would.
func (rig *keyRig) skipStored() {
	rig.t.Helper()
	if raws := rig.stored(); len(raws) != 0 {
		rig.applied = raws[len(raws)-1].StreamSeq
	}
}

// receiptRaw is the receipt the listener stores for delivery guid, whose copy took raw in the rig's
// copy stream epoch, as the receipts stream holds it.
func (rig *keyRig) receiptRaw(guid string, receipt contracts.GitHubCIReceipt) Raw {
	rig.t.Helper()
	receipt.Repository = contracts.GitHubCIReceiptRepository{FullName: keyRepo, ID: 1}
	receipt.RawStream, receipt.ReceiptFirst = cievidence.CopiesStream, true
	if receipt.RawEpoch == 0 {
		receipt.RawEpoch = rig.epoch
	}
	if receipt.HeadSHA == "" {
		receipt.HeadSHA = readerSHA
	}
	payload, err := json.Marshal(receipt)
	if err != nil {
		rig.t.Fatal(err)
	}
	rig.receiptSeq++
	raw := envelopeRaw(rig.t, contracts.Envelope{Source: "envoy", SourceEventID: guid,
		Topic:   cievidence.ReceiptsSubjectPrefix + keyAccount + ".app." + receipt.Kind + ".completed",
		Payload: string(payload), DedupeKey: contracts.GitHubCIReceiptDedupeKey(guid)}, rig.epoch+1, 100+rig.receiptSeq)
	raw.Stream = cievidence.ReceiptsStream
	return raw
}

// receive applies a receipt as the receipt intake does (ApplyBatch).
func (rig *keyRig) receive(guid string, receipt contracts.GitHubCIReceipt) {
	rig.t.Helper()
	if r := applyCommitted(rig.t, rig.pool, NewRegistry(), rig.receiptRaw(guid, receipt))[0]; r.Refused != "" || r.Parked != "" {
		rig.t.Fatalf("apply the receipt of %s: %+v", guid, r)
	}
}

// receiveRun applies a receipt of check run id at head, the copy at raw.
func (rig *keyRig) receiveRun(guid string, id int64, head string, raw int64) {
	rig.t.Helper()
	rig.receive(guid, contracts.GitHubCIReceipt{Kind: contracts.GithubCheckRun, ObjectID: uint64(id), HeadSHA: head, RawSequence: uint64(raw)})
}

// receiveStatus applies a receipt of the commit status context at readerSHA, the copy at raw, that
// names the status's version (created, id) where version is set.
func (rig *keyRig) receiveStatus(guid, context string, raw int64, created time.Time, id int64, version bool) {
	rig.t.Helper()
	receipt := contracts.GitHubCIReceipt{Kind: contracts.GithubStatusKind, Context: context, RawSequence: uint64(raw)}
	if version {
		receipt.StatusCreatedAt, receipt.StatusID = created.UTC().Format(time.RFC3339), uint64(id)
	}
	rig.receive(guid, receipt)
}

// ownDelivery records, as the CI intake records a delivery it applied, that delivery guid applied
// its effect on kind (ClaimEffect).
func (rig *keyRig) ownDelivery(guid, kind string) {
	rig.t.Helper()
	ctx := rig.t.Context()
	if err := pgx.BeginFunc(ctx, rig.pool, func(tx pgx.Tx) error {
		claimed, err := ClaimEffect(ctx, tx, guid, "ci_"+kind)
		if err == nil && !claimed {
			err = fmt.Errorf("delivery %s had applied already", guid)
		}
		return err
	}); err != nil {
		rig.t.Fatalf("apply delivery %s: %v", guid, err)
	}
}

// uncovered is how many rows of ci_receipt_uncovered name delivery guid.
func (rig *keyRig) uncovered(guid string) int {
	rig.t.Helper()
	return rig.count(`select count(*) from ci_receipt_uncovered where delivery_guid = $1`, guid)
}

// receipts is how many rows of ci_receipt_debts name delivery guid.
func (rig *keyRig) receipts(guid string) int {
	rig.t.Helper()
	return rig.count(`select count(*) from ci_receipt_debts where delivery_guid = $1`, guid)
}

// owed is how many rows of ci_receipt_owed name delivery guid.
func (rig *keyRig) owed(guid string) int {
	rig.t.Helper()
	return rig.count(`select count(*) from ci_receipt_owed where delivery_guid = $1`, guid)
}

func (rig *keyRig) count(query string, args ...any) int {
	rig.t.Helper()
	var n int
	if err := rig.pool.QueryRow(rig.t.Context(), query, args...).Scan(&n); err != nil {
		rig.t.Fatalf("%s: %v", query, err)
	}
	return n
}

func (rig *keyRig) exec(query string, args ...any) int64 {
	rig.t.Helper()
	tag, err := rig.pool.Exec(rig.t.Context(), query, args...)
	if err != nil {
		rig.t.Fatalf("%s: %v", query, err)
	}
	return tag.RowsAffected()
}

// keyClaim is the claim row of one object: its generation, its boundary (0 for none), whether its
// lease is live by the database's clock, and whether the broker stored its read's answer.
type keyClaim struct {
	gen, through int64
	live, stored bool
}

// claim is the claim row of check run id, or of the commit status context where id is 0.
func (rig *keyRig) claim(id int64, context string) keyClaim {
	rig.t.Helper()
	kind, head := contracts.GithubCheckRun, ""
	if id == 0 {
		kind, head = contracts.GithubStatusKind, readerSHA
	}
	var c keyClaim
	err := rig.pool.QueryRow(rig.t.Context(), `select claim_gen, claim_through, coalesce(claim_until > clock_timestamp(), false),
			answer_stored_at is not null
		from ci_receipt_repairs where raw_stream = $1 and stream_epoch = $2 and repo = $3 and kind = $4 and object_id = $5
			and context = $6 and attempt = 0 and head_key = $7`,
		cievidence.CopiesStream, rig.epoch, keyRepo, kind, id, context, head).Scan(&c.gen, &c.through, &c.live, &c.stored)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		rig.t.Fatalf("read the claim of %s %d %q: %v", kind, id, context, err)
	}
	return c
}

// ageClaims moves every live claim's end back by d, as d passing would.
func (rig *keyRig) ageClaims(d time.Duration) {
	rig.t.Helper()
	rig.exec(`update ci_receipt_repairs set claim_until = claim_until - $1::bigint * interval '1 microsecond'
		where claim_until is not null`, d.Microseconds())
}

// endWindow moves each range's observed loss back 73 hours, past the receipt TTL, as the window's
// end passing would.
func (rig *keyRig) endWindow() {
	rig.t.Helper()
	rig.exec(`update ci_loss_recovery set observed_at = observed_at - interval '73 hours'`)
}

// rangeID is the id of the range that holds copy seq.
func (rig *keyRig) rangeID(seq int64) int64 {
	rig.t.Helper()
	var id int64
	if err := rig.pool.QueryRow(rig.t.Context(), `select id from ci_loss_recovery where first_seq <= $1 and last_seq >= $1`, seq).Scan(&id); err != nil {
		rig.t.Fatalf("find the range of copy %d: %v", seq, err)
	}
	return id
}

// phase is the stored phase of range id.
func (rig *keyRig) phase(id int64) string {
	rig.t.Helper()
	var phase string
	if err := rig.pool.QueryRow(rig.t.Context(), `select phase from ci_loss_recovery where id = $1`, id).Scan(&phase); err != nil {
		rig.t.Fatal(err)
	}
	return phase
}

// finished is the derived finish of range id (rangeFinished), as the pass reads it.
func (rig *keyRig) finished(id int64) bool {
	rig.t.Helper()
	var finished bool
	if err := rig.pool.QueryRow(rig.t.Context(), rangeFinished, id, cievidence.CopiesStream, int64(1),
		contracts.GitHubCIReceiptTTL).Scan(&finished); err != nil {
		rig.t.Fatalf("read whether range %d finished: %v", id, err)
	}
	return finished
}

// copies stores n more copies on the copy stream, so the next read's boundary is n higher.
func (rig *keyRig) copies(n int) {
	rig.t.Helper()
	for range n {
		if _, err := rig.js.Publish(cievidence.CopiesSubjectPrefix+keyAccount+".app.check_run.completed", []byte("copy")); err != nil {
			rig.t.Fatalf("store a copy: %v", err)
		}
	}
}

// boundary is the copy stream's last sequence, a read's boundary now.
func (rig *keyRig) boundary() int64 {
	rig.t.Helper()
	info, err := rig.client.CIStreamInfo(rig.t.Context(), cievidence.CopiesStream)
	if err != nil {
		rig.t.Fatal(err)
	}
	return int64(info.LastSeq)
}

// rereads is the count the repair keeps of reads after a lapsed claim, by reason
// (envoy_dispatch_ci_repair_rereads_total).
func (rig *keyRig) rereads(reason string) int64 {
	rig.t.Helper()
	for _, sample := range rig.step.Rereads.Samples() {
		if slices.Contains(sample.Labels, [2]string{"reason", reason}) {
			return sample.Value
		}
	}
	return 0
}

// hooked is a repair step on a pool of its own, as another Dispatch process runs it. Before each
// statement of the step whose SQL holds fragment, in or out of a transaction, at runs with the
// statement's backend process id (0 outside a transaction).
func (rig *keyRig) hooked(fragment string, at func(ctx context.Context, pid uint32)) *RepairStep {
	rig.t.Helper()
	step := NewRepairStep(hookedPool(rig.t, rig.pool, fragment, at), rig.step.Publisher, nil)
	step.ClaimLease, step.Rereads = rig.step.ClaimLease, rig.step.Rereads
	return step
}

// hookedPool opens a second pool on pool's database whose statements holding fragment first run at.
func hookedPool(t *testing.T, pool *store.Pool, fragment string, at func(ctx context.Context, pid uint32)) *store.Pool {
	t.Helper()
	inner, err := pgxpool.NewWithConfig(t.Context(), pool.Config())
	if err != nil {
		t.Fatal(err)
	}
	hooked := store.NewPool(inner, func(c store.Conn) store.Conn { return hookConn{Conn: c, fragment: fragment, at: at} })
	t.Cleanup(hooked.Close)
	return hooked
}

// hookedAfterQuery opens a second pool on pool's database that runs at once a query whose SQL is
// query has come back with no row.
func hookedAfterQuery(t *testing.T, pool *store.Pool, query string, at func(ctx context.Context, pid uint32)) *store.Pool {
	t.Helper()
	inner, err := pgxpool.NewWithConfig(t.Context(), pool.Config())
	if err != nil {
		t.Fatal(err)
	}
	hooked := store.NewPool(inner, func(c store.Conn) store.Conn {
		return hookConn{Conn: c, fragment: query, at: at, afterEmpty: true}
	})
	t.Cleanup(hooked.Close)
	return hooked
}

// hookConn runs at before each statement whose SQL holds fragment, on the pool or in a transaction
// the pool begins; where afterEmpty is set, it runs at instead once a query whose SQL is fragment
// has come back with no row.
type hookConn struct {
	store.Conn
	fragment   string
	at         func(ctx context.Context, pid uint32)
	afterEmpty bool
}

// rows is the query's rows, which run at once they end with no row where the query is the hooked
// one and afterEmpty is set.
func (c hookConn) rows(ctx context.Context, sql string, rows pgx.Rows, err error) (pgx.Rows, error) {
	if err != nil || !c.afterEmpty || sql != c.fragment {
		return rows, err
	}
	return &emptyRows{Rows: rows, ctx: ctx, at: c.at}, nil
}

// emptyRows runs at once, when its rows end having held none.
type emptyRows struct {
	pgx.Rows
	ctx        context.Context
	at         func(ctx context.Context, pid uint32)
	seen, done bool
}

func (r *emptyRows) Next() bool {
	if r.Rows.Next() {
		r.seen = true
		return true
	}
	r.ended()
	return false
}

func (r *emptyRows) Close() {
	r.Rows.Close()
	r.ended()
}

func (r *emptyRows) ended() {
	if r.seen || r.done || r.Rows.Err() != nil {
		return
	}
	r.done = true
	r.at(r.ctx, 0)
}

func (c hookConn) fire(ctx context.Context, sql string, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) {
	if c.afterEmpty || !strings.Contains(sql, c.fragment) {
		return
	}
	var pid uint32
	if q != nil {
		_ = q.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid)
	}
	c.at(ctx, pid)
}

func (c hookConn) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.fire(ctx, sql, nil)
	rows, err := c.Conn.Query(ctx, sql, args...)
	return c.rows(ctx, sql, rows, err)
}

func (c hookConn) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.fire(ctx, sql, nil)
	return c.Conn.QueryRow(ctx, sql, args...)
}

func (c hookConn) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.fire(ctx, sql, nil)
	return c.Conn.Exec(ctx, sql, args...)
}

func (c hookConn) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := c.Conn.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return hookTx{Tx: tx, c: c}, nil
}

type hookTx struct {
	pgx.Tx
	c hookConn
}

func (t hookTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	t.c.fire(ctx, sql, t.Tx)
	rows, err := t.Tx.Query(ctx, sql, args...)
	return t.c.rows(ctx, sql, rows, err)
}

func (t hookTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	t.c.fire(ctx, sql, t.Tx)
	return t.Tx.QueryRow(ctx, sql, args...)
}

func (t hookTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	t.c.fire(ctx, sql, t.Tx)
	return t.Tx.Exec(ctx, sql, args...)
}

// backend is the process id of the session tx runs on.
func backend(t *testing.T, tx pgx.Tx) uint32 {
	t.Helper()
	var pid uint32
	if err := tx.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return pid
}

// lockWaitIn returns once backend waiter waits on a lock that backend blocker holds
// (pg_blocking_pids), and fails the test where that does not happen within the test's deadline. A
// blocker of 0 accepts any blocker.
func lockWaitIn(t *testing.T, pool *store.Pool, waiter, blocker uint32) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("backend %d waiting on a lock backend %d holds", waiter, blocker), func() ([]int32, bool) {
		var blockers []int32
		if err := pool.QueryRow(context.WithoutCancel(t.Context()), `select pg_blocking_pids($1)`, int32(waiter)).Scan(&blockers); err != nil {
			t.Errorf("read the blockers of backend %d: %v", waiter, err)
			return nil, true
		}
		return blockers, len(blockers) != 0 && (blocker == 0 || slices.Contains(blockers, int32(blocker)))
	})
}
