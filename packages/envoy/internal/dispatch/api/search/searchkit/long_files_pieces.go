package searchkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/filetext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	longFilesCheckedFirst = 8
	longFilesCheckedMost  = 64
)

const longFilesTrimmedWindow = `regexp_replace(regexp_replace(w.text, case when w.n > 0 then '^[[:alnum:]_./@:-]+' else '^$' end, ''),
                                         case when w.ends then '^$' else '[[:alnum:]_./@:-]+$' end, '')`

func longFilesPieceOf(part string) string {
	return `(select k.piece
            from (select p.piece, substr(t.text, p.first_character, p.characters) as text
                    from file_text_pieces p
                   where p.artifact_id = c.artifact_id and p.number = c.number and ` + part + ` and p.words @> probe.words
                   order by p.piece offset 0) k
           where ` + longFilesMayHold("k.text", "probe.pattern") + `
             and exists (select from (select ` + store.FilePieceVectorSQL("k.text") + ` as words offset 0) v
                          where v.words @@ probe.query
                             or exists (select from unnest(v.words) as u(lexeme, positions, weights)
                                         where u.lexeme = any(probe.lexemes) and (cardinality(u.positions) >= 255 or u.positions[cardinality(u.positions)] = 16383))
                                and exists (select from (select g.n, substr(k.text, g.n * probe.most / 2 + 1, probe.most) as text,
                                                                (g.n + 2) * probe.most / 2 >= length(k.text) as ends
                                                           from generate_series(0, 2 * length(k.text) / probe.most) as g(n) offset 0) w
                                             where ` + longFilesMayHold("w.text", "probe.pattern") + `
                                               and ` + store.FilePieceVectorSQL(longFilesTrimmedWindow) + ` @@ probe.query))
           limit 1)`
}

var longFilesCheckSQL = `
with probe as materialized (
  select p.at::int - 1 as at, (p.value->>'query')::tsquery as query, p.value->>'pattern' as pattern, l.lexemes,
         array(select ` + store.FilePieceWordSQL("h.lexeme") + ` from unnest(l.lexemes) as h(lexeme)) as words,
         greatest(255 * (1 + (select min(length(h.lexeme)) from unnest(l.lexemes) as h(lexeme))), 4 * length(p.value->>'query')) as most
    from jsonb_array_elements($1::jsonb) with ordinality as p(value, at)
   cross join lateral (select array(select jsonb_array_elements_text(p.value->'lexemes')) as lexemes) l
)
select c.file, c.probe, ` + longFilesPieceOf("p.in_first_part") + `, ` + longFilesPieceOf("not p.in_first_part") + `
  from unnest($2::int[], $3::uuid[], $4::int[], $5::int[]) as c(file, artifact_id, number, probe)
  join probe on probe.at = c.probe
 cross join lateral (select f.text || '' as text from file_text f
                      where f.artifact_id = c.artifact_id and f.number = c.number and f.state = 'text' offset 0) t`

func (s *Server) checkLongFiles(ctx context.Context, query longFilesQuery, files []longFile, wanted int, deadline time.Time) (listed []longFile, more bool, err error) {
	for size := longFilesCheckedFirst; len(files) > 0; size = min(2*size, longFilesCheckedMost) {
		if len(listed) >= wanted {
			return listed, true, nil
		}
		batch := files[:min(size, len(files))]
		if err := readLongFiles(ctx, s.Deps.Store, time.Until(deadline), func(tx pgx.Tx) error { return checkLongFilePhrases(ctx, tx, query, batch) }); err != nil {
			return listed, false, err
		}
		for _, file := range batch {
			if query.lists(file.held) {
				listed = append(listed, file)
			}
		}
		files = files[len(batch):]
	}
	return listed, false, nil
}

type longFilesProbeRead struct {
	Query   string   `json:"query"`
	Pattern string   `json:"pattern"`
	Lexemes []string `json:"lexemes"`
}

func checkLongFilePhrases(ctx context.Context, tx pgx.Tx, query longFilesQuery, files []longFile) error {
	read := make([]longFilesProbeRead, len(query.probes))
	var of, numbers, probes []int
	var ids []string
	for probe, held := range query.probes {
		read[probe] = longFilesProbeRead{Query: held.query, Pattern: held.pattern, Lexemes: held.lexemes}
		for at, file := range files {
			if held.phrase && file.held.anywhere(probe) {
				of, ids, numbers, probes = append(of, at), append(ids, file.id), append(numbers, file.number), append(probes, probe)
				file.held.first[probe], file.held.behind[probe] = false, false
			}
		}
	}
	encoded, err := json.Marshal(read)
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, longFilesCheckSQL, string(encoded), of, ids, numbers, probes)
	if err != nil {
		return fmt.Errorf("read a phrase in the long files: %w", err)
	}
	var at, probe int
	var first, behind *int
	_, err = pgx.ForEachRow(rows, []any{&at, &probe, &first, &behind}, func() error {
		held := files[at].held
		held.first[probe], held.behind[probe] = first != nil, behind != nil
		if behind != nil {
			if files[at].phrases == nil {
				files[at].phrases = map[int]int{}
			}
			files[at].phrases[probe] = *behind
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("read a phrase in the long files: %w", err)
	}
	return nil
}

const longFilesKnownWeight = 1e-3

type longFilePlace struct {
	file              longFile
	first, characters int
	marked            string
	queries, patterns []string
	weights           []float64
}

var longFilesPlacesSQL = `
with wanted as materialized (
  select w.file, w.weight, w.piece, case when w.piece is null then array[` + store.FilePieceWordSQL("w.lexeme") + `] end as words
    from unnest($3::int[], $4::text[], $5::float8[], $6::int[]) as w(file, lexeme, weight, piece)
)
select c.file - 1, best.first_character, best.characters
  from unnest($1::uuid[], $2::int[]) with ordinality as c(artifact_id, number, file)
 cross join lateral (
       select p.first_character, p.characters
         from file_text_pieces p
        cross join lateral (select sum(w.weight) as weight from wanted w
                             where w.file = c.file - 1 and (w.piece = p.piece or p.words @> w.words)) held
        where p.artifact_id = c.artifact_id and p.number = c.number and not p.in_first_part and held.weight > 0
        order by held.weight desc, p.piece
        limit 1) best
 order by c.file`

func placeLongFiles(ctx context.Context, tx pgx.Tx, query longFilesQuery, files []longFile) ([]longFilePlace, error) {
	places := make([]longFilePlace, len(files))
	var ids, lexemes []string
	var numbers, of []int
	var weights []float64
	var pieces []*int
	for at, file := range files {
		places[at].file = file
		ids, numbers = append(ids, file.id), append(numbers, file.number)
		var marked []string
		for _, probe := range query.sought {
			if !file.held.behind[probe] {
				continue
			}
			weight := query.weight[probe]
			if file.held.added(probe) {
				marked = append(marked, "("+query.probes[probe].query+")")
			} else {
				weight *= longFilesKnownWeight
			}
			var piece *int
			if held, ok := file.phrases[probe]; ok {
				piece = &held
			}
			places[at].queries, places[at].patterns = append(places[at].queries, query.probes[probe].query), append(places[at].patterns, query.probes[probe].pattern)
			places[at].weights = append(places[at].weights, weight)
			of, lexemes, weights, pieces = append(of, at), append(lexemes, query.probes[probe].lexemes[0]), append(weights, weight), append(pieces, piece)
		}
		places[at].marked = strings.Join(marked, " | ")
	}
	rows, err := tx.Query(ctx, longFilesPlacesSQL, ids, numbers, of, lexemes, weights, pieces)
	if err != nil {
		return nil, fmt.Errorf("choose the passages of the long files: %w", err)
	}
	var at, first, characters int
	if _, err = pgx.ForEachRow(rows, []any{&at, &first, &characters}, func() error {
		places[at].first, places[at].characters = first, characters
		return nil
	}); err != nil {
		return nil, fmt.Errorf("choose the passages of the long files: %w", err)
	}
	return places, nil
}

var longFilesWindowWeight = `(select coalesce(sum(s.weight), 0) from (select ` + store.FilePieceVectorSQL("w.text") + ` as words offset 0) v, sought s where v.words @@ s.query)`

var longFilesPassageSQL = sync.OnceValue(func() string {
	return `
with q as materialized (select $4::tsquery as tsq),
sought as materialized (select s.query::tsquery as query, s.pattern, s.weight from unnest($8::text[], $9::text[], $10::float8[]) as s(query, pattern, weight)),
windows as materialized (
  select g.n, w.text, may.weight
    from (select substr(f.text, $6, $7) as text from file_text f
           where f.artifact_id = $1 and f.number = $2 and f.state = 'text' offset 0) piece
   cross join generate_series(0, (length(piece.text) - 1) / 1000) as g(n)
   cross join lateral (select substr(piece.text, g.n * 1000 + 1, 1300) as text offset 0) w
   cross join lateral (select coalesce(sum(s.weight), 0) as weight from sought s where ` + longFilesMayHold("w.text", "s.pattern") + `) may
),
src as materialized (
  select search_document_text(w.text) as text, 1 as window_start
    from (select read.best
            from (select max(array[held.weight, -w.n]) over likely_first as best, lead(w.weight) over likely_first as next
                    from (select * from windows order by weight desc, n) w
                   cross join lateral (select ` + longFilesWindowWeight + ` as weight offset 0) held
                  window likely_first as (order by w.weight desc, w.n rows unbounded preceding)) read
           where coalesce(read.best[1] >= read.next, true)
           limit 1) found
    join windows w on w.n = -found.best[2]
)
select a.issue_key, i.title, i.status, a.project_key, a.slug, a.name, a.is_primary,
       p.headline, p.text, p.start_sel, p.stop_sel, p.is_free, p.window_start, p.origin_text, p.origin_pieces,
       ` + searchPartsSelectSQL + `,
       coalesce((select v.size from artifact_versions v where v.artifact_id = a.id and v.number = $2), 0)
  from artifacts a
  left join issues i on i.key = a.issue_key
 cross join (select ` + searchHeadlineSelectSQL + `
          from q cross join src
` + searchSentinelLateralSQL + `         cross join (select null::text as text, null::text[] as pieces) origin) p
 where a.id = $1 and ` + longFilesReadable("$3", "$11")
})

func (s *Server) readLongFilesPage(ctx context.Context, search SearchParameters, query longFilesQuery, files []longFile) ([]displaymodel.SearchResult, error) {
	items := make([]displaymodel.SearchResult, 0, len(files))
	if len(files) == 0 {
		return items, nil
	}
	var places []longFilePlace
	err := readLongFiles(ctx, s.Deps.Store, longFilesPassageBound, func(tx pgx.Tx) (err error) {
		places, err = placeLongFiles(ctx, tx, query, files)
		return err
	})
	if err != nil {
		return items, err
	}
	err = readLongFiles(ctx, s.StoreOf(ctx), longFilesPassageBound, func(tx pgx.Tx) error {
		for _, place := range places {
			item, err := readLongFile(ctx, tx, search, place)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return fmt.Errorf("read the passage of a long file: %w", err)
			}
			items = append(items, item)
		}
		return nil
	})
	return items, err
}

func readLongFile(ctx context.Context, tx pgx.Tx, search SearchParameters, place longFilePlace) (displaymodel.SearchResult, error) {
	result := displaymodel.SearchResult{Kind: "document", ID: place.file.id, Rank: place.file.score, Artifact: &model.SearchArtifact{}, FileBytesListed: filetext.TextLimit}
	var issue, title, status *string
	var project string
	var primary bool
	var snippet searchSnippetRow
	if err := tx.QueryRow(ctx, longFilesPassageSQL(), place.file.id, place.file.number, access.VisibilityArgument(search.Viewer), place.marked, headlineOptions,
		place.first, place.characters, place.queries, place.patterns, place.weights, refs.VisibilityArg(search.Who)).Scan(
		&issue, &title, &status, &project, &result.Artifact.Slug, &result.Artifact.Name, &primary,
		&snippet.headline, &snippet.source, &snippet.start, &snippet.stop, &snippet.pairFree, &snippet.windowStart,
		&snippet.originText, &snippet.originPieces, &snippet.headlineParts, &snippet.textParts, &result.FileSize); err != nil {
		return displaymodel.SearchResult{}, err
	}
	if issue != nil {
		result.Issue = &model.SearchIssue{Key: *issue, Title: core.Deref(title), Status: core.Deref(status)}
		result.Owner = model.SearchOwner{Kind: "issue", Key: *issue, Title: core.Deref(title), Status: core.Deref(status)}
	} else {
		result.Owner = model.SearchOwner{Kind: "document", Project: project, Slug: result.Artifact.Slug, ArtifactID: place.file.id, Name: result.Artifact.Name}
	}
	snippet.writeOn(&result, search.Trees)
	result.Href = searchHref(result.Kind, result.Owner, result.Artifact, primary, result.ID, nil, nil, search.Text)
	return result, nil
}
