package api

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type zzPlace struct {
	Key, Project, Session string
	Times                 []zzPlaceTime
	Finish, Others        []zzTarget
}

type zzPlaceTime struct {
	Name string
	At   time.Time
}

type zzTarget struct {
	Name, Target string
	Within       int
}

func zzKept() string { return os.Getenv("ZZ_DB") }

func TestZZBuild(t *testing.T) {
	second := os.Getenv("ZZ_WORLD") == "B"
	zzNow = second
	w := newZZWorld(t)
	place := zzPlace{Key: w.key, Project: w.project, Session: w.session}
	for _, at := range w.times {
		place.Times = append(place.Times, zzPlaceTime{at.name, at.at})
	}
	project := url.QueryEscape(w.project)
	const since = "&since=THREE_DAYS_BEFORE"
	target := func(name, prefix string, items []string, suffix string) {
		for index, one := range zzEach(prefix, items, suffix) {
			place.Others = append(place.Others, zzTarget{Name: name + " " + items[index], Target: one})
		}
	}
	projects := w.texts(`select key from public.projects order by key`)
	agents := w.texts(`select author->>'id' from public.asks where author->>'kind' = 'session' group by 1 order by count(*) desc, 1 limit 15`)
	issues := w.texts(`select i.key from public.issues i where exists (select from public.comment_deliveries d join public.comments c on c.id = d.comment_id where c.issue_key = i.key) order by md5(i.key) limit 40`)
	if second {
		small := w.texts(`select i.project_key from public.asks a join public.issues i on i.key = a.issue_key group by 1 order by count(*), 1 limit 1`)[0]
		none := w.texts(`select author->>'id' from public.asks where author->>'kind' = 'session' group by 1
			having max(created_at) < $1::timestamptz - interval '73 hours' order by count(*) desc, 1 limit 1`, w.times[0].at)
		noneIn := w.texts(`select i.project_key from public.asks a join public.issues i on i.key = a.issue_key group by 1
			having max(a.created_at) < $1::timestamptz - interval '73 hours' order by count(*) desc, 1 limit 1`, w.times[0].at)
		scopes := []zzTarget{
			{Name: "largest project " + w.project, Target: "/api/v1/asks/open?project=" + project},
			{Name: "small project " + small, Target: "/api/v1/asks/open?project=" + url.QueryEscape(small)},
			{Name: "agent with the most asks", Target: "/api/v1/asks/open?author_session=" + agents[0]},
		}
		for _, agent := range none {
			scopes = append(scopes, zzTarget{Name: "agent with none since", Target: "/api/v1/asks/open?author_session=" + agent})
		}
		for _, one := range noneIn {
			scopes = append(scopes, zzTarget{Name: "project with none since " + one, Target: "/api/v1/asks/open?project=" + url.QueryEscape(one)})
		}
		for _, scope := range scopes {
			place.Finish = append(place.Finish, scope, zzTarget{Name: scope.Name + ", since", Target: scope.Target + since})
		}
		for _, at := range w.times {
			fmt.Printf("ZZSCOPES %s: %s\n", at.name, w.texts(`select string_agg(format('%s %s asks, %s in the 72 hours before', what, total, recent), '; ') from (
				select 'largest project' as what, count(*) as total, count(*) filter (where a.created_at >= $1::timestamptz - interval '72 hours') as recent
				from public.asks a join public.issues i on i.key = a.issue_key where i.project_key = $2 and a.created_at <= $1
				union all select 'small project', count(*), count(*) filter (where a.created_at >= $1::timestamptz - interval '72 hours')
				from public.asks a join public.issues i on i.key = a.issue_key where i.project_key = $3 and a.created_at <= $1
				union all select 'agent', count(*), count(*) filter (where a.created_at >= $1::timestamptz - interval '72 hours')
				from public.asks a where a.author->>'id' = $4 and a.created_at <= $1) x`, at.at, w.project, small, agents[0])[0])
		}
	} else {
		place.Finish = []zzTarget{
			{"comments of the largest issue", "/api/v1/issues/" + w.key + "/comments", 1000},
			{"answers of the busiest agent", "/api/v1/agents/" + w.session + "/answers", 1000},
		}
		sessions := w.texts(`select distinct corpus.session(n) from generate_series(1, 60) n order by 1 limit 25`)
		target("answers", "/api/v1/agents/", sessions, "/answers")
		target("messages", "/api/v1/issues/", append(issues[:min(10, len(issues))], w.key), "/messages")
	}
	target("comments", "/api/v1/issues/", issues, "/comments")
	target("open asks", "/api/v1/asks/open?project=", projects, "")
	target("open asks since", "/api/v1/asks/open?project=", projects, since)
	target("open asks of an agent", "/api/v1/asks/open?author_session=", agents, "")
	target("open asks of an agent since", "/api/v1/asks/open?author_session=", agents, since)
	fmt.Printf("ZZCORPUS %s: %s\n", os.Getenv("ZZ_WORLD"), w.texts(`select format('%s events, %s issues, %s asks (%s in the largest project %s, %s of those open), %s comments, %s attempts of mentions, %s of messages; the largest issue %s has %s comments',
		(select count(*) from public.events), (select count(*) from public.issues), (select count(*) from public.asks),
		(select count(*) from public.asks a join public.issues i on i.key = a.issue_key where i.project_key = $1), $1::text,
		(select count(*) from public.asks a join public.issues i on i.key = a.issue_key where i.project_key = $1 and a.state = 'open'),
		(select count(*) from public.comments), (select count(*) from public.comment_deliveries), (select count(*) from public.message_deliveries),
		$2::text, (select count(*) from public.comments where issue_key = $2))`, w.project, w.key)[0])
	w.exec("vacuum analyze")
	text, err := json.Marshal(place)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("ZZ_PLACE"), text, 0o644); err != nil {
		t.Fatal(err)
	}
	config := w.database.Pool.Config().ConnConfig.Copy()
	built := config.Database
	w.database.Pool.Close()
	config.Database = "postgres"
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	for _, statement := range []string{
		"select pg_terminate_backend(pid) from pg_stat_activity where datname = '" + built + "'",
		"alter database " + pgx.Identifier{built}.Sanitize() + " rename to " + pgx.Identifier{zzKept()}.Sanitize(),
		"create database " + pgx.Identifier{built}.Sanitize(),
	} {
		if _, err := conn.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	fmt.Println("ZZKEPT", zzKept())
}

func zzOpenKept(t *testing.T) (*store.Store, zzPlace) {
	t.Helper()
	text, err := os.ReadFile(os.Getenv("ZZ_PLACE"))
	if err != nil {
		t.Fatal(err)
	}
	var place zzPlace
	if err := json.Unmarshal(text, &place); err != nil {
		t.Fatal(err)
	}
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) { config.ConnConfig.Database = zzKept() })
	return database, place
}

func TestZZMigrate(t *testing.T) {
	database, _ := zzOpenKept(t)
	w := &zzWorld{t: t, database: database, started: time.Now()}
	for _, step := range []struct {
		name string
		run  func() error
	}{
		{"events_message_copy", func() error { return database.MigrateThrough(t.Context(), 20261225233023) }},
		{"events_comment_receipts", func() error { return database.Migrate(t.Context()) }},
	} {
		begun := time.Now()
		if err := step.run(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		fmt.Printf("ZZINDEX %s: migrated in %.1f s; %s\n", step.name, time.Since(begun).Seconds(),
			w.texts(`select format('%s, %s bytes, %s entries, valid %s', c.relname, pg_relation_size(c.oid), c.reltuples::bigint, i.indisvalid)
				from pg_class c join pg_index i on i.indexrelid = c.oid where c.relname = $1`, step.name))
	}
	w.exec("vacuum analyze public.events")
}

type zzClock struct {
	inner slog.Handler
	last  *zzRequest
}

type zzRequest struct{ server, logged time.Duration }

func (z zzClock) Enabled(ctx context.Context, level slog.Level) bool {
	return z.inner.Enabled(ctx, level)
}
func (z zzClock) WithAttrs(attrs []slog.Attr) slog.Handler {
	return zzClock{z.inner.WithAttrs(attrs), z.last}
}
func (z zzClock) WithGroup(name string) slog.Handler { return zzClock{z.inner.WithGroup(name), z.last} }
func (z zzClock) Handle(ctx context.Context, record slog.Record) error {
	begun := time.Now()
	err := z.inner.Handle(ctx, record)
	z.last.logged += time.Since(begun)
	record.Attrs(func(attr slog.Attr) bool {
		if attr.Key == "elapsed_ms" {
			z.last.server = time.Duration(attr.Value.Int64()) * time.Millisecond
		}
		return true
	})
	return err
}

func zzStalls(t *testing.T) func() time.Duration {
	t.Helper()
	file, err := os.CreateTemp("/dev/shm", "zz")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	last, longest, done := time.Now(), time.Duration(0), make(chan struct{})
	go func() {
		defer func() { _ = file.Close(); _ = os.Remove(file.Name()) }()
		for {
			select {
			case <-done:
				return
			case <-time.After(2 * time.Millisecond):
			}
			_, _ = file.WriteAt([]byte("one line of the size of a request's\n"), 0)
			mu.Lock()
			longest, last = max(longest, time.Since(last)), time.Now()
			mu.Unlock()
		}
	}()
	t.Cleanup(func() { close(done) })
	return func() time.Duration {
		mu.Lock()
		defer mu.Unlock()
		took := max(longest, time.Since(last))
		longest = 0
		return took
	}
}

func TestZZRead(t *testing.T) {
	database, place := zzOpenKept(t)
	w := &zzWorld{t: t, database: database, started: time.Now()}
	last := &zzRequest{}
	logger := slog.New(zzClock{slog.NewTextHandler(t.Output(), nil), last})
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, cutStatementBound: pastTheRun, logger: logger})
	step, only := os.Getenv("ZZ_STEP"), os.Getenv("ZZ_ONLY")
	out, err := os.Create(os.Getenv("ZZ_ANSWERS"))
	if err != nil {
		t.Fatal(err)
	}
	zipped := gzip.NewWriter(out)
	lines := json.NewEncoder(zipped)
	keep := func(name, at, target, answer string) {
		if err := lines.Encode(map[string]string{"name": name, "at": at, "target": target, "answer": answer}); err != nil {
			t.Fatal(err)
		}
	}
	stalled := zzStalls(t)
	waits, beyond := 0, time.Duration(0)
	ask := func(target zzTarget, at zzPlaceTime) (caller, server time.Duration, answer string) {
		*last = zzRequest{server: -1}
		stalled()
		path := strings.ReplaceAll(target.Target, "THREE_DAYS_BEFORE", url.QueryEscape(at.At.UTC().Add(-72*time.Hour).Format(time.RFC3339)))
		caller, answer = w.ask(handler, path, at.At)
		if last.server < 0 {
			t.Fatalf("%s wrote no request line", path)
		}
		if more := caller - last.server - time.Millisecond; more > 30*time.Millisecond {
			waits, beyond = waits+1, max(beyond, more)
			fmt.Printf("ZZWAIT %s %s: the caller %.0f ms, the server %.0f, so %.0f more; writing the log line %.0f; the longest stall of a writer to memory %.0f\n",
				target.Name, at.Name, zzMS(caller), zzMS(last.server), zzMS(more), zzMS(last.logged), zzMS(stalled()))
		}
		return caller, last.server, answer
	}
	for _, target := range place.Finish {
		if only != "" && !strings.Contains(target.Target, only) {
			continue
		}
		for _, at := range place.Times {
			first, firstServer, answer := ask(target, at)
			keep(target.Name, at.Name, target.Target, answer)
			turns := 20
			if step == "base" {
				turns = 5
				if first > 5*time.Second {
					turns = 1
				}
			}
			callers, servers := []time.Duration{}, []time.Duration{}
			for range turns {
				caller, server, same := ask(target, at)
				if same != answer {
					t.Errorf("%s at %s: two reads answer differently", target.Name, at.Name)
				}
				callers, servers = append(callers, caller), append(servers, server)
			}
			slices.Sort(callers)
			slices.Sort(servers)
			of := func(took []time.Duration) string {
				return fmt.Sprintf("median %.0f, 19th of 20 %.0f, slowest %.0f", zzMS(took[len(took)/2]), zzMS(took[max(0, len(took)-2)]), zzMS(took[len(took)-1]))
			}
			fmt.Printf("ZZFINISH %-5s %-34s %-6s %.3s %7d bytes | server ms: %s of %d (first %.0f) | caller ms: %s (first %.0f)\n",
				step, target.Name, at.Name, answer, len(answer), of(servers), len(servers), zzMS(firstServer), of(callers), zzMS(first))
		}
	}
	if os.Getenv("ZZ_OTHERS") != "" {
		kinds := map[string][]time.Duration{}
		for _, target := range place.Others {
			if only != "" && !strings.Contains(target.Target, only) {
				continue
			}
			for _, at := range place.Times {
				_, server, answer := ask(target, at)
				keep(target.Name, at.Name, target.Target, answer)
				kind := strings.TrimSpace(target.Name[:strings.LastIndex(target.Name, " ")]) + ", " + at.Name
				kinds[kind] = append(kinds[kind], server)
			}
		}
		for _, kind := range slices.Sorted(maps.Keys(kinds)) {
			took := kinds[kind]
			slices.Sort(took)
			fmt.Printf("ZZOTHERS %-5s %-44s %d reads once, server ms: median %.0f, slowest %.0f\n", step, kind, len(took), zzMS(took[len(took)/2]), zzMS(took[len(took)-1]))
		}
	}
	fmt.Printf("ZZWAITS %s: the caller waited over 30 ms longer than the server took %d times, at most %.0f ms\n", step, waits, zzMS(beyond))
	w.stage(step + " read")
	if err := zipped.Close(); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestZZChangeOneReceipt(t *testing.T) {
	database, place := zzOpenKept(t)
	w := &zzWorld{t: t, database: database, started: time.Now()}
	fmt.Println("ZZCHANGED", w.texts(`update public.events set payload = payload || '{"state": "failed", "error": "changed between the reads"}'
		where id = (select min(id) from public.events where type = 'comment.delivery' and issue_key = $1) returning id || ' ' || (payload->>'comment_id')`, place.Key))
}

func zzMS(took time.Duration) float64 { return float64(took.Microseconds()) / 1000 }
