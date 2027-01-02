package searchkit

import (
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// Step3Form is how the search at a cut reads the words of a document that changed after the cut: empty is today's way.
// With Fold, each Fold old versions that have come together stand in a section of packed word rows, written once, and
// the newest old ones stay whole, and so does each document with fewer than FoldOver old versions. Without it, the pieces
// of proof.piece_<Cut> are put together.
type Step3Form struct {
	Cut        int
	Fold       int
	FoldOver   int
	PiecesFrom int
	RowsFrom   int
	Control    string
	Real       string
}

// Of a folded list Step3RealRead reads the query's words, as the release will, and Step3RealWhole joins the whole list. Without a
// form the stored lists are read as they stood before the first release.
const Step3RealRead, Step3RealWhole = "read", "whole"

const step3Marker = `array_to_tsvector(array['folded ' || n.id::text])`

// step3Folded tells by the numbers alone whether the fold took a version: newest is the document's newest version, and both forms read
// the row that holds it.
func step3Folded(newest string, form *Step3Form) string {
	return fmt.Sprintf("%[1]s > %[2]d and n.number <= (%[1]s - 1) / %[3]d * %[3]d and n.search is not null", newest, form.FoldOver, form.Fold)
}

// Step3WithoutStarts is the control that joins the pieces as if each began at the document's first place.
const Step3WithoutStarts = "joined without their starts"

var step3Form atomic.Pointer[Step3Form]

// UseStep3Form sets the form of each search that starts after it.
func UseStep3Form(form *Step3Form) { step3Form.Store(form) }

const step3Lexemes = `(select proof.lexemes(q.tsq) from q)::text[]`

const step3AnyWord = `(select proof.anyword(q.tsq) from q)`

const step3Loose = `(select case when querytree(q.tsq) in ('T', '') then null else ` + searchAsOfQueryWords + ` end from q)`

const step3Read = `(select (select coalesce(string_agg('''' || replace(replace(t.lexeme, '\', '\\'), '''', '''''') || ''':' || t.at, ' '), '')::tsvector
                       from @LISTED@
                       join proof.piece_@CUT@ p on p.artifact_id = l.artifact_id and p.piece = u.piece and p.body @@ @ANY@
                       cross join lateral (select w.lexeme, (select string_agg(least(x.at + u.start, 16383)::text || x.weight, ',') from unnest(w.positions, w.weights) x(at, weight)) as at
                                             from unnest(p.body) w where w.lexeme = any (@LEX@)) t)
                      from proof.list_@CUT@ l where l.artifact_id = a.id and l.number = o.number)`

const step3Held = `coalesce(coalesce((select array_to_tsvector(array_agg(w.lexeme::text)) from proof.words w
                                       where w.lexeme = any (@LEX@) and w.artifact_id = a.id and o.number between w.first and w.last), '') @@ @LOOSE@, true)`

// step3Packed finds each word of the query in the one row of the section that can hold it: the last one whose first word isn't
// after it. The first row of a section stands under the empty word, and ends is the word that the next row begins with. So a
// word without a row, or one that isn't before ends, says that a row is gone.
const step3Packed = ` from unnest(@LEX@) x(word)
                       left join lateral (select p.words, p.spans, p.starts, p.at, p.ends from proof.pack_@CUT@ p
                                            where p.artifact_id = a.id and p.section = (o.number - 1) / @FOLD@ * @FOLD@ + 1 and p.word <= x.word collate "C" order by p.word desc limit 1) p on true
                       cross join lateral (select array_position(p.words, x.word collate "C") as i offset 0) f`

const step3PackedSpan = `
                      where case when p.words is null or x.word collate "C" >= p.ends then proof.gap(a.id, o.number)
                                 else (o.number - 1) % @FOLD@ between p.spans[f.i] >> 7 and p.spans[f.i] & 127 end`

// step3Listed is whether the version's list of pieces is there. It is asked only of a version that holds the words.
const step3Listed = `exists (select from public.artifact_version_forms l where l.version_id = o.id and l.pieces_@CUT@ is not null)`

// step3SectionHeld tests which words of the query the version holds, in any place. The places of a version that fails are never read.
const step3SectionHeld = `coalesce(coalesce((select array_to_tsvector(array_agg(x.word))` + step3Packed + step3PackedSpan + `), '') @@ @LOOSE@, true)`

const step3SectionRead = `(select coalesce(string_agg('''' || replace(replace(x.word, '\', '\\'), '''', '''''') || ''':' || t.at, ' '), '')::tsvector` + step3Packed + `
                       cross join lateral (select string_agg(least((e.at & 16383) + u.start, 16383)::text || (array['D', 'C', 'B', 'A'])[1 + ((e.at >> 14) & 3)], ',') as at
                                             from unnest(p.at[p.starts[f.i] + 1 : coalesce(p.starts[f.i + 1], cardinality(p.at))]) e(at)
                                             join (select u.piece, u.start from public.artifact_version_forms l cross join lateral @LISTED@ where l.version_id = o.id) u on u.piece = (e.at >> 16)) t` + step3PackedSpan + ` and t.at is not null)`

const step3Stored = `artifact_version_search(o.stored)`

// filled puts the form's numbers and the query's words into one of the reads above.
func (form *Step3Form) filled(sql string) string {
	pieces, starts := `l.pieces`, `l.starts`
	if form.Fold > 0 {
		pieces, starts = fmt.Sprintf(`l.pieces_%d`, form.Cut), fmt.Sprintf(`l.starts_%d`, form.Cut)
	}
	listed := `unnest(` + pieces + `, ` + starts + `) u(piece, start)`
	if form.Control == Step3WithoutStarts {
		listed = `(select e.piece, 0 as start from unnest(` + pieces + `) e(piece)) u`
	}
	return strings.NewReplacer("@LISTED@", listed, "@CUT@", fmt.Sprint(form.Cut), "@FOLD@", fmt.Sprint(form.Fold), "@LEX@", step3Lexemes, "@ANY@", step3AnyWord, "@LOOSE@", step3Loose).Replace(sql)
}

func step3ChangedVersion() string {
	form := step3Form.Load()
	var stored, read string
	switch {
	case form == nil:
		return `(select n.number, n.created_at, n.search as search from artifact_versions n
                         where n.artifact_id = changed.id and ` + versions.IsDocument("n") + `
                         order by n.number desc limit 1)`
	case form.Real == "":
		return step3ProofVersion(form)
	default:
		stored = `case when ` + step3Folded("d.number", form) + ` then ` + step3Marker + ` else n.search end`
		if read = versions.SearchOf("o"); form.Real == Step3RealRead {
			read = versions.SearchForQuery("o", searchAsOfWordsRead)
		}
	}
	return `(
      select o.number, o.created_at, ` + read + ` as search
        from (select n.id, n.artifact_id, n.number, n.created_at, ` + stored + ` as search from artifact_versions n
               where n.artifact_id = changed.id and ` + versions.IsDocument("n") + `
               order by n.number desc limit 1) o
      offset 0)`
}

func step3ProofVersion(form *Step3Form) string {
	filled := form.filled
	search := fmt.Sprintf(`case when d.number > %d then case when %s then coalesce(%s, %[5]s) end
                  when d.number > %[4]d and not %[2]s then null
                  else %[5]s end`, form.PiecesFrom, filled(step3Held), filled(step3Read), form.RowsFrom, step3Stored)
	if form.Fold > 0 {
		search = fmt.Sprintf(`case when d.number > %[4]d and o.number <= (d.number - 1) / %[1]d * %[1]d and o.stored is not null then case when %[5]s then case when %[6]s then %[2]s else proof.gap(a.id, o.number)::text::tsvector end end else %[3]s end`, form.Fold, filled(step3SectionRead), step3Stored, form.FoldOver, filled(step3SectionHeld), filled(step3Listed))
	}
	return fmt.Sprintf(`(
      select o.number, o.created_at, %s as search
        from (select n.id, n.number, n.created_at, n.search as stored from artifact_versions n
               where n.artifact_id = changed.id and %s
               order by n.number desc limit 1) o
              cross join lateral (select changed.id) a
      offset 0)`, search, versions.IsDocument("n"))
}

// step3TextVersions is the keyword table at a moment, in the form that is set.
func step3TextVersions(held store.TextVersions) string {
	const version = ` from public.artifact_versions a
                                            where a.artifact_id = v.spec_artifact_id and a.number = v.spec_version)`
	replaced := func(sql, old, with string) string {
		if strings.Count(sql, old) != 1 {
			panic("the release reads an issue's spec version in another way than this program knows")
		}
		return strings.Replace(sql, old, with, 1)
	}
	form := step3Form.Load()
	if form == nil {
		return replaced(held.SQL(), `(select `+versions.SearchOf("a")+version, `(select a.search`+version)
	}
	marked := ` from (select n.id, n.artifact_id, n.number, case when ` + step3Folded("d.number", form) + ` then ` + step3Marker + ` else n.search end as search
                                                   from public.artifact_versions n left join public.document_search d on d.artifact_id = n.artifact_id
                                                  where n.artifact_id = v.spec_artifact_id and n.number = v.spec_version offset 0) a)`
	if form.Real == Step3RealRead {
		return replaced(held.SQLForQuery(searchAsOfWordsRead), version, marked)
	}
	return replaced(held.SQL(), version, marked)
}

// Step3IssuesSQL reads, for the words $1, each issue row that the index finds at a moment, in the form that is set: whether it
// matches, its rank, and whether it takes its words from a version that stands in a section of cut bytes.
func Step3IssuesSQL(held store.TextVersions, cut int) string {
	return `with q as not materialized (select websearch_to_tsquery('english', ` + searchWebsearchText + `) as tsq),
	text_versions as not materialized ` + step3TextVersions(held) + `
	select v.id, v.event_seq, v.project_key, v.search @@ q.tsq as matches, ` + searchKeywordRank("v.search") + `::text as rank,
		exists (select from public.search_text_versions_spec s join public.artifact_versions n on n.artifact_id = v.spec_artifact_id and n.number = v.spec_version
			join public.artifact_version_forms l on l.version_id = n.id and l.pieces_` + fmt.Sprint(cut) + ` is not null
			where s.id = v.id and s.event_seq = v.event_seq and s.spec_vector = 'version' and s.fill_token = (select f.token from public.search_text_versions_fill f where f.id = 1)
			  and exists (select from public.search_text_versions later where later.kind = 'issue' and later.id = v.id and later.event_seq > v.event_seq)) as folded
	from (select v.id, v.event_seq, v.project_key, v.spec_artifact_id, v.spec_version, v.search from text_versions v, q
		where v.kind = 'issue' and case when ` + searchAsOfQueryTree + ` = 'T' then true else v.match_search @@ ` + searchAsOfQueryWords + ` end offset 0) v, q
	order by v.id, v.event_seq`
}

// Step3OpenedSQL counts for the words $1, the projects $2 (none: all) and the moment $3: the documents that a search at that moment
// reads from an old version, how many of these versions stand in sections of $4 in documents with $5 old versions or more, how many of those hold the query's words in any place, how many of all do, and
// how many match; and the matching documents that didn't change after the moment. It leaves out who may read what, and the
// filters by status, author and time.
func Step3OpenedSQL() string {
	words := "coalesce(" + versions.SearchOf("n") + ", document_version_words(" + versions.TextOf("n") + "))"
	return `with q as materialized (select websearch_to_tsquery('english', ` + searchWebsearchText + `) as tsq),
	document as materialized (select d.artifact_id, d.number, d.created_at from public.document_search d join public.artifacts a on a.id = d.artifact_id
		where a.kind = 'doc' and (cardinality($2::text[]) = 0 or a.project_key = any($2::text[]))
		  and not exists (select 1 from public.artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)),
	opened as materialized (select d.number > $5::int and v.number <= (d.number - 1) / $4::int * $4::int as folded, v.search @@ q.tsq as matches,
			case when querytree(q.tsq) in ('T', '') then true else v.search @@ ` + searchAsOfQueryWords + ` end as holds
		from q cross join document d cross join lateral (select n.number, ` + words + ` as search from public.artifact_versions n
			where n.artifact_id = d.artifact_id and ` + versions.IsDocument("n") + ` and n.created_at <= $3::timestamptz order by n.number desc limit 1) v
		where d.created_at > $3::timestamptz)
	select count(*)::int, (count(*) filter (where folded))::int, (count(*) filter (where folded and holds))::int, (count(*) filter (where holds))::int, (count(*) filter (where matches))::int,
		(select count(*)::int from q cross join document d join public.document_search s on s.artifact_id = d.artifact_id where d.created_at <= $3::timestamptz and s.search @@ q.tsq)
	from opened`
}
