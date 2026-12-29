package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const searchTermLimit = 5000
const searchKeyLimit = 5000

type searchKey struct {
	text    string
	class   int
	lexemes []string
}
type searchProjectPool struct {
	key   string
	items int64
	keys  [5][]searchKey
}
type searchPools struct {
	terms        [5][]string
	projects     []searchProjectPool
	total        int64
	source       string
	duration     time.Duration
	bytes        int64
	prepared     bool
	availability []searchAvailability
}

func loadSearchPools(ctx context.Context, conn *pgx.Conn, profile searchProfile) (*searchPools, error) {
	return loadSearchPoolsWithProgress(ctx, conn, profile, func(string) {})
}

func loadSearchPoolsWithProgress(ctx context.Context, conn *pgx.Conn, profile searchProfile, progress func(string)) (result *searchPools, err error) {
	started := time.Now()
	step := "begin snapshot"
	defer func() {
		if err != nil {
			err = fmt.Errorf("search preparation step %s: %w", step, err)
		}
	}()
	progress(step)
	ctx, cancel := context.WithTimeout(ctx, 45*time.Minute)
	defer cancel()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `set local work_mem='64MB'; set local statement_timeout='2700s'`); err != nil {
		return nil, err
	}
	p := &searchPools{}
	var kept bool
	if err := tx.QueryRow(ctx, `select to_regclass('public.search_word_counts') is not null and to_regclass('public.search_word_projects') is not null`).Scan(&kept); err != nil {
		return nil, err
	}
	if kept {
		if err := tx.QueryRow(ctx, `select not exists(select from public.search_word_projects where listed) and coalesce((select bool_and(done) from public.search_items_fill),false)`).Scan(&kept); err != nil {
			return nil, err
		}
	}
	counts := `select w.word, sum(w.items)::bigint as items from public.search_word_counts w group by w.word`
	step = "read kept word counts"
	if !kept {
		step = "count search_items once"
	}
	progress(step)
	p.source = "search_word_counts summed over all projects"
	if !kept {
		counts = `select w.word,count(*)::bigint as items from public.search_items s cross join lateral unnest(tsvector_to_array(s.search)) w(word) where s.project_key is not null group by w.word`
		p.source = "one bounded count of search_items vectors; kept word counts absent or incomplete"
	}
	if _, err := tx.Exec(ctx, `create temporary table loadtest_search_words on commit drop as `+counts); err != nil {
		return nil, fmt.Errorf("count search words: %w", err)
	}
	if _, err := tx.Exec(ctx, `create unique index on loadtest_search_words(word)`); err != nil {
		return nil, err
	}
	step = "read project item counts"
	progress(step)
	projectCounts := `select p.key,coalesce(w.items,0)::bigint from public.projects p left join public.search_word_projects w on w.project_key=p.key order by p.key`
	if !kept {
		projectCounts = `select p.key,count(s.id)::bigint from public.projects p left join public.search_items s on s.project_key=p.key and length(s.search)>0 group by p.key order by p.key`
	}
	rows, err := tx.Query(ctx, projectCounts)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var project searchProjectPool
		if err := rows.Scan(&project.key, &project.items); err != nil {
			rows.Close()
			return nil, err
		}
		p.total += project.items
		p.projects = append(p.projects, project)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if p.total == 0 {
		return nil, fmt.Errorf("the copy has no indexed item holding a lexeme")
	}
	for class := 1; class <= 5; class++ {
		step = fmt.Sprintf("pick lexemes for class %d", class)
		progress(step)
		lower, upper := 0.0, math.Inf(1)
		if class > 1 {
			lower = profile.Limits[class-2]
		}
		if class < 5 {
			upper = profile.Limits[class-1]
		}
		rows, err := tx.Query(ctx, `select word from loadtest_search_words where items::float8/$1 >= $2 and items::float8/$1 < $3 and word ~ '^[a-z]+$' and tsvector_to_array(to_tsvector('pg_catalog.english',word))=array[word] and numnode(plainto_tsquery('pg_catalog.english',word))=1 order by md5(word),word limit $4`, p.total, lower, upper, searchTermLimit)
		if err != nil {
			return nil, err
		}
		terms, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, err
		}
		p.terms[class-1] = terms
		for _, term := range terms {
			p.bytes += int64(16 + len(term))
		}
	}
	for i := range p.projects {
		step = fmt.Sprintf("pick real issue keys for project %d of %d", i+1, len(p.projects))
		progress(step)
		project := &p.projects[i]
		rows, err := tx.Query(ctx, `with measured as (
   select i.key,i.number,tsvector_to_array(to_tsvector('pg_catalog.english',i.key)) lexemes,
    coalesce((select max(w.items) from unnest(tsvector_to_array(to_tsvector('pg_catalog.english',i.key))) l(word) join loadtest_search_words w using(word)),0)::bigint items
   from public.issues i where i.project_key=$1
  ), classified as (
   select *,1+(items::float8/$2 >= $3)::int+(items::float8/$2 >= $4)::int+(items::float8/$2 >= $5)::int+(items::float8/$2 >= $6)::int class from measured
  ), ranked as (
   select *,row_number()over(partition by class order by md5(key),key) at from classified
  ) select key,lexemes,items from ranked where at<=$7 order by class,at`, project.key, p.total, profile.Limits[0], profile.Limits[1], profile.Limits[2], profile.Limits[3], searchKeyLimit)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var key searchKey
			var items int64
			if err := rows.Scan(&key.text, &key.lexemes, &items); err != nil {
				rows.Close()
				return nil, err
			}
			key.class = profile.class(items, p.total)
			project.keys[key.class-1] = append(project.keys[key.class-1], key)
			p.bytes += int64(48 + len(key.text))
			for _, lexeme := range key.lexemes {
				p.bytes += int64(16 + len(lexeme))
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		p.bytes += int64(176 + len(project.key))
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	p.duration = time.Since(started)
	return p, nil
}

func (p *searchPools) projectMatch(size searchProjectWeight) []int {
	var share float64
	if err := json.Unmarshal(size.Size, &share); err == nil {
		best := math.Inf(1)
		var out []int
		for i, project := range p.projects {
			if project.items == 0 {
				continue
			}
			distance := math.Abs(float64(project.items)/float64(p.total) - share)
			if distance < best-1e-12 {
				best = distance
				out = []int{i}
			} else if math.Abs(distance-best) < 1e-12 {
				out = append(out, i)
			}
		}
		return out
	}
	var out []int
	zero := strings.HasPrefix(string(size.Size), `"no item`)
	for i, project := range p.projects {
		if zero && project.items == 0 || !zero && project.items > 0 && float64(project.items)/float64(p.total) < .02 {
			out = append(out, i)
		}
	}
	return out
}

func (p *searchPools) nearestProject(size searchProjectWeight) []int {
	target := 0.0
	if err := json.Unmarshal(size.Size, &target); err != nil {
		switch {
		case strings.HasPrefix(string(size.Size), `"under`):
			target = .01
		case strings.HasPrefix(string(size.Size), `"no item`):
			target = 0
		default:
			return nil
		}
	}
	best := math.Inf(1)
	var out []int
	for i, project := range p.projects {
		if target > 0 && project.items == 0 {
			continue
		}
		share := float64(project.items) / float64(p.total)
		distance := math.Abs(share - target)
		if distance < best-1e-12 {
			best = distance
			out = []int{i}
		} else if math.Abs(distance-best) < 1e-12 {
			if len(out) > 0 && project.items > p.projects[out[0]].items {
				out = []int{i}
			} else if len(out) > 0 && project.items == p.projects[out[0]].items {
				out = append(out, i)
			}
		}
	}
	return out
}
