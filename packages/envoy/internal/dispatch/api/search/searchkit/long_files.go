package searchkit

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	longFilesFindBound    = 3 * time.Second
	longFilesPassageBound = 2 * time.Second
)

const longFilesIndexScan = `set local enable_seqscan = off; set local work_mem = '32MB'`

// LongFilesFound is a page of the long files that a search finds. Total counts the files known to match,
// and More says that files were left unread, because the page was full or, with TimedOut, because the time
// ran out. Filling says that files have waited for their pieces for more than ten seconds, or that no worker has looked
// for the files stored before. ReadsNoText says that the search is one for only an issue's key, which finds references.
type LongFilesFound struct {
	Items                                []displaymodel.SearchResult `json:"-" dispatch:"private"`
	Total                                int                         `json:"-" dispatch:"private"`
	More, TimedOut, Filling, ReadsNoText bool                        `json:"-" dispatch:"private"`
}

type longFile struct {
	id        string
	number    int
	writtenAt time.Time
	held      longFilesHeld
	score     float64
	phrases   map[int]int
}

// SearchLongFiles finds the files by the text behind their first 64 KiB. A search whose time runs out answers
// what it had found. A quoted phrase is looked for in the texts of the files that hold its words, which can be most
// files, so a search with one has as long as a search of the results. The server finds the files as itself, since no
// request may read the index of their words, and the names and passages that leave it are read as the caller.
func (s *Server) SearchLongFiles(ctx context.Context, search SearchParameters) (LongFilesFound, error) {
	found := LongFilesFound{Items: []displaymodel.SearchResult{}}
	began := time.Now()
	deadline := began.Add(min(s.StatementBound(), longFilesFindBound))
	var query longFilesQuery
	var files []longFile
	err := readLongFiles(ctx, s.Deps.Store, time.Until(deadline), func(tx pgx.Tx) (err error) {
		if found.ReadsNoText, err = readsReferences(ctx, tx, search); err != nil || found.ReadsNoText {
			return err
		}
		if err := tx.QueryRow(ctx, `
			select exists (select from file_text_pieces_owed where owed_at < now() - interval '10 seconds')
			    or not exists (select from file_text_pieces_fill where stored_files_owed)`).Scan(&found.Filling); err != nil {
			return err
		}
		if query, err = readLongFilesQuery(ctx, tx, search.Text); err != nil || len(query.sought) == 0 {
			return err
		}
		files, err = findLongFiles(ctx, tx, search, &query)
		return err
	})
	if err != nil {
		return found.endedBy(ctx, err)
	}
	listed := files
	if query.hasPhrase() {
		deadline = began.Add(s.StatementBound())
		listed, found.More, err = s.checkLongFiles(ctx, query, files, search.Offset+search.Limit, deadline)
		if found, err = found.endedBy(ctx, err); err != nil {
			return found, err
		}
	}
	found.Total = len(listed)
	page := listed[min(search.Offset, len(listed)):min(search.Offset+search.Limit, len(listed))]
	found.Items, err = s.readLongFilesPage(ctx, search, query, page)
	return found.endedBy(ctx, err)
}

func (f LongFilesFound) endedBy(ctx context.Context, err error) (LongFilesFound, error) {
	if err = SearchFailed(ctx, err); !errors.Is(err, ErrSearchTimedOut) {
		return f, err
	}
	f.TimedOut, f.More = true, true
	return f, nil
}

func readLongFiles(ctx context.Context, database *store.Store, bound time.Duration, read func(pgx.Tx) error) error {
	if bound <= 0 {
		return errSearchOutOfTime
	}
	return database.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		settings := searchScanSettings([]string{searchClientConnectionCheck, core.SearchCustomPlans, longFilesIndexScan}, bound)
		if _, err := tx.Exec(ctx, strings.Join(settings, "; ")); err != nil {
			return err
		}
		return read(tx)
	})
}

func readLongFilesQuery(ctx context.Context, tx pgx.Tx, text string) (longFilesQuery, error) {
	engine, err := ReadSearchEngine(ctx, tx, text)
	if err != nil {
		return longFilesQuery{}, err
	}
	var ranked []string
	if err := tx.QueryRow(ctx, `select tsvector_to_array(to_tsvector('english', $1))`, engine.ranked).Scan(&ranked); err != nil {
		return longFilesQuery{}, fmt.Errorf("read the words of a search of the long files: %w", err)
	}
	return newLongFilesQuery(ranked, engine.conditions)
}

var longFilesProbesCTE = `
with probe as materialized (
  select set_bit(repeat('0', jsonb_array_length($1::jsonb))::varbit, p.at::int - 1, 1) as bit,
         array(select ` + store.FilePieceWordSQL("l.lexeme") + ` from jsonb_array_elements_text(p.lexemes) as l(lexeme)) as words
    from jsonb_array_elements($1::jsonb) with ordinality as p(lexemes, at)
)`

var longFilesFindSQL = sync.OnceValue(func() string {
	return longFilesProbesCTE + `,
sought as materialized (
  select probe.bit, array(select ` + store.FilePartWordSQL("s.segment", "w.word") + ` from unnest(probe.words) as w(word)) as words
    from probe cross join (` + store.FilePieceSegmentsSQL + `) s
),
held as materialized (
  select p.artifact_id, p.number,
         bit_or(sought.bit) filter (where p.in_first_part) as first,
         bit_or(sought.bit) filter (where not p.in_first_part) as behind
    from sought
   cross join lateral (select p.artifact_id, p.number, p.in_first_part from file_text_pieces p where p.part_words @> sought.words offset 0) p
   group by p.artifact_id, p.number
)
select h.artifact_id::text, h.number, v.created_at, h.first, h.behind
  from held h
  join file_text f on f.artifact_id = h.artifact_id and f.number = h.number and f.state = 'text'
  join artifact_versions v on v.artifact_id = h.artifact_id and v.number = h.number
  join artifacts a on a.id = h.artifact_id and a.kind = 'file'
  left join issues i on i.key = a.issue_key
 where ` + longFilesReadable("$2", "$3") + `
   and (coalesce(cardinality($4::text[]), 0) = 0 or a.project_key = any($4))
   and ($5 = '' or i.status = $5)
   and ($6 = '' or a.created_by->>'id' = $6)
   and ($7::timestamptz is null or v.created_at >= $7)
   and ($8::timestamptz is null or v.created_at < $8)`
})

func longFilesReadable(viewer, seen string) string {
	return access.ProjectClause("a.project_key", viewer) + `
   and ` + refs.VisibleKind("artifact", "a.ref_key", seen) + `
   and not exists (select from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)`
}

func findLongFiles(ctx context.Context, tx pgx.Tx, search SearchParameters, query *longFilesQuery) ([]longFile, error) {
	lexemes := make([][]string, len(query.probes))
	for at, probe := range query.probes {
		lexemes[at] = probe.lexemes
	}
	probes, err := json.Marshal(lexemes)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, longFilesFindSQL(), string(probes), access.VisibilityArgument(search.Viewer), refs.VisibilityArg(search.Who),
		search.namedProjects(), search.Status, search.Author, search.Since, search.Until)
	if err != nil {
		return nil, fmt.Errorf("find the long files of a search: %w", err)
	}
	all, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (longFile, error) {
		var file longFile
		var first, behind pgtype.Bits
		err := row.Scan(&file.id, &file.number, &file.writtenAt, &first, &behind)
		file.held = longFilesHeld{first: longFilesBits(first, len(query.probes)), behind: longFilesBits(behind, len(query.probes))}
		return file, err
	})
	if err != nil {
		return nil, fmt.Errorf("find the long files of a search: %w", err)
	}
	query.weigh(all)
	files := slices.DeleteFunc(all, func(file longFile) bool { return !query.mayList(file.held) })
	for at := range files {
		for _, probe := range query.ranked {
			if files[at].held.anywhere(probe) {
				files[at].score += query.weight[probe]
			}
		}
	}
	slices.SortFunc(files, func(left, right longFile) int {
		return cmp.Or(cmp.Compare(right.score, left.score), right.writtenAt.Compare(left.writtenAt), cmp.Compare(left.id, right.id))
	})
	return files, nil
}

func longFilesBits(read pgtype.Bits, probes int) []bool {
	set := make([]bool, probes)
	for at := range min(probes, int(read.Len)) {
		set[at] = read.Bytes[at/8]>>(7-at%8)&1 == 1
	}
	return set
}
