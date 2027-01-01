package cireconcile

import (
	"context"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

type simStorage struct {
	clock  *simClock
	by     time.Duration
	active atomic.Bool

	mu       sync.Mutex
	keys     map[string]contracts.CIHead
	heads    map[time.Time]contracts.CIHead
	nats     map[contracts.CIHead]map[string]int
	postgres map[time.Time]map[string]int
	outside  map[string]int
}

func (s *simStorage) beginPass() {
	s.mu.Lock()
	s.outside = map[string]int{}
	s.mu.Unlock()
	s.active.Store(true)
}

func (s *simStorage) delay(ctx context.Context, operation string, delay func(context.Context, time.Duration) error) (string, error) {
	began := s.clock.Now()
	err := delay(ctx, s.by)
	switch {
	case err != nil:
		operation += " cut short"
	case s.clock.Now().Sub(began) < s.by:
		operation += " with no delay"
	}
	return operation, err
}

func (s *simStorage) outsideAnswer(ctx context.Context, operation string, delay func(context.Context, time.Duration) error) error {
	operation, err := s.delay(ctx, operation, delay)
	s.mu.Lock()
	s.outside[operation]++
	s.mu.Unlock()
	return err
}

func (s *simStorage) advance(operation string) {
	_ = s.outsideAnswer(context.Background(), operation, func(_ context.Context, by time.Duration) error {
		s.clock.Advance(by)
		return nil
	})
}

func (s *simStorage) postgresCall(ctx context.Context, operation string) {
	switch {
	case strings.Contains(operation, "from github_rate_limits"):
		operation = "limit query"
	case strings.Contains(operation, "from pull_request_heads w"):
		operation = "head query"
	case strings.Contains(operation, "idle_in_transaction_session_timeout"):
		operation = "idle limit"
	}
	if at, answering := ctx.Value(takenUpKey{}).(time.Time); answering {
		operation, _ = s.delay(ctx, operation, s.clock.Sleep)
		s.mu.Lock()
		if s.postgres[at] == nil {
			s.postgres[at] = map[string]int{}
		}
		s.postgres[at][operation]++
		s.mu.Unlock()
		return
	}
	s.clock.mu.Lock()
	s.clock.picking++
	s.clock.mu.Unlock()
	_ = s.outsideAnswer(ctx, operation, func(ctx context.Context, by time.Duration) error {
		_ = s.clock.Sleep(ctx, by)
		return ctx.Err()
	})
}

func (s *simStorage) natsCall(ctx context.Context, key, operation string) error {
	if !s.active.Load() {
		return nil
	}
	if ctx.Value(simReadListing{}) == true || ctx.Value(simPlacementReads{}) == true {
		return s.outsideAnswer(ctx, operation, s.clock.preparationDelay)
	}
	s.mu.Lock()
	head, answering := s.keys[key]
	if at, admitted := ctx.Value(takenUpKey{}).(time.Time); !answering && admitted {
		head, answering = s.heads[at]
	}
	s.mu.Unlock()
	if !answering {
		return s.outsideAnswer(ctx, operation, s.clock.Sleep)
	}
	operation, err := s.delay(ctx, operation, s.clock.Sleep)
	s.mu.Lock()
	if s.nats[head] == nil {
		s.nats[head] = map[string]int{}
	}
	s.nats[head][operation]++
	s.mu.Unlock()
	return err
}

type simStoragePostgres struct {
	storage *simStorage
	lease   bool
}

func (s simStoragePostgres) call(ctx context.Context, operation string) {
	if !s.storage.active.Load() {
		return
	}
	if s.lease {
		s.storage.advance("lease query")
		return
	}
	s.storage.postgresCall(ctx, operation)
}

func (s simStoragePostgres) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.call(ctx, strings.Join(strings.Fields(data.SQL), " "))
	return ctx
}

func (s simStoragePostgres) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if s.storage.active.Load() && !s.lease && ctx.Value(takenUpKey{}) == nil {
		s.storage.clock.mu.Lock()
		s.storage.clock.picking--
		s.storage.clock.mu.Unlock()
		s.storage.clock.wake()
	}
}

func (s simStoragePostgres) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	s.call(ctx, "head lock batch")
	return ctx
}

func (s simStoragePostgres) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (s simStoragePostgres) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

type simStorageLegacy struct {
	nats.KeyValue
	kv      envoybustest.KeyValue
	storage *simStorage
}

func (k simStorageLegacy) Get(key string) (nats.KeyValueEntry, error) {
	if err := k.storage.natsCall(context.Background(), key, "record read"); err != nil {
		return nil, err
	}
	return k.KeyValue.Get(key)
}

func (k simStorageLegacy) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	if err := k.storage.natsCall(ctx, key, "leader read"); err != nil {
		return nil, err
	}
	return k.kv.NewestFromLeader(ctx, key)
}

func (k simStorageLegacy) LastRevisionFromLeader(ctx context.Context, keys string) (uint64, error) {
	if err := k.storage.natsCall(ctx, keys, "read listing barrier"); err != nil {
		return 0, err
	}
	return k.kv.LastRevisionFromLeader(ctx, keys)
}

func (k simStorageLegacy) StoredKeys(ctx context.Context, keys string, through uint64) ([]string, error) {
	if err := k.storage.natsCall(ctx, keys, "key scan"); err != nil {
		return nil, err
	}
	return k.kv.StoredKeys(ctx, keys, through)
}

type simStorageWatch struct {
	jetstream.KeyValue
	storage *simStorage
}

func (k simStorageWatch) Get(ctx context.Context, key string) (jetstream.KeyValueEntry, error) {
	if err := k.storage.natsCall(ctx, key, "record read"); err != nil {
		return nil, err
	}
	return k.KeyValue.Get(ctx, key)
}

func (k simStorageWatch) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	if err := k.storage.natsCall(ctx, keys, "key scan"); err != nil {
		return nil, err
	}
	return k.KeyValue.Watch(ctx, keys, opts...)
}

func (k simStorageWatch) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if err := k.storage.natsCall(ctx, key, "record update"); err != nil {
		return 0, err
	}
	return k.KeyValue.Update(ctx, key, value, revision)
}

func (k simStorageWatch) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	if err := k.storage.natsCall(ctx, key, "request delete"); err != nil {
		return err
	}
	return k.KeyValue.Delete(ctx, key, opts...)
}

type simStorageStreams struct {
	jetstream.JetStream
	storage *simStorage
}

func (s simStorageStreams) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	if err := s.storage.natsCall(ctx, name, "stream metadata"); err != nil {
		return nil, err
	}
	return s.JetStream.Stream(ctx, name)
}

func TestAReadBurstWithEveryStorageCallDelayedIsAnsweredWithinTenMinutes(t *testing.T) {
	t.Parallel()
	const storageCall = 50 * time.Millisecond
	answerStorageBurst(t, readKind, storageCall)
}

func TestAVerifyBurstWithEveryStorageCallDelayedIsAnsweredWithinTenMinutes(t *testing.T) {
	t.Parallel()
	const storageCall = 50 * time.Millisecond
	answerStorageBurst(t, openKind, storageCall)
}

func (s *verifySim) bindLookups(r *Reconciler) int {
	s.t.Helper()
	const inbox = "_INBOX_writer_bind"
	uri := testnats.URL(s.t)
	own, err := envoybustest.Connect([]string{uri}, envoybustest.WithInboxPrefix(inbox))
	if err != nil {
		s.t.Fatal(err)
	}
	defer own.Close()
	observer := testnats.Connect(s.t, uri)
	defer observer.Close()
	sub, err := observer.SubscribeSync("$JS.API.STREAM.INFO.KV_" + cievidence.BucketName)
	if err != nil {
		s.t.Fatal(err)
	}
	if err := observer.Flush(); err != nil {
		s.t.Fatal(err)
	}
	shared := s.writers
	s.writers = own
	defer func() { s.writers = shared }()
	if _, err := r.Open(); err != nil {
		s.t.Fatal(err)
	}
	if err := observer.Flush(); err != nil {
		s.t.Fatal(err)
	}
	heard, _, err := sub.Pending()
	if err != nil {
		s.t.Fatal(err)
	}
	lookups := 0
	for range heard {
		lookup, err := sub.NextMsgWithContext(s.h.natsGiveUp)
		if err != nil {
			s.t.Fatal(err)
		}
		if strings.HasPrefix(lookup.Reply, inbox+".") {
			lookups++
		}
	}
	return lookups
}

func answerStorageBurst(t *testing.T, olderKind simKind, storageCall time.Duration) {
	t.Helper()
	const (
		olderHeads   = 831
		youngerHeads = 76
		suiteCount   = 12
		statusCount  = 2
		placeWarning = "ci verify did not read where each of its requests stands; it places those it did not read by what it knew of them"
	)
	s := newVerifySim(t, 1)
	s.clock.preparation = true
	storage := &simStorage{clock: s.clock, by: storageCall, keys: map[string]contracts.CIHead{},
		heads: map[time.Time]contracts.CIHead{}, nats: map[contracts.CIHead]map[string]int{}, postgres: map[time.Time]map[string]int{}}
	r := s.processes[0]
	hearAfterTakenUp(t, r, func(head contracts.CIHead, _ bool) {
		storage.mu.Lock()
		storage.heads[s.clock.Now()] = head
		storage.mu.Unlock()
	})
	if calls := s.bindLookups(r); calls != 2 {
		t.Fatalf("one real writer bind made %d stream lookups on its own connection, want two sequential calls", calls)
	}
	pool := storetest.Traced(t, s.h.pool, simStoragePostgres{storage: storage}, nil)
	leasePool := storetest.Traced(t, s.h.pool, simStoragePostgres{storage: storage, lease: true}, nil)
	callers, err := leasePool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	r.VerifyLeases, err = callers.For("CI verify uniformly delayed storage")
	if err != nil {
		t.Fatal(err)
	}
	r.Pool, r.Limits = pool, ratelimit.New(pool)
	r.GitHub = s.h.github.clientAt(s.gitHubAt, r.Limits, githubapp.WithHTTPClient(&http.Client{Transport: s.sends}))
	if _, _, err := r.GitHub.RepositoryTokenWithStatuses(s.h.ctx, gitHubOwner, gitHubName); err != nil {
		t.Fatalf("mint the installation token and cache its status permission: %v", err)
	}
	s.pass()
	if len(s.answers.listings) != 1 {
		t.Fatalf("the warm pass listed the read requests %d times, want one empty snapshot", len(s.answers.listings))
	}
	s.storage = storage
	delayedPass := func(placements int) {
		t.Helper()
		const passDeadline = "ci verify reached its pass deadline; unfinished requests stay queued"
		picked, deadlines, warnings := len(s.clock.picks()), len(s.h.lines(passDeadline)), len(s.h.lines(placeWarning))
		s.pass()
		admitted := len(s.clock.picks()) - picked
		deadlines = len(s.h.lines(passDeadline)) - deadlines
		warnings = len(s.h.lines(placeWarning)) - warnings
		storage.mu.Lock()
		defer storage.mu.Unlock()
		placed, interrupted := storage.outside["leader read"], storage.outside["leader read cut short"]
		switch warnings {
		case 0:
			if placed != placements || interrupted != 0 {
				t.Fatalf("pass %d refreshed %d of %d verify placements with %d interrupted calls but no warning", s.turn, placed, placements, interrupted)
			}
		case 1:
			slots := int(cirecord.RecordWait / storageCall)
			if interrupted != 1 || placed < slots-1 || placed > slots || placed+interrupted > placements {
				t.Fatalf("pass %d refreshed %d of %d verify placements with %d interrupted calls and one warning, outside the %s shared bound at %s per call", s.turn, placed, placements, interrupted, cirecord.RecordWait, storageCall)
			}
		default:
			t.Fatalf("pass %d logged %d placement warnings, want at most one bounded refresh failure", s.turn, warnings)
		}
		want := map[string]int{
			"bind lookup":           2,
			"lease query":           2,
			"read listing barrier":  1,
			"stream metadata":       1,
			"leader read":           placed,
			"leader read cut short": interrupted,
			"limit query":           admitted,
			"limit query cut short": min(storage.outside["limit query cut short"], deadlines),
		}
		maps.DeleteFunc(want, func(_ string, calls int) bool { return calls == 0 })
		if !maps.Equal(storage.outside, want) {
			t.Fatalf("pass %d admitted %d requests and delayed these storage calls outside its answers: %v, want %v", s.turn, admitted, storage.outside, want)
		}
		t.Logf("pass %d admitted %d requests, logged %d placement warnings and delayed these storage calls outside its answers: %v", s.turn, admitted, warnings, storage.outside)
	}
	delayedPass(0)
	burst := func(first int64, count int, kind simKind) []simRequest {
		if kind == readKind {
			return s.quietHeads(first, count)
		}
		return s.opened(first, count, "open", kind)
	}
	youngerKind := readKind
	if olderKind == readKind {
		youngerKind = openKind
	}
	olderName, youngerName := "verify", "read"
	if olderKind == readKind {
		olderName, youngerName = youngerName, olderName
	}
	older := burst(50000, olderHeads, olderKind)
	s.clock.Advance(time.Millisecond)
	younger := burst(60000, youngerHeads, youngerKind)
	for _, request := range younger {
		if request.revision <= older[len(older)-1].revision || !request.written.After(older[len(older)-1].written) {
			t.Fatalf("younger request %+v does not follow the complete older cohort's last request %+v", request, older[len(older)-1])
		}
	}
	requests := append(append([]simRequest(nil), older...), younger...)
	for _, request := range requests {
		s.h.putRecordAt(gitHubOwner, gitHubName, request.pull, cirecord.State{})
		var suites []object
		for i := range suiteCount {
			suite := atHead(gitHubRepository, request.pull.sha, checkSuite(request.pull.number*100+int64(i), "completed", "success", githubActionsApp, "2026-12-01T00:05:01Z"))
			suites = append(suites, suite)
		}
		s.h.github.setCheckSuites(gitHubRepository, request.pull.sha, suites...)
		var statuses []object
		for i, name := range []string{"ci/build", "ci/test"} {
			statuses = append(statuses, object{
				"id": request.pull.number*10 + int64(i), "context": name, "state": "success",
				"created_at": "2026-12-01T00:05:02Z", "target_url": "https://example.invalid/ci/" + request.head.Number + "/" + name, "description": "green",
			})
		}
		s.h.github.setStatuses(gitHubRepository, request.pull.sha, statuses...)
		key := cirecord.Key(request.head.Owner, request.head.Repo, request.head.Number, request.head.SHA)
		storage.keys[key] = request.head
		storage.keys[readRequestKey(request.head)] = request.head
		storage.keys[verifyRequestKey(request.head)] = request.head
	}
	verifies := younger
	if olderKind != readKind {
		verifies = older
	}
	answeringPasses := 0
	for s.unanswered(older) > 0 {
		if s.turn >= 64 {
			t.Fatalf("%d older %s requests remain after %d passes", s.unanswered(older), olderKind, s.turn)
		}
		delayedPass(s.unanswered(verifies))
		answeringPasses++
	}
	picks := s.clock.picks()
	if len(picks) < olderHeads {
		t.Fatalf("%d older requests were answered after only %d admissions", olderHeads, len(picks))
	}
	pickedAt := map[contracts.CIHead]time.Time{}
	for i, pick := range picks {
		if i < olderHeads && (pick.key.read != (olderKind == readKind) || pick.key.head != older[i].head) {
			t.Fatalf("admission %d took %+v, want older %s request %+v at revision %d", i, pick.key, olderKind, older[i].head, older[i].revision)
		}
		if _, duplicate := pickedAt[pick.key.head]; duplicate {
			t.Fatalf("head %+v was admitted more than once", pick.key.head)
		}
		pickedAt[pick.key.head] = pick.at
	}
	var longest time.Duration
	var last simRequest
	completed := s.answers.verified
	if olderKind == readKind {
		completed = s.answers.read
	}
	for _, request := range older {
		at, answered := s.answers.at(completed, request.head)
		if !answered {
			t.Fatalf("older %s request #%d has no answer", olderName, request.pull.number)
		}
		if wait := at.Sub(request.written); wait > longest {
			longest, last = wait, request
		}
	}
	t.Logf("%d older %s heads, %d younger %s heads, %d changed completed GitHub Actions suites and %d completed statuses per head: last older answer #%d after %s, bound %s; every storage call %s over %d answering passes and %d delayed passes; %d placement warnings",
		olderHeads, olderName, youngerHeads, youngerName, suiteCount, statusCount, last.pull.number, longest, listenerEpisode, storageCall, answeringPasses, s.turn-1, len(s.h.lines(placeWarning)))
	if longest > listenerEpisode {
		t.Errorf("older %s request #%d was answered after %s with every storage call delayed %s, bound %s", olderName, last.pull.number, longest, storageCall, listenerEpisode)
	}
	wantReadNATS := map[string]int{"record read": 2, "record update": 2, "leader read": 1, "key scan": 1, "request delete": 1}
	wantVerifyNATS := map[string]int{"record read": 3, "record update": 3, "leader read": 1, "key scan": 1, "request delete": 1, "stream metadata": 3}
	wantPostgres := map[string]int{"head query": 2, "begin": 1, "head lock batch": 1, "idle limit": 1, "rollback": 1, "limit query": 4}
	answeredReads, answeredVerifies := 0, 0
	for _, request := range requests {
		if _, answered := s.waitOf(request, s.clock.Now()); !answered {
			continue
		}
		for _, path := range []string{runsOf(request.pull), suitesOf(request.pull), "/repos/" + gitHubRepository + "/commits/" + request.pull.sha + "/status"} {
			if calls := s.h.github.countPath(path); calls != 1 {
				t.Fatalf("%s request #%d used %d GETs of %s, want one", request.kind, request.pull.number, calls, path)
			}
		}
		state := s.h.stateAt(gitHubRepository, request.pull.number, request.pull.sha)
		if state == nil || len(state.Suites) != suiteCount || len(state.Statuses) != statusCount {
			t.Fatalf("%s request #%d did not change its record with %d completed suites and %d completed statuses: %+v", request.kind, request.pull.number, suiteCount, statusCount, state)
		}
		for i := range suiteCount {
			id := strconv.FormatInt(request.pull.number*100+int64(i), 10)
			if suite := state.Suites[id]; suite.ID != id || suite.AppID != strconv.Itoa(githubActionsApp) || suite.Status != "completed" || suite.Conclusion != "success" {
				t.Fatalf("%s request #%d recorded suite %s as %+v", request.kind, request.pull.number, id, suite)
			}
		}
		for _, name := range []string{"ci/build", "ci/test"} {
			if status := state.Statuses[name]; status.Context != name || status.State != "success" ||
				status.CreatedAt != "2026-12-01T00:05:02Z" || status.URL != "https://example.invalid/ci/"+request.head.Number+"/"+name || status.Description != "green" {
				t.Fatalf("%s request #%d recorded status %s as %+v", request.kind, request.pull.number, name, status)
			}
		}
		key := readRequestKey(request.head)
		wantNATS := wantReadNATS
		wantCalls := 17
		if request.kind == readKind {
			answeredReads++
		} else {
			answeredVerifies++
			s.verifiedRecord(request)
			if state.VerifiedStream == 0 {
				t.Fatalf("verify request #%d has no stream-fenced verified stamp", request.pull.number)
			}
			key = verifyRequestKey(request.head)
			wantNATS = wantVerifyNATS
			wantCalls = 22
		}
		if _, err := s.kv.Get(key); err != nats.ErrKeyNotFound {
			t.Fatalf("answered %s request #%d remains in the bucket: %v", request.kind, request.pull.number, err)
		}
		storage.mu.Lock()
		natsCalls, postgresCalls := storage.nats[request.head], storage.postgres[pickedAt[request.head]]
		storage.mu.Unlock()
		calls := 0
		for _, count := range natsCalls {
			calls += count
		}
		for _, count := range postgresCalls {
			calls += count
		}
		for kind, want := range wantNATS {
			if natsCalls[kind] < want {
				t.Fatalf("%s request #%d delayed %d NATS %s calls, want at least %d", request.kind, request.pull.number, natsCalls[kind], kind, want)
			}
		}
		for kind, want := range wantPostgres {
			if postgresCalls[kind] < want {
				t.Fatalf("%s request #%d delayed %d Postgres %s calls, want at least %d", request.kind, request.pull.number, postgresCalls[kind], kind, want)
			}
		}
		if calls < wantCalls {
			t.Fatalf("%s request #%d delayed %d storage calls, want at least %d: NATS %+v; Postgres %+v", request.kind, request.pull.number, calls, wantCalls, natsCalls, postgresCalls)
		}
		if calls > wantCalls || !maps.Equal(natsCalls, wantNATS) || !maps.Equal(postgresCalls, wantPostgres) {
			t.Logf("%s request #%d delayed %d storage calls, minimum %d: NATS %+v; Postgres %+v", request.kind, request.pull.number, calls, wantCalls, natsCalls, postgresCalls)
		}
	}
	t.Logf("answered %d read requests with at least 17 delayed storage calls each and %d verify requests with at least 22 delayed storage calls each; every call %s", answeredReads, answeredVerifies, storageCall)
}
