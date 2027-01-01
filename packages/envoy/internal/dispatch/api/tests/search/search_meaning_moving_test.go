//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
// touches. A search that names VAULT for a reader who may not read it is answered at once with no
// result, so it runs no arm.
//
// rita may read OPEN alone, so VAULT stays hidden from her when it is public again; bob may read
// every public project; alice owns VAULT.
//
// The searches of one read go out searchesAtOnce at a time. That is below the server's meaning slots
// (core.DefaultMeaningSlots), so no search waits for another's. The connections of two searches and
// those that the server keeps open beside them stay within one slot of the test connection budget
// (testdb.SlotConnections); those of three do not. One form alone filters, so the server's one place
// for a filtered search is free when it asks.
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
	const searchesAtOnce = 2
	type searchInterval struct {
		start   time.Time
		elapsed time.Duration
	}
	readNumber := 0
	read := func(login string, readsVault bool) []answer {
		t.Helper()
		next := make(chan int, len(forms))
		for index := range forms {
			next <- index
		}
		close(next)
		responses := make([]*httptest.ResponseRecorder, len(forms))
		intervals := make([]searchInterval, len(forms))
		readNumber++
		var searching sync.WaitGroup
		for range searchesAtOnce {
			searching.Go(func() {
				for index := range next {
					started := time.Now()
					responses[index] = apitest.DispatchRequest(t, f.Handler, http.MethodGet, forms[index].target, nil, login)
					intervals[index] = searchInterval{start: started, elapsed: time.Since(started)}
				}
			})
		}
		searching.Wait()
		api.ServerDetachedForTest(f.Served).Wait()
		answers := make([]answer, len(forms))
		for index, form := range forms {
			response := responses[index]
			id := apitest.SearchIDOf(t, form.target+" as "+login, response)
			body := bodyBesideIDAndTime(response, id)
			mark := apitest.DecodeBody[struct {
				Degraded string `json:"degraded"`
			}](t, response)
			answers[index] = answer{body, mark.Degraded}
			record := oneSearchRecord(t, f.Database, "id = $1::uuid", id)
			shape := record.Shape
			var steps strings.Builder
			for _, step := range record.Steps {
				fmt.Fprintf(&steps, " %s:%d", step.Name, step.US)
			}
			interval := intervals[index]
			t.Logf("row1100 read=%d form=%d caller=%s target=%q record=%s shape=%s total_us=%d start_ns=%d elapsed_ns=%d steps:%s",
				readNumber, index+1, login, form.target, record.ID, shape, record.TotalUS,
				interval.start.UnixNano(), interval.elapsed.Nanoseconds(), steps.String())
			if !readsVault && strings.HasSuffix(form.target, "&project=VAULT") {
				if shape != searchkit.SearchShapeNoneForTest {
					t.Fatalf("%s as %s, who may not read VAULT, ran as %q, want %q", form.target, login, shape, searchkit.SearchShapeNoneForTest)
				}
			} else if !strings.HasSuffix(shape, searchkit.SearchShapeVectorsForTest) {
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
		return vectorPartsRun(t, tx, vectorPartsItem(t, arm, searchkit.MeaningWalkItemForTest, "", vectorPartsModel, vectorPartsWalk(project, 10)...))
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

// TestASearchThatLosesItsReaderToAMoveSaysSo ends the transaction of the queue's reader, the helper
// that locked meaning_vectors and read how each project is reached, and moves VAULT's vectors
// before the search's own session reads them. That read finds none of VAULT, so the answer must be
// marked: neither the read, which succeeds, nor the search's snapshot shows the move. The reader's
// session is lost while it waits for the others, where no statement of its own can fail, or at an
// item of its own; or the reader leaves, its session sound, because an item of its own waited too
// long for a lock. In the last two the move already waits for the reader's lock. No text holds the
// words searched for, so each hit comes from the vectors alone.
//
// alice owns VAULT; bob may not read it, and his answer must stay as it was.
func TestASearchThatLosesItsReaderToAMoveSaysSo(t *testing.T) {
	t.Parallel()
	const words = "zebraquill"
	const (
		detach   = `alter table public.meaning_vectors detach partition public.meaning_vectors_p_vault`
		loseIt   = `select pg_terminate_backend(pg_backend_pid())`
		waitLong = `select from public.waited_for limit 0`
	)
	f := testserver.SeedProjectAccess(t, true)
	deps := api.ServerDepsForTest(f.Served)
	deps.MeaningVectorArms = true
	deps.Embedder.(*apitest.FakeEmbedder).Vectors[words] = apitest.QueryVector()
	apitest.SeedExec(t, f.Database, "the meaning vector fill done",
		`update meaning_vectors_fill set done = true, paused = false, backup_ref = 'test'`)
	apitest.SeedExec(t, f.Database, "take away the vectors of no issue", `delete from embeddings where kind = 'issue' and text_snapshot = 'an issue vector of VAULT'`)
	apitest.SeedExec(t, f.Database, "label VAULT-1's vector", `update embeddings set project_key = 'VAULT' where kind = 'issue' and id = 'VAULT-1'`)
	ensure := func(t *testing.T) {
		t.Helper()
		if err := f.Database.EnsureMeaningVectorPartitions(t.Context()); err != nil {
			t.Fatalf("move VAULT's vectors: %v", err)
		}
	}
	apitest.SeedExec(t, f.Database, "create the table an item waits for", `create table public.waited_for ()`)
	type answer struct {
		body, degraded, cause string
		vault                 []string
	}
	read := func(t *testing.T, target, login string) (read answer) {
		t.Helper()
		response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, target, nil, login)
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
		read.body, read.degraded = bodyBesideIDAndTime(response, id), found.Degraded
		return read
	}
	hidden := func(t *testing.T) { testserver.SetVaultVisibility(t, f, model.ProjectPrivate) }
	shown := func(t *testing.T) { testserver.SetVaultVisibility(t, f, model.ProjectPublic) }
	detached := func(t *testing.T) { apitest.SeedExec(t, f.Database, "detach VAULT's partition", detach) }
	for _, row := range []struct {
		name, login, narrowed string
		walk, movedOut        bool
		atItsItem             string
		meanwhile             func(t *testing.T)
		cause                 string
	}{
		{name: "a slice read exactly", login: "alice", meanwhile: detached, cause: searchkit.SearchCauseGraphMissing},
		{name: "a graph walked", login: "alice", narrowed: "&kind=issue", walk: true, meanwhile: detached, cause: searchkit.SearchCauseGraphMissing},
		{name: "an author's items", login: "alice", narrowed: "&author=alice", walk: true, meanwhile: detached, cause: searchkit.SearchCauseGraphMissing},
		{name: "the reader lost at its item", login: "alice", atItsItem: loseIt, cause: searchkit.SearchCauseGraphMissing},
		{name: "a lock the reader waits too long for", login: "alice", atItsItem: waitLong, cause: searchkit.SearchCauseGraphMissing},
		{name: "a move into a partition", login: "alice", movedOut: true, meanwhile: func(t *testing.T) { shown(t); ensure(t) }, cause: searchkit.SearchCauseGraphMissing},
		{name: "a reader who may not read VAULT", login: "bob", meanwhile: detached},
		{name: "nothing moved", login: "alice", meanwhile: func(*testing.T) {}},
		{name: "the check fails", login: "alice", meanwhile: func(t *testing.T) {
			apitest.SeedExec(t, f.Database, "take away the function that names a partition", `alter function public.meaning_vectors_partition_name(text) rename to meaning_vectors_partition_name_away`)
		}, cause: searchkit.SearchCauseReachFailed},
	} {
		t.Run(row.name, func(t *testing.T) {
			shown(t)
			graphs(t, f.Database)
			hidden(t)
			if row.movedOut {
				ensure(t)
			}
			target := "/api/v1/search/results?limit=50&q=" + words + row.narrowed
			f.Served.ForceMeaningVectorWalk = row.walk
			before := read(t, target, row.login)
			if before.degraded != "" || (len(before.vault) == 0) != (row.login == "bob") {
				t.Fatalf("control: before the move the search finds %q of VAULT, marked %q", before.vault, before.degraded)
			}
			if row.atItsItem == waitLong {
				apitest.HoldLock(t, f.Database, `lock table public.waited_for in access exclusive mode`)
			}

			ended, atItsItem := 0, row.atItsItem != ""
			moved := make(chan error, 1)
			f.Served.MeaningQueueHelpers, f.Served.MeaningArmsAcquire = 1, time.Minute
			f.Served.MeaningFirstHelperOffShared, f.Served.MeaningConn0OffShared = !atItsItem, atItsItem
			f.Served.BeforeMeaningItem = func(_ context.Context, seen core.MeaningItemSeenForTest) []string {
				if ended > 0 || (core.MeaningItemSeenRoleForTest(&seen) == searchkit.MeaningFirstHelperForTest) != atItsItem {
					return nil
				}
				if atItsItem {
					ended = 1
					go func() {
						_, err := f.Database.Pool.Exec(t.Context(), detach)
						moved <- err
					}()
					testwait.Until(t, "the detach to wait for the reader's lock", func() (int, bool) {
						var waiting int
						if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from pg_locks
							where database = (select oid from pg_database where datname = current_database())
							  and relation = 'public.meaning_vectors'::regclass and mode = 'AccessExclusiveLock' and not granted`).Scan(&waiting); err != nil {
							t.Errorf("read the locks that wait: %v", err)
							return 0, true
						}
						return waiting, waiting == 1
					})
					return []string{row.atItsItem}
				}
				if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from (
					select distinct pid from pg_locks
					 where database = (select oid from pg_database where datname = current_database())
					   and relation = 'public.meaning_vectors'::regclass and granted) holder
					where pg_terminate_backend(pid, 5000)`).Scan(&ended); err != nil {
					t.Fatalf("end the reader's session: %v", err)
				}
				row.meanwhile(t)
				moved <- nil
				return nil
			}
			after := read(t, target, row.login)
			f.Served.MeaningQueueHelpers, f.Served.MeaningArmsAcquire, f.Served.BeforeMeaningItem = 0, 0, nil
			f.Served.MeaningFirstHelperOffShared, f.Served.MeaningConn0OffShared, f.Served.ForceMeaningVectorWalk = false, false, false
			if ended != 1 {
				t.Fatalf("control: %d sessions ended under the search, want its reader's", ended)
			}
			if err := testwait.Receive(t, "the move to end", moved); err != nil {
				t.Fatalf("detach VAULT's partition: %v", err)
			}
			want := ""
			if row.cause != "" {
				want = "meaning_partial"
			}
			if after.degraded != want || after.cause != row.cause {
				t.Errorf("the search that lost its reader finds %d of the %d items of VAULT, marked %q for %q, want %q for %q",
					len(after.vault), len(before.vault), after.degraded, after.cause, want, row.cause)
			}
			switch {
			case row.cause == searchkit.SearchCauseGraphMissing && len(after.vault) == len(before.vault):
				t.Errorf("control: the search still finds %q, all of VAULT it found before, so this move hid nothing from it", after.vault)
			case row.cause == searchkit.SearchCauseReachFailed && !slices.Equal(after.vault, before.vault):
				t.Errorf("the search whose check failed finds %q of VAULT, want its page as before, %q", after.vault, before.vault)
			case row.cause == "" && after.body != before.body:
				t.Errorf("the search is answered\n%s\nwhere before it was\n%s", after.body, before.body)
			}
		})
	}
}

// TestTheLookOfASearchThatLostItsReaderDoesNotWaitBehindAMove holds that look to the lock limit of
// the search's other reads: behind a move that holds the vectors it gives up and marks the page,
// and does not hold a finished page back until the move ends.
func TestTheLookOfASearchThatLostItsReaderDoesNotWaitBehindAMove(t *testing.T) {
	t.Parallel()
	f := testserver.SeedProjectAccess(t, true)
	ctx := t.Context()
	look := func(t *testing.T) []string {
		t.Helper()
		search, err := f.Database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the search's transaction: %v", err)
		}
		defer func() { _ = search.Rollback(context.WithoutCancel(ctx)) }()
		return searchkit.MeaningQueueMarkMovedForTest(ctx, f.Served.Server, search, []string{"VAULT"}, time.Now().Add(time.Minute))
	}
	if causes := look(t); len(causes) != 0 {
		t.Fatalf("control: with no move the look marks the page with %q, want no mark", causes)
	}

	move, err := f.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the move: %v", err)
	}
	if _, err := move.Exec(ctx, `lock table public.meaning_vectors in access exclusive mode`); err != nil {
		t.Fatalf("lock the vectors as a move does: %v", err)
	}
	looked, ended := make(chan struct{}), make(chan error, 1)
	go func() {
		select {
		case <-looked:
		case <-time.After(5 * time.Second):
		}
		ended <- move.Rollback(context.WithoutCancel(ctx))
	}()
	causes := look(t)
	close(looked)
	if err := testwait.Receive(t, "the move to end", ended); err != nil {
		t.Fatalf("end the move: %v", err)
	}
	if want := []string{searchkit.SearchCauseReachFailed}; !slices.Equal(causes, want) {
		t.Errorf("behind a move that holds the vectors the look marks the page with %q, want %q: it waited until the move ended", causes, want)
	}
}
