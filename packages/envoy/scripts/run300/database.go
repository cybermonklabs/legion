package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	poolName  = "run300"
	watchName = "run300-watch"

	stampFile = "/sys/fs/cgroup/cpu.stat"
)

type project struct {
	key  string
	rows float64
	keys []string
}

type modelName struct {
	host, deployment string
}

func (m modelName) identity() string { return "azure:" + m.host + "/" + m.deployment }

type database struct {
	conn     *pgx.Conn
	projects []*project
	noUsage  string
}

func openDatabase(ctx context.Context) (*database, error) {
	config, err := pgx.ParseConfig(os.Getenv("DATABASE_URL"))
	if err != nil {
		return nil, errors.New("DATABASE_URL has a form that cannot be read")
	}
	config.RuntimeParams["application_name"] = watchName
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("the database does not answer: %w", err)
	}
	return &database{conn: conn}, nil
}

func (db *database) reopen(ctx context.Context) (err error) {
	if db.conn.IsClosed() {
		db.conn, err = pgx.ConnectConfig(ctx, db.conn.Config())
	}
	return err
}

func (db *database) close() { _ = db.conn.Close(context.Background()) }

func (db *database) check(ctx context.Context) (modelName, error) {
	var model modelName
	var done bool
	if err := db.conn.QueryRow(ctx, `select done from public.meaning_vectors_fill`).Scan(&done); err != nil {
		return model, refuse(exitDatabase, "meaning_vectors_fill cannot be read: %v", err)
	}
	if !done {
		return model, refuse(exitDatabase, "meaning_vectors is not filled: meaning_vectors_fill.done is false, so the server would read it in no form")
	}
	var graphs, invalid, old int
	if err := db.conn.QueryRow(ctx, `
		select count(*) filter (where m.relname like 'meaning_vectors_p_%' and a.amname = 'hnsw'),
		       count(*) filter (where not i.indisvalid),
		       count(*) filter (where c.relname in ('embeddings_cosine_issue', 'embeddings_cosine_ask_part') and i.indisvalid)
		  from pg_index i join pg_class c on c.oid = i.indexrelid join pg_class m on m.oid = i.indrelid join pg_am a on a.oid = c.relam
		 where m.relnamespace = 'public'::regnamespace and (m.relname like 'meaning_vectors%' or m.relname = 'embeddings')`).Scan(&graphs, &invalid, &old); err != nil {
		return model, err
	}
	if graphs == 0 || invalid > 0 || old < 2 {
		return model, refuse(exitDatabase, "the indexes are not ready: %d graphs of meaning_vectors, %d indexes not valid, %d of the 2 graphs of embeddings", graphs, invalid, old)
	}
	rows, err := db.conn.Query(ctx, `
		select p.key, greatest(c.reltuples, 0)::float8
		  from public.projects p join pg_class c on c.relnamespace = 'public'::regnamespace and c.relname = public.meaning_vectors_partition_name(p.key)
		 where exists (select 1 from public.issues i where i.project_key = p.key)
		 order by 2 desc, 1`)
	if err != nil {
		return model, err
	}
	if db.projects, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (*project, error) {
		one := &project{}
		return one, row.Scan(&one.key, &one.rows)
	}); err != nil {
		return model, err
	}
	total := 0.0
	for _, one := range db.projects {
		total += one.rows
		if one.keys, err = db.strings(ctx, `select key from public.issues where project_key = $1 order by md5(key) limit 400`, one.key); err != nil {
			return model, err
		}
	}
	if total == 0 {
		return model, refuse(exitDatabase, "meaning_vectors holds no counted row: run analyze")
	}
	say("database: about %.0f rows of meaning_vectors in %d projects, %.0f%% of them in the largest, %d graphs, all valid", total, len(db.projects), 100*db.projects[0].rows/total, graphs)
	if err := db.conn.QueryRow(ctx, `select pg_read_file($1)`, stampFile).Scan(new(string)); err != nil {
		db.noUsage = err.Error()
		say("WARNING: no processor time of the database: the login may not read %s (%v)", stampFile, err)
	}
	return db.model(ctx)
}

func (db *database) model(ctx context.Context) (modelName, error) {
	identity := ""
	endpoint, deployment := os.Getenv("DISPATCH_AZURE_EMBED_ENDPOINT"), os.Getenv("DISPATCH_AZURE_EMBED_DEPLOYMENT")
	if endpoint != "" && deployment != "" {
		where, err := url.Parse(endpoint)
		if err != nil || where.Hostname() == "" {
			return modelName{}, refuse(exitUsage, "DISPATCH_AZURE_EMBED_ENDPOINT is no address")
		}
		identity = "azure:" + where.Host + "/" + deployment
	}
	counts := map[string]int{}
	for _, one := range db.projects {
		models, err := db.strings(ctx, `select e.model from public.embeddings e where e.kind = 'issue' and e.id = any($1) and e.embedding is not null and e.model is not null`, one.keys)
		if err != nil {
			return modelName{}, err
		}
		for _, model := range models {
			counts[model]++
		}
	}
	if identity == "" {
		for model, count := range counts {
			if count > counts[identity] {
				identity = model
			}
		}
	}
	host, deployment, ok := strings.Cut(strings.TrimPrefix(identity, "azure:"), "/")
	if counts[identity] == 0 || !ok || !strings.HasPrefix(identity, "azure:") {
		return modelName{}, refuse(exitDatabase, "the stored vectors of issues are not of the model that the server would ask: set DISPATCH_AZURE_EMBED_ENDPOINT and DISPATCH_AZURE_EMBED_DEPLOYMENT to those of the stored vectors, or set neither")
	}
	return modelName{host, deployment}, nil
}

func (db *database) strings(ctx context.Context, statement string, args ...any) ([]string, error) {
	rows, err := db.conn.Query(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (db *database) fill(ctx context.Context, searches []*search, model modelName, cosine float64) (map[string][]float32, error) {
	random := rand.New(rand.NewPCG(300, 2027))
	total := 0.0
	for _, one := range db.projects {
		total += one.rows
	}
	draw := func() *project {
		at := random.Float64() * total
		for _, one := range db.projects {
			if at -= one.rows; at < 0 {
				return one
			}
		}
		return db.projects[0]
	}
	var since time.Time
	if err := db.conn.QueryRow(ctx, `select coalesce(percentile_disc(0.5) within group (order by updated_at), now()) from public.issues`).Scan(&since); err != nil {
		return nil, err
	}
	vectors := map[string][]float32{}
	inLargest := 0
	for _, one := range searches {
		home := draw()
		if one.Scope == "one" {
			one.project = home.key
			if home == db.projects[0] {
				inLargest++
			}
		}
		one.text = one.Q
		if rest, ok := strings.CutPrefix(one.Q, "@-"); ok {
			number, after, _ := strings.Cut(rest, " ")
			n, err := strconv.Atoi(number)
			if err != nil {
				return nil, refuse(exitUsage, "search %d has no number after @-", one.N)
			}
			one.text = home.keys[n%len(home.keys)] + " " + after
		}
		if one.Narrow == "since" {
			one.since = since.UTC().Format(time.RFC3339)
		}
		vector, err := db.vector(ctx, random, home, model, cosine)
		if err != nil {
			return nil, err
		}
		vectors[one.text] = vector
	}
	for n := range warmTexts {
		vector, err := db.vector(ctx, random, draw(), model, cosine)
		if err != nil {
			return nil, err
		}
		vectors[warmText(searches, n)] = vector
	}
	say("searches: %d in one project (%d of them in the largest), the others in every project; each vector at a cosine of %.2f to a stored one", countOf(searches, func(one *search) bool { return one.Scope == "one" }), inLargest, cosine)
	return vectors, nil
}

func countOf(searches []*search, is func(*search) bool) (n int) {
	for _, one := range searches {
		if is(one) {
			n++
		}
	}
	return n
}

func (db *database) vector(ctx context.Context, random *rand.Rand, home *project, model modelName, cosine float64) ([]float32, error) {
	for range 200 {
		var text string
		err := db.conn.QueryRow(ctx, `select e.embedding::text from public.embeddings e where e.kind = 'issue' and e.id = $1 and e.model = $2 and e.embedding is not null`,
			home.keys[random.IntN(len(home.keys))], model.identity()).Scan(&text)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var stored []float64
		for _, number := range strings.Split(strings.Trim(text, "[]"), ",") {
			value, err := strconv.ParseFloat(number, 64)
			if err != nil {
				return nil, errors.New("a stored vector cannot be read")
			}
			stored = append(stored, value)
		}
		return beside(random, stored, cosine), nil
	}
	return nil, refuse(exitDatabase, "200 draws of an issue of one project found none with a stored vector")
}

func beside(random *rand.Rand, stored []float64, cosine float64) []float32 {
	dot := func(a, b []float64) (sum float64) {
		for i := range a {
			sum += a[i] * b[i]
		}
		return sum
	}
	unit := func(v []float64) {
		length := math.Sqrt(dot(v, v))
		for i := range v {
			v[i] /= length
		}
	}
	unit(stored)
	apart := make([]float64, len(stored))
	for i := range apart {
		apart[i] = random.NormFloat64()
	}
	along := dot(apart, stored)
	for i := range apart {
		apart[i] -= along * stored[i]
	}
	unit(apart)
	vector := make([]float32, len(stored))
	for i := range vector {
		vector[i] = float32(cosine*stored[i] + math.Sqrt(1-cosine*cosine)*apart[i])
	}
	return vector
}

func (db *database) tables(ctx context.Context) (map[string][3]int64, error) {
	rows, err := db.conn.Query(ctx, `select case when relname like 'meaning_vectors_p_%' then 'meaning_vectors_p_*' else relname end, sum(n_tup_ins)::bigint, sum(n_tup_upd)::bigint, sum(n_tup_del)::bigint
		from pg_stat_user_tables where schemaname = 'public' group by 1`)
	if err != nil {
		return nil, err
	}
	out := map[string][3]int64{}
	var name string
	var n [3]int64
	_, err = pgx.ForEachRow(rows, []any{&name, &n[0], &n[1], &n[2]}, func() error { out[name] = n; return nil })
	return out, err
}

func changes(before, after map[string][3]int64) []string {
	var lines []string
	for _, name := range slices.Sorted(maps.Keys(after)) {
		was, is := before[name], after[name]
		if was != is {
			lines = append(lines, fmt.Sprintf("%s %d %d %d", name, is[0]-was[0], is[1]-was[1], is[2]-was[2]))
		}
	}
	return lines
}

func (db *database) indexReads(ctx context.Context) (map[string]int64, error) {
	rows, err := db.conn.Query(ctx, `
		select case when indexrelname like 'embeddings_cosine_%' then indexrelname else 'meaning_vectors ' || substring(indexrelname from '_(issue|ask|message|document|comment)_hnsw$') end, sum(idx_scan)::bigint
		  from pg_stat_user_indexes
		 where indexrelname in ('embeddings_cosine_issue', 'embeddings_cosine_ask_part') or relname like 'meaning_vectors_p_%' and indexrelname ~ '_(issue|ask|message|document|comment)_hnsw$'
		 group by 1`)
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	var name string
	var n int64
	_, err = pgx.ForEachRow(rows, []any{&name, &n}, func() error { out[name] = n; return nil })
	return out, err
}

func (db *database) usage(ctx context.Context) time.Duration {
	if db.noUsage != "" {
		return -1
	}
	var used int64
	if err := db.conn.QueryRow(ctx, `select substring(pg_read_file($1) from 'usage_usec (\d+)')::bigint`, stampFile).Scan(&used); err != nil {
		return -1
	}
	return time.Duration(used) * time.Microsecond
}

const ofMark = ` from public.search_records where client = $1 and searched_at > now() - interval '12 hours'`

func (db *database) records(ctx context.Context, mark string) (n int64) {
	if err := db.conn.QueryRow(ctx, `select count(*)`+ofMark, mark).Scan(&n); err != nil {
		return -1
	}
	return n
}

func (db *database) awaitRecords(ctx context.Context, mark string, sent int64) int64 {
	for until := time.Now().Add(35 * time.Second); ; time.Sleep(time.Second) {
		if n := db.records(ctx, mark); n >= sent || n < 0 || time.Now().After(until) {
			return n
		}
	}
}

func (db *database) deleteRecords(ctx context.Context, mark string) (int64, error) {
	ids, err := db.strings(ctx, `select id::text`+ofMark, mark)
	if err != nil {
		return 0, err
	}
	gone, err := db.conn.Exec(ctx, `delete from public.search_records where id = any($1::uuid[])`, ids)
	return gone.RowsAffected(), err
}

type record struct {
	ID, Shape, Status, Degraded, Cause string
	TotalUS                            int64
	Steps                              []struct {
		Name string `json:"name"`
		US   int64  `json:"us"`
	}
}

func (r *record) step(name string) (us int64) {
	for _, step := range r.Steps {
		if step.Name == name {
			us += step.US
		}
	}
	return us
}

func (db *database) readRecords(ctx context.Context, mark string) (map[string]*record, error) {
	rows, err := db.conn.Query(ctx, `select id::text, shape, status, coalesce(degraded, ''), coalesce(degraded_cause, ''), total_us, steps`+ofMark, mark)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*record, error) {
		one := &record{}
		return one, row.Scan(&one.ID, &one.Shape, &one.Status, &one.Degraded, &one.Cause, &one.TotalUS, &one.Steps)
	})
	out := map[string]*record{}
	for _, one := range list {
		out[one.ID] = one
	}
	return out, err
}

func orDash(text string) string { return cmp.Or(strings.Join(strings.Fields(text), "_"), "-") }
