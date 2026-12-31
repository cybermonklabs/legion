//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var searchTookMember = regexp.MustCompile(`"took_ms":[0-9]+`)

func bodyBesideIDAndTime(response *httptest.ResponseRecorder, id string) string {
	return strings.Replace(searchTookMember.ReplaceAllString(response.Body.String(), `"took_ms":0`), id, "", 1)
}

// TestAMoveOfAProjectsVectorsShowsOnlyToItsReaders holds each search, while VAULT's vectors move
// out of its partition or back, to two rules. A reader who may not read VAULT is answered byte for
// byte as before the move, but for the search's id and the time it took. A reader who may is
// answered marked meaning_partial by each search that reaches a slice of VAULT the move takes
// apart, byte for byte as before the move by every other search, and unmarked once the move has
// ended. A search at a past time is of the other kind: its arms read embeddings, which no move
// touches. A search that names VAULT for a reader who may not read it is answered by keywords
// alone, so it runs no arm.
//
// rita may read OPEN alone, so VAULT stays hidden from her when it is public again; bob may read
// every public project; alice owns VAULT.
func TestAMoveOfAProjectsVectorsShowsOnlyToItsReaders(t *testing.T) {
	t.Parallel()
	const alice, bob, rita = "alice", "bob", "rita@example.com"
	f := testserver.SeedProjectAccess(t, true)
	deps := api.ServerDepsForTest(f.Served)
	testserver.SeedMember(t, f.Database, *deps, rita, "restricted", "OPEN")
	apitest.SeedExec(t, f.Database, "the meaning vector fill done",
		`update meaning_vectors_fill set done = true, paused = false, backup_ref = 'test'`)
	deps.MeaningVectorArms = true
	testserver.SetVaultVisibility(t, f, model.ProjectPublic)
	graphs(t, f.Database)

	word := "?q=" + url.QueryEscape(apitest.ProjectAccessWord)
	forms := []struct {
		target string
		marked bool
	}{
		{"/api/v1/search" + word, true},
		{"/api/v1/search/results" + word, true},
		{"/api/v2/search-results" + word, true},
		{"/api/v1/search/results" + word + "&kind=issue", true},
		{"/api/v1/search/results" + word + "&kind=document", true},
		{"/api/v1/search/results" + word + "&author=alice", true},
		{"/api/v1/search/results" + word + "&project=VAULT", true},
		{"/api/v1/search/results" + word + "&project=OPEN", false},
		{testserver.WithAsOf(t, "/api/v1/search/results"+word, f.Cut), false},
		{testserver.WithAsOf(t, "/api/v1/search/results"+word+"&kind=issue", f.Cut), false},
	}
	type answer struct{ body, degraded string }
	read := func(login string, readsVault bool) []answer {
		t.Helper()
		answers := make([]answer, len(forms))
		for index, form := range forms {
			response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, form.target, nil, login)
			id := apitest.SearchIDOf(t, form.target+" as "+login, response)
			body := bodyBesideIDAndTime(response, id)
			mark := apitest.DecodeBody[struct {
				Degraded string `json:"degraded"`
			}](t, response)
			answers[index] = answer{body, mark.Degraded}
			api.ServerDetachedForTest(f.Served).Wait()
			shape := oneSearchRecord(t, f.Database, "id = $1::uuid", id).Shape
			if !readsVault && strings.HasSuffix(form.target, "&project=VAULT") {
				if shape != core.SearchShapeKeywordForTest {
					t.Fatalf("%s as %s, who may not read VAULT, ran as %q, want %q", form.target, login, shape, core.SearchShapeKeywordForTest)
				}
			} else if !strings.HasSuffix(shape, core.SearchShapeVectorsForTest) {
				t.Fatalf("%s as %s ran as %q, want the arms over meaning_vectors", form.target, login, shape)
			}
		}
		return answers
	}
	before := map[string][]answer{}
	unchanged := func(stage, login string) {
		t.Helper()
		for index, got := range read(login, false) {
			if want := before[login][index]; got != want {
				t.Errorf("%s: %s as %s, who may not read VAULT, is answered\n%s\nwhere before the move it was\n%s", stage, forms[index].target, login, got.body, want.body)
			}
		}
	}
	marked := func(stage, login string, moving bool) {
		t.Helper()
		for index, got := range read(login, true) {
			want := ""
			if moving && forms[index].marked {
				want = "meaning_partial"
			}
			if got.degraded != want {
				t.Errorf("%s: %s as %s, who may read VAULT, is marked %q, want %q", stage, forms[index].target, login, got.degraded, want)
			}
			if whole := before[login][index]; moving && login == alice && !forms[index].marked && got != whole {
				t.Errorf("%s: %s as %s, which no move touches, is answered\n%s\nwhere before the move it was\n%s", stage, forms[index].target, login, got.body, whole.body)
			}
		}
	}
	const partition = "public.meaning_vectors_p_vault"
	moveHalf := func() {
		t.Helper()
		apitest.SeedExec(t, f.Database, "move half of the vectors of each kind out", `with half as (
				select kind, id from (select kind, id, row_number() over (partition by kind order by id) as place from `+partition+`) v where place % 2 = 1
			), moved as (
				delete from `+partition+` v using half where v.kind = half.kind and v.id = half.id
				returning v.project_key, v.kind, v.id, v.owner_id, v.author_kind, v.model, v.embedding, v.text_repeat
			)
			insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding, text_repeat) select * from moved`)
	}

	testserver.SetVaultVisibility(t, f, model.ProjectPrivate)
	for _, login := range []string{alice, bob, rita} {
		before[login] = read(login, login == alice)
		for index, got := range before[login] {
			if got.degraded != "" {
				t.Fatalf("control: before the move %s as %s is marked %q", forms[index].target, login, got.degraded)
			}
		}
	}

	apitest.SeedExec(t, f.Database, "detach VAULT's partition", `alter table public.meaning_vectors detach partition `+partition)
	for _, stage := range []string{"detached", "half moved out"} {
		if stage != "detached" {
			moveHalf()
		}
		unchanged(stage, bob)
		unchanged(stage, rita)
		marked(stage, alice, true)
	}
	testserver.SetVaultVisibility(t, f, model.ProjectPublic)
	unchanged("public again, half moved", rita)
	marked("public again, half moved", bob, true)
	marked("public again, half moved", alice, true)

	if err := f.Database.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatalf("end the move back: %v", err)
	}
	unchanged("moved back", rita)
	marked("moved back", bob, false)
	marked("moved back", alice, false)

	testserver.SetVaultVisibility(t, f, model.ProjectPrivate)
	if err := f.Database.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatalf("make the whole move out: %v", err)
	}
	unchanged("moved out", bob)
	unchanged("moved out", rita)
	marked("moved out", alice, false)
}

// TestAWalkAfterItsPartitionIsDetachedIsNotCurrent holds a walk's graph check
// (meaningGraphCurrentSQL) to a detach that commits after the search's snapshot. The snapshot's
// catalog still names the partition and its graph, by the same oids and files, but the walk reads
// meaning_vectors without the partition and finds nothing: only that it has no root any more says so.
func TestAWalkAfterItsPartitionIsDetachedIsNotCurrent(t *testing.T) {
	t.Parallel()
	db := vectorPartsDatabase(t)
	near := embed.Literal(apitest.AngledVector(0.99, 2))
	apitest.SeedExec(t, db, "a window of VLKA and one of VLKB", `insert into public.embeddings
		(kind, id, text_snapshot, content_hash, embedded_hash, model, embedding)
		select 'issue', id, id, 'same', 'same', 'test', '`+near+`'::vector from unnest(array['VLKA-1', 'VLKB-1']) id`)
	apitest.SeedExec(t, db, "their copies", `insert into public.meaning_vectors (project_key, kind, id, owner_id, model, embedding)
		select split_part(id, '-', 1), kind, id, id, model, embedding::halfvec(1536) from public.embeddings where id in ('VLKA-1', 'VLKB-1')`)
	arm := vectorPartsProbeArm("detached")
	search := vectorPartsTx(t, db, "set local enable_sort = off", "select 1 from pg_class limit 1")
	walk := func(tx pgx.Tx, project string) (bool, []string) {
		t.Helper()
		return vectorPartsRun(t, tx, vectorPartsItem(t, arm, core.MeaningWalkItemForTest, "", vectorPartsModel, vectorPartsWalk(project, 10)...))
	}
	control := vectorPartsTx(t, db, "set local enable_sort = off")
	if current, found := walk(control, "VLKA"); !current || !slices.Equal(found, []string{"VLKA-1"}) {
		t.Fatalf("control: before the detach the walk of VLKA is current: %t, and finds %v", current, found)
	}
	if err := control.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}

	apitest.SeedExec(t, db, "detach VLKA's partition", `alter table public.meaning_vectors detach partition public.meaning_vectors_p_vlka`)
	if current, found := walk(search, "VLKA"); current || len(found) != 0 {
		t.Errorf("after the detach the walk of VLKA is current: %t, and finds %v, want it not current", current, found)
	}
	if issueGraphsCurrent(t, search, []string{"VLKA"}, "held") {
		t.Error("the check after the walk took the graph of the detached partition for current")
	}
	if current, found := walk(search, "VLKB"); !current || !slices.Equal(found, []string{"VLKB-1"}) {
		t.Errorf("the walk of VLKB, which no move touches, is current: %t, and finds %v", current, found)
	}
}

type lostReaderAnswer struct {
	body, degraded, cause string
	vault                 []string
	looks                 int
}

// lostReaderFixture is a project-access world whose searches a server with a statement trace answers.
// alice owns VAULT; bob may not read it. No text holds the words searched for, so each hit comes from
// the vectors alone.
type lostReaderFixture struct {
	testserver.ProjectAccessFixture
	trace *apitest.StatementTrace
}

const lostReaderTarget = "/api/v1/search/results?limit=50&q=zebraquill"

func newLostReaderFixture(t *testing.T) lostReaderFixture {
	t.Helper()
	f := lostReaderFixture{ProjectAccessFixture: testserver.SeedProjectAccess(t, true), trace: &apitest.StatementTrace{}}
	embedder := api.ServerDepsForTest(f.Served).Embedder.(*apitest.FakeEmbedder)
	embedder.Vectors["zebraquill"] = apitest.QueryVector()
	apitest.SeedExec(t, f.Database, "the meaning vector fill done",
		`update meaning_vectors_fill set done = true, paused = false, backup_ref = 'test'`)
	apitest.SeedExec(t, f.Database, "take away the vectors of no issue", `delete from embeddings where kind = 'issue' and text_snapshot = 'an issue vector of VAULT'`)
	apitest.SeedExec(t, f.Database, "label VAULT-1's vector", `update embeddings set project_key = 'VAULT' where kind = 'issue' and id = 'VAULT-1'`)
	f.Handler, _, _, f.Served = testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: f.Database, Tracer: f.trace, Embedder: embedder, MeaningVectorArms: true,
		SlotWait: apitest.PastTheRun, RelatedBound: apitest.MeaningVerdictBound(t),
	})
	*api.ServerSearchBoundForTest(f.Served) = apitest.PastTheRun
	f.Served.MeaningQueueHelpers, f.Served.MeaningArmsAcquire = 1, time.Minute
	return f
}

func (f lostReaderFixture) ensure(t *testing.T) {
	t.Helper()
	if err := f.Database.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatalf("move VAULT's vectors: %v", err)
	}
}

func (f lostReaderFixture) vaultInItsPartition(t *testing.T) {
	t.Helper()
	testserver.SetVaultVisibility(t, f.ProjectAccessFixture, model.ProjectPublic)
	graphs(t, f.Database)
	testserver.SetVaultVisibility(t, f.ProjectAccessFixture, model.ProjectPrivate)
}

func (f lostReaderFixture) looks() (count int) {
	for _, event := range f.trace.Recorded() {
		if event.Sql == store.MeaningVectorsMovedSQL {
			count++
		}
	}
	return count
}

func (f lostReaderFixture) answer(t *testing.T, target, login string, response *httptest.ResponseRecorder, looksBefore int) (read lostReaderAnswer) {
	t.Helper()
	id := apitest.SearchIDOf(t, target+" as "+login, response)
	api.ServerDetachedForTest(f.Served).Wait()
	var found displaymodel.SearchResponse
	if err := json.Unmarshal(response.Body.Bytes(), &found); err != nil {
		t.Fatalf("read the answer %s: %v", response.Body.String(), err)
	}
	for _, result := range found.Results {
		if hit := result.Kind + " " + result.ID; slices.Contains(f.Items["VAULT"], hit) {
			read.vault = append(read.vault, hit)
		}
	}
	if err := f.Database.Pool.QueryRow(t.Context(), `select coalesce(degraded_cause, '') from search_records where id = $1::uuid`, id).Scan(&read.cause); err != nil {
		t.Fatalf("read the search's record: %v", err)
	}
	read.body, read.degraded, read.looks = bodyBesideIDAndTime(response, id), found.Degraded, f.looks()-looksBefore
	return read
}

// kept answers a search that keeps its reader, which must find VAULT for alice alone, say so of
// nothing, and send no look.
func (f lostReaderFixture) kept(t *testing.T, target, login string) lostReaderAnswer {
	t.Helper()
	before := f.looks()
	read := f.answer(t, target, login, apitest.DispatchRequest(t, f.Handler, http.MethodGet, target, nil, login), before)
	if read.degraded != "" || (len(read.vault) == 0) != (login == "bob") {
		t.Fatalf("control: the search that keeps its reader finds %q of VAULT, marked %q", read.vault, read.degraded)
	}
	if read.looks != 0 {
		t.Errorf("the search that keeps its reader looks %d times whether vectors moved, want no look", read.looks)
	}
	return read
}

// lost answers a search with helpers helpers that stops before the first item role takes, while lose
// runs on the test's own goroutine. The item then runs behind the statements that lose returns.
func (f lostReaderFixture) lost(t *testing.T, target, login string, helpers int, role core.MeaningRoleForTest, lose func() []string) lostReaderAnswer {
	t.Helper()
	before := f.looks()
	reached, statements, over := make(chan struct{}), make(chan []string, 1), make(chan struct{})
	var once sync.Once
	served, kept := f.Served, f.Served.MeaningQueueHelpers
	defer func() {
		close(statements)
		<-over
		served.MeaningQueueHelpers, served.BeforeMeaningItem = kept, nil
		served.MeaningFirstHelperOffShared, served.MeaningConn0OffShared = false, false
	}()
	served.MeaningQueueHelpers = helpers
	served.MeaningFirstHelperOffShared = role != core.MeaningFirstHelperForTest
	served.MeaningConn0OffShared = role != core.MeaningConn0ForTest
	served.BeforeMeaningItem = func(_ context.Context, seen core.MeaningItemSeenForTest) (ahead []string) {
		if core.MeaningItemSeenRoleForTest(&seen) == role {
			once.Do(func() {
				close(reached)
				ahead = <-statements
			})
		}
		return ahead
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		defer close(over)
		answered <- apitest.DispatchRequest(t, f.Handler, http.MethodGet, target, nil, login)
	}()
	testwait.UntilBeforeAnswer(t, "an item before which the search loses its reader", "the search", answered, func() (string, bool) {
		select {
		case <-reached:
			return "reached", true
		default:
			return "not reached", false
		}
	})
	statements <- lose()
	return f.answer(t, target, login, testwait.Receive(t, "the search that lost its reader", answered), before)
}

func (f lostReaderFixture) endReader(t *testing.T) {
	t.Helper()
	var ended int
	if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from (
		select distinct pid from pg_locks
		 where database = (select oid from pg_database where datname = current_database())
		   and relation = 'public.meaning_vectors'::regclass and granted) holder
		where pg_terminate_backend(pid, 5000)`).Scan(&ended); err != nil {
		t.Fatalf("end the reader's session: %v", err)
	}
	if ended != 1 {
		t.Fatalf("control: %d sessions held the vectors' lock and were ended, want the reader's alone", ended)
	}
}

const detachVault = `alter table public.meaning_vectors detach partition public.meaning_vectors_p_vault`

// TestASearchThatLosesItsReaderToAMoveSaysSo ends the session of the queue's reader, the helper that
// locked meaning_vectors and read how each project is reached, while it waits for the others, where
// no statement of its own can fail. Then VAULT's vectors move before the search's own session reads
// them. That read finds none of VAULT, so the answer must be marked: neither the read, which
// succeeds, nor the search's snapshot shows the move. bob may not read VAULT, and his answer must
// stay as it was.
func TestASearchThatLosesItsReaderToAMoveSaysSo(t *testing.T) {
	t.Parallel()
	f := newLostReaderFixture(t)
	detached := func(t *testing.T) { apitest.SeedExec(t, f.Database, "detach VAULT's partition", detachVault) }
	for _, row := range []struct {
		name, login, narrowed string
		walk, movedOut        bool
		meanwhile             func(t *testing.T)
		cause                 string
	}{
		{name: "a slice read exactly", login: "alice", meanwhile: detached, cause: core.SearchCauseGraphMissing},
		{name: "a graph walked", login: "alice", narrowed: "&kind=issue", walk: true, meanwhile: detached, cause: core.SearchCauseGraphMissing},
		{name: "an author's items", login: "alice", narrowed: "&author=alice", walk: true, meanwhile: detached, cause: core.SearchCauseGraphMissing},
		{name: "a move into a partition", login: "alice", movedOut: true, meanwhile: func(t *testing.T) {
			testserver.SetVaultVisibility(t, f.ProjectAccessFixture, model.ProjectPublic)
			f.ensure(t)
		}, cause: core.SearchCauseGraphMissing},
		{name: "the look fails", login: "alice", meanwhile: func(t *testing.T) {
			apitest.SeedExec(t, f.Database, "take away the function that names a partition", `alter function public.meaning_vectors_partition_name(text) rename to meaning_vectors_partition_name_away`)
			testcleanup.Add(t, func() {
				apitest.SeedExec(t, f.Database, "give the function back", `alter function public.meaning_vectors_partition_name_away(text) rename to meaning_vectors_partition_name`)
			})
		}, cause: core.SearchCauseReachFailed},
		{name: "a reader who may not read VAULT", login: "bob", meanwhile: detached},
		{name: "nothing moved", login: "alice", meanwhile: func(*testing.T) {}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f.vaultInItsPartition(t)
			if row.movedOut {
				f.ensure(t)
			}
			f.Served.ForceMeaningVectorWalk = row.walk
			defer func() { f.Served.ForceMeaningVectorWalk = false }()
			target := lostReaderTarget + row.narrowed
			before := f.kept(t, target, row.login)
			after := f.lost(t, target, row.login, 1, core.MeaningConn0ForTest, func() []string {
				f.endReader(t)
				row.meanwhile(t)
				return nil
			})
			requireLostReaderAnswer(t, before, after, row.cause)
		})
	}
}

// TestASearchWhoseReaderLeavesAtItsItemSaysSo loses the reader at an item of its own: its session
// ends there, or it leaves, its session sound, because the item waited too long for a lock. VAULT's
// move already waits for the reader's lock, and so commits before another session reads the item.
func TestASearchWhoseReaderLeavesAtItsItemSaysSo(t *testing.T) {
	t.Parallel()
	f := newLostReaderFixture(t)
	holder, err := f.Database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("take the session that holds a lock: %v", err)
	}
	defer holder.Release()
	if _, err := holder.Exec(t.Context(), `select pg_advisory_lock(7302)`); err != nil {
		t.Fatalf("take the lock an item waits for: %v", err)
	}
	defer func() { _, _ = holder.Exec(context.Background(), `select pg_advisory_unlock(7302)`) }()
	for _, row := range []struct{ name, statement string }{
		{"its session ends", `select pg_terminate_backend(pg_backend_pid())`},
		{"it waits too long for a lock", `select pg_advisory_xact_lock(7302)`},
	} {
		t.Run(row.name, func(t *testing.T) {
			f.vaultInItsPartition(t)
			before := f.kept(t, lostReaderTarget, "alice")
			moved := make(chan error, 1)
			after := f.lost(t, lostReaderTarget, "alice", 1, core.MeaningFirstHelperForTest, func() []string {
				go func() {
					_, err := f.Database.Pool.Exec(t.Context(), detachVault)
					moved <- err
				}()
				testwait.Until(t, "the detach to wait for the reader's lock", func() (int, bool) {
					var waiting int
					if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from pg_locks
						where database = (select oid from pg_database where datname = current_database())
						  and relation = 'public.meaning_vectors'::regclass and mode = 'AccessExclusiveLock' and not granted`).Scan(&waiting); err != nil {
						t.Fatalf("read the locks that wait: %v", err)
					}
					return waiting, waiting == 1
				})
				return []string{row.statement}
			})
			if err := testwait.Receive(t, "the move to end", moved); err != nil {
				t.Fatalf("detach VAULT's partition: %v", err)
			}
			requireLostReaderAnswer(t, before, after, core.SearchCauseGraphMissing)
		})
	}
}

func requireLostReaderAnswer(t *testing.T, before, after lostReaderAnswer, cause string) {
	t.Helper()
	want := ""
	if cause != "" {
		want = "meaning_partial"
	}
	if after.degraded != want || after.cause != cause {
		t.Errorf("the search that lost its reader finds %d of the %d items of VAULT, marked %q for %q, want %q for %q",
			len(after.vault), len(before.vault), after.degraded, after.cause, want, cause)
	}
	if cause != core.SearchCauseReachFailed && after.looks != 1 {
		t.Errorf("the search that lost its reader looks %d times whether vectors moved, want one look", after.looks)
	}
	switch {
	case cause == core.SearchCauseGraphMissing && len(after.vault) == len(before.vault):
		t.Errorf("control: the search still finds %q, all of VAULT it found before, so this move hid nothing from it", after.vault)
	case cause == core.SearchCauseReachFailed && !slices.Equal(after.vault, before.vault):
		t.Errorf("the search whose look failed finds %q of VAULT, want its page as before, %q", after.vault, before.vault)
	case cause == "" && after.body != before.body:
		t.Errorf("the search is answered\n%s\nwhere before it was\n%s", after.body, before.body)
	}
}

// TestTheLookOfASearchThatLostItsReaderDoesNotWaitBehindAMove holds that look to the lock limit of
// the search's other reads. A second helper reads every item, and a page of issues alone reads no
// vector itself, so the search's own session holds no lock on the vectors and a move takes them once
// the page is read. The look gives up behind it and marks the page, and does not hold a finished
// page back until the move ends.
func TestTheLookOfASearchThatLostItsReaderDoesNotWaitBehindAMove(t *testing.T) {
	t.Parallel()
	f := newLostReaderFixture(t)
	f.vaultInItsPartition(t)
	target := lostReaderTarget + "&kind=issue"
	before := f.kept(t, target, "alice")
	move, err := f.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the move: %v", err)
	}
	defer func() { _ = move.Rollback(context.WithoutCancel(t.Context())) }()
	looked, ended, waited := make(chan struct{}), make(chan error, 1), false
	f.Served.SearchScanned = func(displaymodel.SearchResponse) {
		_, err := move.Exec(t.Context(), `set local lock_timeout = '5s'; lock table public.meaning_vectors in access exclusive mode`)
		go func() {
			_, answered := testwait.Within(looked, 5*time.Second)
			waited = !answered
			ended <- errors.Join(err, move.Rollback(context.WithoutCancel(t.Context())))
		}()
	}
	after := f.lost(t, target, "alice", 2, core.MeaningOtherHelperForTest, func() []string {
		f.endReader(t)
		return nil
	})
	close(looked)
	f.Served.SearchScanned = nil
	if err := testwait.Receive(t, "the move to end", ended); err != nil {
		t.Fatalf("hold the vectors as a move does: %v", err)
	}
	if waited {
		t.Error("the page waited until the move ended")
	}
	requireLostReaderAnswer(t, before, after, core.SearchCauseReachFailed)
}

// TestAWaitingTextOfAHiddenProjectChangesNoAnswer puts another text in the queue for each vector of
// VAULT. bob may not read VAULT, and his search, of the present and at a past time, must be answered
// byte for byte as before. Its control is alice, who owns VAULT: the same search finds VAULT's items
// for her before, and none of them after.
func TestAWaitingTextOfAHiddenProjectChangesNoAnswer(t *testing.T) {
	t.Parallel()
	f := newLostReaderFixture(t)
	f.vaultInItsPartition(t)
	f.ensure(t)
	targets := []string{lostReaderTarget, testserver.WithAsOf(t, lostReaderTarget, f.Cut)}
	read := func(target, login string) lostReaderAnswer {
		t.Helper()
		return f.answer(t, target, login, apitest.DispatchRequest(t, f.Handler, http.MethodGet, target, nil, login), 0)
	}
	before := map[string]lostReaderAnswer{}
	for _, target := range targets {
		before[target] = read(target, "bob")
		if owner := read(target, "alice"); len(before[target].vault) != 0 || len(owner.vault) == 0 {
			t.Fatalf("control: %s finds %q of VAULT for bob and %q for alice, want none and some", target, before[target].vault, owner.vault)
		}
	}
	apitest.SeedExec(t, f.Database, "another text waiting for each vector of VAULT", `insert into embedding_queue (kind, id, text_snapshot, content_hash, covers, project_key)
		select e.kind, e.id, 'A waiting text', md5('another text'), e.covers, e.project_key
		  from embeddings e where (e.kind, e.id) in (select v.kind, v.id from meaning_vectors v where v.project_key = 'VAULT')
		on conflict (kind, id) do update set content_hash = excluded.content_hash`)
	for _, target := range targets {
		if after := read(target, "bob"); after.body != before[target].body {
			t.Errorf("%s as bob, who may not read VAULT, is answered\n%s\nwhere before VAULT's texts waited it was\n%s", target, after.body, before[target].body)
		}
		if owner := read(target, "alice"); len(owner.vault) != 0 {
			t.Errorf("%s as alice still finds %q of VAULT, whose texts all wait changed", target, owner.vault)
		}
	}
}
