//go:build testhooks

package search_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type probeLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *probeLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *probeLog) take() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	defer l.b.Reset()
	return l.b.String()
}

type probeAnswer struct {
	status                  int
	hits                    []string
	total                   int
	degraded, body, log     string
	asked, opened, hidden   int
	recorded                bool
	items, begins, viewedAs map[string]int
}

func TestRequestRoleProbe(t *testing.T) {
	const small, large, private = "PSMA", "PLAR", "PRIV"
	background := context.Background()
	storetest.SetDefaultDecorators(asof.Decorate)
	w := newArmsWorld(t, small, testserver.TestServerOptions{MeaningVectorExactWindows: 20})
	w.growProject(t, large, 25)
	w.growProject(t, private, 25)
	w.embedder.Vectors["reef sounding"] = apitest.AngledVector(0.7, 6)
	deps := api.ServerDepsForTest(w.served)
	testserver.MakeProjectPrivate(t, w.database, *deps, private)
	graphs(t, w.database)
	core.NewMeaningVectorResidency().Prewarm(background, w.database, time.Minute)
	t.Logf("PROBE resident %v", residentProjects(t, w.database))
	cut := w.Cut(t)
	w.Fill(t, cut)

	owner, embedder := deps.Store, deps.Embedder
	requests := storetest.Request(t, w.database)
	t.Logf("PROBE request pool holds %d connections, the owner's %d", requests.Pool.Config().MaxConns, owner.Pool.Config().MaxConns)

	strs := func(sql string, args ...any) []string {
		t.Helper()
		rows, err := w.database.Pool.Query(background, sql, args...)
		if err != nil {
			t.Errorf("PROBE query FAILS: %s: %v", sql, err)
			return nil
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Errorf("PROBE query FAILS: %s: %v", sql, err)
			return nil
		}
		return got
	}
	for _, right := range []string{"select", "insert", "update", "delete"} {
		t.Logf("PROBE rights: relations without %s for the role: %v", right, strs(`select c.relname::text from pg_class c
			where c.relnamespace = 'public'::regnamespace and c.relkind in ('r','p','v','m','f') and not has_table_privilege('dispatch_app', c.oid, $1) order by 1`, right))
	}
	t.Logf("PROBE rights: sequences without usage: %v", strs(`select c.relname::text from pg_class c
		where c.relnamespace = 'public'::regnamespace and case when c.relkind = 'S' then not has_sequence_privilege('dispatch_app', c.oid, 'usage') else false end`))
	t.Logf("PROBE rights: functions the role may not call: %v", strs(`select p.oid::regprocedure::text from pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.prorettype <> 'trigger'::regtype and p.proname not like 'bm25%' and not has_function_privilege('dispatch_app', p.oid, 'execute') order by 1`))
	t.Logf("PROBE rights: partitions made after the grant: %v", strs(`select c.relname::text || ' select=' || has_table_privilege('dispatch_app', c.oid, 'select')
		from pg_inherits h join pg_class c on c.oid = h.inhrelid where h.inhparent = 'public.meaning_vectors'::regclass order by 1`))
	t.Logf("PROBE rights: tables with row security: %v", strs(`select relname::text from pg_class where relnamespace = 'public'::regnamespace and relrowsecurity`))

	every := strs(`select key from projects order by key`)
	seen := slices.DeleteFunc(slices.Clone(every), func(key string) bool { return key == private })
	full := &store.Viewer{Person: "alice", Sees: every, Open: true}
	limited := &store.Viewer{Person: "bob", Sees: seen, Open: true}
	privateIDs := strs(`select c.id::text from comments c join issues i on i.key = c.issue_key where i.project_key = $1 union all select key from issues where project_key = $1`, private)

	snapshotOf := func(ctx context.Context) (pgx.Tx, string) {
		t.Helper()
		tx, err := requests.Pool.BeginTx(ctx, core.PresentSearchTxForTest)
		if err != nil {
			t.Fatalf("PROBE begin on the request pool: %v", err)
		}
		var snapshot string
		if err := tx.QueryRow(ctx, "select pg_export_snapshot()").Scan(&snapshot); err != nil {
			t.Fatalf("PROBE export a snapshot as the role: %v", err)
		}
		return tx, snapshot
	}
	warm := func() {
		ctx := store.WithViewer(background, *full)
		var held []pgx.Tx
		for range min(5, requests.Pool.Config().MaxConns) {
			tx, err := requests.Pool.BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatalf("PROBE warm the request pool: %v", err)
			}
			held = append(held, tx)
		}
		for _, tx := range held {
			_ = tx.Rollback(background)
		}
	}
	func() {
		ctx := store.WithViewer(background, *limited)
		_, err := requests.Pool.Acquire(ctx)
		t.Logf("PROBE direct: Acquire on the request pool: %v (refused %t)", err, errors.Is(err, store.ErrRequestPoolRefuses))
		_, err = requests.Pool.BeginTx(background, core.PresentSearchTxForTest)
		t.Logf("PROBE direct: a search transaction with no viewer: %v", err)
		tx, snapshot := snapshotOf(ctx)
		defer func() { _ = tx.Rollback(background) }()
		imported, err := asof.BeginImport(asof.WithCut(ctx, cut), requests.Pool, time.Second, snapshot)
		t.Logf("PROBE direct: BeginImport on the request pool: %v (refused %t)", err, errors.Is(err, store.ErrRequestPoolRefuses))
		if err == nil {
			_ = imported.Rollback(background)
		}
		options := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly,
			BeginQuery: "begin isolation level repeatable read read only; set transaction snapshot " + store.QuoteLiteral(snapshot) + "; set local statement_timeout = 5000"}
		for _, way := range []string{"BeginTx", "BeginTxWithAcquireBound", "BeginTxWithAcquireBound with idle connections"} {
			var second pgx.Tx
			switch way {
			case "BeginTx":
				second, err = requests.Pool.BeginTx(ctx, options)
			case "BeginTxWithAcquireBound":
				second, err = requests.Pool.BeginTxWithAcquireBound(ctx, ctx, options)
			default:
				warm()
				second, err = requests.Pool.BeginTxWithAcquireBound(ctx, ctx, options)
			}
			if err != nil {
				t.Logf("PROBE direct: %s with the import in its begin: %v", way, err)
				continue
			}
			var role, sees, timeout string
			var issues, hidden int
			err = second.QueryRow(ctx, `select current_user::text, current_setting('dispatch.viewer_sees'), current_setting('statement_timeout'),
				(select count(*) from issues), (select count(*) from issues where project_key = 'PRIV')`).Scan(&role, &sees, &timeout, &issues, &hidden)
			t.Logf("PROBE direct: %s with the import in its begin: role %s sees %s timeout %s issues %d of them private %d (%v)", way, role, sees, timeout, issues, hidden, err)
			_ = second.Rollback(background)
		}
	}()

	captured := &probeLog{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(captured, &slog.HandlerOptions{Level: slog.LevelInfo})))
	defer slog.SetDefault(previous)

	drained := w.served.Server.DrainSearchItemsBeforeSearch(store.WithViewer(background, *full))
	deps.Store = requests
	refused := w.served.Server.DrainSearchItemsBeforeSearch(store.WithViewer(background, *full))
	deps.Store = owner
	t.Logf("PROBE direct: the drain before a present search, where no worker runs: on the owner's pool %v, on the request pool %v", drained, refused)
	apitest.DrainSearchItems(t, background, w.database)
	deps.SearchItemsWorkerRuns = true

	explain := func(viewer *store.Viewer, login, target string) string {
		parsed, err := url.Parse(target)
		if err != nil {
			t.Fatal(err)
		}
		reader, err := access.Resolve(background, w.database.Pool, model.BrowserActor(login))
		if err != nil {
			t.Fatal(err)
		}
		ctx := core.WithHeldViewerForTest(store.WithViewer(background, *viewer), reader)
		deps.Store = requests
		defer func() { deps.Store = owner }()
		_, err = w.served.Server.RunSearch(ctx, directSearchOrigin(), *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{
			Text: parsed.Query().Get("q"), Project: parsed.Query().Get("project"), Limit: core.SearchDefaultLimitForTest,
			Who: model.Actor{Kind: "user", ID: login}, Viewer: reader}))
		return fmt.Sprint(err)
	}

	runs := 0
	serve := func(st *store.Store, viewer *store.Viewer, login, target string, inline bool) probeAnswer {
		t.Helper()
		api.ServerDetachedForTest(w.served).Wait()
		captured.take()
		runs++
		client := fmt.Sprintf("dispatch/1.4.0 (probe-%d)", runs)
		answer := probeAnswer{items: map[string]int{}, begins: map[string]int{}, viewedAs: map[string]int{}}
		var mu sync.Mutex
		w.served.BeforeMeaningItem = func(_ context.Context, item core.MeaningItemSeenForTest) []string {
			mu.Lock()
			defer mu.Unlock()
			answer.items[fmt.Sprintf("%s kind=%v filtered=%v", core.MeaningItemSeenRoleForTest(&item), core.MeaningItemSeenKindForTest(&item), core.MeaningItemSeenFilteredForTest(&item))]++
			return nil
		}
		w.served.MeaningArmsInline, w.served.MeaningConn0OffShared = inline, !inline
		deps.Store = st
		request := apitest.SearchAs(target, login, client)
		ctx := request.Context()
		if viewer != nil {
			ctx = store.WithViewer(ctx, *viewer)
		}
		ctx = store.WithRequestViewerObserverForTest(ctx, func(_ context.Context, state store.RequestViewerStateForTest) {
			mu.Lock()
			defer mu.Unlock()
			answer.viewedAs[fmt.Sprintf("%s sees %d", state.Role, len(state.Viewer.Sees))]++
			if strings.Contains(state.SQL, "repeatable read") {
				answer.begins[map[bool]string{true: "import", false: "own snapshot"}[strings.Contains(state.SQL, "set transaction snapshot")]]++
			}
		})
		response := apitest.ServeSearch(w.handler, request.WithContext(ctx))
		api.ServerDetachedForTest(w.served).Wait()
		deps.Store = owner
		w.served.BeforeMeaningItem, w.served.MeaningArmsInline, w.served.MeaningConn0OffShared = nil, false, false
		answer.status, answer.body = response.Code, response.Body.String()
		var decoded displaymodel.SearchResponse
		if err := json.Unmarshal(response.Body.Bytes(), &decoded); err == nil {
			answer.total, answer.degraded = decoded.Total, decoded.Degraded
			for _, hit := range decoded.Results {
				answer.hits = append(answer.hits, hit.Kind+":"+hit.ID)
				if slices.Contains(privateIDs, hit.ID) {
					answer.hidden++
				}
			}
		}
		for _, line := range strings.Split(captured.take(), "\n") {
			if strings.Contains(line, "level=WARN") || strings.Contains(line, "level=ERROR") {
				answer.log += "\n      " + line[:min(len(line), 500)]
			}
		}
		if records := testserver.SearchRecordsWhere(t, w.database, "client = $1", client); len(records) == 1 {
			answer.recorded = true
			for _, step := range records[0].Steps {
				if step.Name == core.SearchStepHelpersForTest && step.Helpers != nil {
					answer.asked, answer.opened = step.Helpers.Asked, step.Helpers.Opened
				}
			}
		}
		return answer
	}
	say := func(a probeAnswer) string {
		text := fmt.Sprintf("status %d, %d hits (%d private), total %d, degraded %q, helpers asked %d opened %d, recorded %t, items %v, transactions %v, statements as %v",
			a.status, len(a.hits), a.hidden, a.total, a.degraded, a.asked, a.opened, a.recorded, a.items, a.begins, a.viewedAs)
		if a.status != 200 {
			text += "\n      body " + a.body[:min(len(a.body), 400)]
		}
		return text + a.log
	}

	v1 := func(query url.Values) string {
		query.Set("limit", "50")
		return armsTarget("/api/v1/search", query)
	}
	reef := []string{"reef sounding"}
	paths := []struct {
		name, target     string
		keywords, hedged bool
	}{
		{"keyword, every project", v1(url.Values{"q": reef}), true, false},
		{"keyword, one project", v1(url.Values{"q": reef, "project": {large}}), true, false},
		{"meaning read exactly, one project", v1(url.Values{"q": {searchAtCutQuery}, "project": {small}}), false, false},
		{"meaning walked, one project", v1(url.Values{"q": reef, "project": {large}}), false, false},
		{"meaning walked and exact, every project", v1(url.Values{"q": reef}), false, false},
		{"meaning filtered, one project", v1(url.Values{"q": reef, "project": {large}, "author": {"alice"}}), false, false},
		{"meaning filtered, every project", v1(url.Values{"q": reef, "author": {"alice"}}), false, false},
		{"past time, every project", testserver.WithAsOf(t, v1(url.Values{"q": reef}), cut), false, false},
		{"past time, one project", testserver.WithAsOf(t, v1(url.Values{"q": reef, "project": {large}}), cut), false, false},
		{"past time, keyword", testserver.WithAsOf(t, v1(url.Values{"q": reef}), cut), true, false},
		{"hedged, every project", v1(url.Values{"q": reef}), false, true},
	}
	for _, path := range paths {
		for _, reader := range []struct {
			login  string
			viewer *store.Viewer
		}{{"alice", full}, {"bob", limited}} {
			if path.keywords {
				deps.Embedder = nil
			}
			if path.hedged {
				deps.MeaningVectorArms, deps.SearchHedgeAfter = false, time.Nanosecond
				w.served.KeepLosingKeywordRead = true
			}
			reference := serve(owner, nil, reader.login, path.target, true)
			w.warmPool(t)
			helped := serve(owner, nil, reader.login, path.target, false)
			warm()
			role := serve(requests, reader.viewer, reader.login, path.target, false)
			alone := serve(requests, reader.viewer, reader.login, path.target, true)
			if role.status != 200 && !strings.HasPrefix(path.name, "past") {
				role.log += "\n      run directly: " + explain(reader.viewer, reader.login, path.target)
			}
			deps.Embedder, deps.MeaningVectorArms, deps.SearchHedgeAfter = embedder, true, 0
			w.served.KeepLosingKeywordRead = false
			same := func(a probeAnswer) string {
				if slices.Equal(a.hits, reference.hits) && a.total == reference.total && a.degraded == reference.degraded && a.status == reference.status {
					return "SAME"
				}
				return "DIFFERS"
			}
			t.Logf("PROBE path %s, %s\n   owner alone:      %s\n   owner helpers:    %s %s\n   request helpers:  %s %s\n   request alone:    %s %s", path.name, reader.login,
				say(reference), same(helped), say(helped), same(role), say(role), same(alone), say(alone))
		}
	}
	for _, path := range []int{0, 4, 7} {
		none := serve(requests, nil, "alice", paths[path].target, false)
		empty := serve(requests, &store.Viewer{}, "alice", paths[path].target, false)
		t.Logf("PROBE viewer %s\n   no viewer:        %s\n   sees no project:  %s", paths[path].name, say(none), say(empty))
	}

	ctx := store.WithViewer(background, *full)
	for name, sql := range map[string]string{
		"delete a comment":  `update comments set deleted_at = now() where id = $1`,
		"change a comment":  `update comments set body = body || ' again' where id = $1`,
		"change an issue":   `update issues set title = title || ' again' where key = (select issue_key from comments where id = $1)`,
		"delete the copies": `delete from meaning_vectors where owner_id = $1`,
		"touch the issue":   `update issues set updated_at = now() where key = (select issue_key from comments where id = $1)`,
	} {
		err := func() error {
			tx, err := requests.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback(background) }()
			var before, after int
			if err := tx.QueryRow(ctx, `select count(*) from meaning_vectors where owner_id = $1`, w.comment).Scan(&before); err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, sql, w.comment)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "set constraints all immediate"); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `select count(*) from meaning_vectors where owner_id = $1`, w.comment).Scan(&after); err != nil {
				return err
			}
			t.Logf("PROBE write as the role, %s: %d rows, copies %d then %d", name, tag.RowsAffected(), before, after)
			return nil
		}()
		if err != nil {
			t.Logf("PROBE write as the role, %s: FAILS: %v", name, err)
		}
	}

	t.Logf("PROBE functions of ours that read issues with their caller's rights: %v", strs(`select p.proname::text from pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.proname like 'meaning_vectors%' and not p.prosecdef and p.prosrc ~ '\missues\M' order by 1`))
	t.Logf("PROBE trigger functions of ours that run with their caller's rights: %v", strs(`select p.proname::text || case when has_function_privilege('public', p.oid, 'execute') then ' (public may execute)' else '' end from pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.proname like 'meaning_vectors%' and not p.prosecdef and p.prorettype = 'trigger'::regtype order by 1`))
	hiddenComment := strs(`select c.id::text from comments c join issues i on i.key = c.issue_key where i.project_key = $1 order by c.created_at limit 1`, private)[0]
	for _, writer := range []struct {
		name string
		pool *store.Pool
		ctx  context.Context
	}{
		{"the owner", owner.Pool, background},
		{"the role, a reader of the private project", requests.Pool, store.WithViewer(background, *full)},
		{"the role, a reader who may not see it", requests.Pool, store.WithViewer(background, *limited)},
	} {
		err := func() error {
			tx, err := writer.pool.Begin(writer.ctx)
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback(background) }()
			var before, after int
			if err := tx.QueryRow(writer.ctx, `select count(*) from meaning_vectors where owner_id = $1`, hiddenComment).Scan(&before); err != nil {
				return err
			}
			tag, err := tx.Exec(writer.ctx, `update embeddings e set embedding = (select o.embedding from embeddings o where o.kind = e.kind and o.id <> e.id and o.embedding is not null limit 1)
				where e.kind = 'comment_block' and e.id like 'comment/' || $1 || '#%'`, hiddenComment)
			if err != nil {
				return err
			}
			if err := tx.QueryRow(writer.ctx, `select count(*) from meaning_vectors where owner_id = $1`, hiddenComment).Scan(&after); err != nil {
				return err
			}
			t.Logf("PROBE a new vector for a private comment, written by %s: %d vectors, copies %d then %d", writer.name, tag.RowsAffected(), before, after)
			return nil
		}()
		if err != nil {
			t.Logf("PROBE a new vector for a private comment, written by %s: FAILS: %v", writer.name, err)
		}
	}
}
