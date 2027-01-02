package main

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	searchWordClasses  = 5
	searchPoolLimit    = 5000
	searchPrepareBound = 45 * time.Minute
)

type searchKey struct {
	Text    string
	Class   int
	Lexemes []string
}

type searchProjectPool struct {
	Key       string
	Items     int64
	Keys      [searchWordClasses][]searchKey
	KeyCounts [searchWordClasses]int64
}

type searchPools struct {
	Terms        [searchWordClasses][]string
	QuotedTerms  [searchWordClasses][]string
	Phrases      []searchPhrase
	PhraseItems  int64
	Projects     []searchProjectPool
	Items        int64
	Source       string
	PreparationS float64
	Bytes        int64
	prepared     bool
	availability []searchAvailability
}

func loadSearchPools(ctx context.Context, conn *pgx.Conn, profile searchProfile, progress func(step string)) (_ *searchPools, err error) {
	started, step := time.Now(), ""
	begin := func(next string) {
		step = next
		progress(next)
	}
	defer func() {
		if err != nil {
			err = fmt.Errorf("search text preparation stopped at %q, %s into its bound of %s: %w", step, time.Since(started).Round(time.Second), searchPrepareBound, err)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, searchPrepareBound)
	defer cancel()
	begin("open a snapshot of the copy")
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, fmt.Sprintf(`set local work_mem = '512MB'; set local maintenance_work_mem = '1GB';
		set local max_parallel_workers_per_gather = 8; set local statement_timeout = %d`, searchPrepareBound.Milliseconds())); err != nil {
		return nil, err
	}
	kept, err := searchCountsComplete(ctx, tx)
	if err != nil {
		return nil, err
	}
	p := &searchPools{Source: "the server's kept counts, search_word_counts summed over all projects"}
	words := `select word, sum(items)::bigint items from public.search_word_counts group by word`
	items := `select p.key, coalesce(w.items, 0)::bigint from public.projects p left join public.search_word_projects w on w.project_key = p.key order by p.key`
	if !kept {
		p.Source = "a count of search_items in the preparation, as the server's kept counts are absent or not complete"
		words = `select w.word, count(*) items from public.search_items s cross join lateral unnest(tsvector_to_array(s.search)) w(word)
			where s.project_key is not null group by w.word`
		items = `select p.key, count(s.id) from public.projects p left join public.search_items s on s.project_key = p.key and length(s.search) > 0 group by p.key order by p.key`
	}
	begin("count the items of each word")
	for _, statement := range []string{
		`create temporary table loadtest_search_words on commit drop as ` + words,
		`analyze loadtest_search_words`,
		`create temporary table loadtest_key_words on commit drop as
			select w.word, w.items from loadtest_search_words w where w.word in (
				select l.word from public.issues i cross join lateral unnest(tsvector_to_array(to_tsvector('pg_catalog.english', i.key))) l(word))`,
		`create unique index on loadtest_key_words(word)`,
		`analyze loadtest_key_words`,
		`create temporary table loadtest_plain_words on commit drop as
			select w.word, w.items from loadtest_search_words w
			where w.word ~ '^[a-z]+$' and tsvector_to_array(to_tsvector('pg_catalog.english', w.word)) = array[w.word]`,
		`analyze loadtest_plain_words`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return nil, err
		}
	}
	begin("count the items of each project")
	if err := p.countProjects(ctx, tx, items); err != nil {
		return nil, err
	}
	begin("pick words of each class")
	if err := p.pickTerms(ctx, tx, profile.Limits, &p.Terms); err != nil {
		return nil, err
	}
	for i := range p.Projects {
		begin(fmt.Sprintf("pick issue keys of project %d of %d", i+1, len(p.Projects)))
		if err := p.pickKeys(ctx, tx, profile, &p.Projects[i]); err != nil {
			return nil, err
		}
	}
	if profile.Quotes != nil {
		if err := p.pickTerms(ctx, tx, profile.Quotes.Limits, &p.QuotedTerms); err != nil {
			return nil, err
		}
		if err := p.pickPhrases(ctx, tx, profile, begin); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	p.PreparationS = time.Since(started).Seconds()
	return p, nil
}

func searchCountsComplete(ctx context.Context, tx pgx.Tx) (bool, error) {
	var complete, hasFill bool
	if err := tx.QueryRow(ctx, `select to_regclass('public.search_word_counts') is not null
		and to_regclass('public.search_word_projects') is not null,
		to_regclass('public.search_items_fill') is not null`).Scan(&complete, &hasFill); err != nil || !complete {
		return false, err
	}
	query := `select not exists (select from public.search_word_projects where listed)`
	if hasFill {
		query += ` and coalesce((select bool_and(done) from public.search_items_fill), false)`
	}
	err := tx.QueryRow(ctx, query).Scan(&complete)
	return complete, err
}

func (p *searchPools) countProjects(ctx context.Context, tx pgx.Tx, query string) error {
	rows, err := tx.Query(ctx, query)
	if err != nil {
		return err
	}
	var key string
	var items int64
	if _, err := pgx.ForEachRow(rows, []any{&key, &items}, func() error {
		p.Items += items
		if key != probeProjectA && key != probeProjectB {
			p.Projects = append(p.Projects, searchProjectPool{Key: key, Items: items})
			p.Bytes += int64(216 + len(key))
		}
		return nil
	}); err != nil {
		return err
	}
	if p.Items == 0 {
		return fmt.Errorf("the copy has no indexed item that holds a word")
	}
	return nil
}

func (p *searchPools) pickTerms(ctx context.Context, tx pgx.Tx, limits []float64, terms *[searchWordClasses][]string) error {
	rows, err := tx.Query(ctx, `with classed as (
		select word, width_bucket(items::float8 / $1::float8, $2::float8[]) + 1 as class from loadtest_plain_words
	), ranked as (
		select word, class, row_number() over (partition by class order by md5(word), word) as at from classed
	)
	select word, class from ranked where at <= $3 order by class, at`, p.Items, limits, searchPoolLimit)
	if err != nil {
		return err
	}
	var word string
	var class int
	_, err = pgx.ForEachRow(rows, []any{&word, &class}, func() error {
		terms[class-1] = append(terms[class-1], word)
		p.Bytes += int64(16 + len(word))
		return nil
	})
	return err
}

func (p *searchPools) pickKeys(ctx context.Context, tx pgx.Tx, profile searchProfile, project *searchProjectPool) error {
	rows, err := tx.Query(ctx, `with measured as (
		select i.key, array_agg(l.word order by l.word) as lexemes, coalesce(max(w.items), 0) as items
		from public.issues i
		cross join lateral unnest(tsvector_to_array(to_tsvector('pg_catalog.english', i.key))) l(word)
		left join loadtest_key_words w on w.word = l.word
		where i.project_key = $1 group by i.key
	), classed as (
		select key, lexemes, width_bucket(items::float8 / $2::float8, $3::float8[]) + 1 as class from measured
	), ranked as (
		select key, lexemes, class, count(*) over (partition by class) as held,
			row_number() over (partition by class order by md5(key), key) as at
		from classed
	)
	select key, lexemes, class, held from ranked where at <= $4 order by class, at`, project.Key, p.Items, profile.Limits, searchPoolLimit)
	if err != nil {
		return err
	}
	var key searchKey
	var held int64
	_, err = pgx.ForEachRow(rows, []any{&key.Text, &key.Lexemes, &key.Class, &held}, func() error {
		kept := key
		kept.Lexemes = slices.Clone(key.Lexemes)
		project.Keys[key.Class-1] = append(project.Keys[key.Class-1], kept)
		project.KeyCounts[key.Class-1] = held
		p.Bytes += int64(48 + len(key.Text))
		for _, lexeme := range key.Lexemes {
			p.Bytes += int64(16 + len(lexeme))
		}
		return nil
	})
	return err
}

func (p *searchPools) key(r *rand.Rand, lightest, heaviest int) *searchKey {
	var held int64
	for i := range p.Projects {
		for class := lightest; class <= heaviest; class++ {
			held += p.Projects[i].KeyCounts[class-1]
		}
	}
	if held == 0 {
		return nil
	}
	at := r.Int64N(held)
	for i := range p.Projects {
		for class := lightest; class <= heaviest; class++ {
			if at < p.Projects[i].KeyCounts[class-1] {
				keys := p.Projects[i].Keys[class-1]
				return &keys[r.IntN(len(keys))]
			}
			at -= p.Projects[i].KeyCounts[class-1]
		}
	}
	return nil
}

func (p *searchPools) word(r *rand.Rand, class int, used []string) string {
	return unusedWord(r, p.Terms[class-1], used)
}

func unusedWord(r *rand.Rand, words, used []string) string {
	if len(words) == 0 {
		return ""
	}
	start := r.IntN(len(words))
	for i := range words {
		if word := words[(start+i)%len(words)]; !slices.Contains(used, word) {
			return word
		}
	}
	return ""
}

func (p *searchPools) projectMatch(size searchProjectWeight) []int {
	share, below, err := size.size()
	if err != nil {
		return nil
	}
	if share > 0 && !below {
		return p.nearestProject(size)
	}
	var out []int
	for i, project := range p.Projects {
		if share == 0 && project.Items == 0 || below && project.Items > 0 && p.itemShare(project) < share {
			out = append(out, i)
		}
	}
	return out
}

func (p *searchPools) nearestProject(size searchProjectWeight) []int {
	target, below, err := size.size()
	if err != nil {
		return nil
	}
	if below {
		target /= 2
	}
	nearest := math.Inf(1)
	var out []int
	for i, project := range p.Projects {
		if target > 0 && project.Items == 0 {
			continue
		}
		distance := math.Abs(p.itemShare(project) - target)
		tie := math.Abs(distance-nearest) < 1e-12
		switch {
		case !tie && distance < nearest, tie && project.Items > p.Projects[out[0]].Items:
			nearest, out = distance, []int{i}
		case tie && project.Items == p.Projects[out[0]].Items:
			out = append(out, i)
		}
	}
	return out
}

func (p *searchPools) itemShare(project searchProjectPool) float64 {
	return float64(project.Items) / float64(p.Items)
}
