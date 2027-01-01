package searchkit

import (
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// Step3Form is how the search at a cut reads the words of a document that changed after the cut: empty is today's way.
// With Fold, each Fold old versions that have come together stand in a section of word rows, written once, and the
// newest old ones stay whole. Without it, the pieces of proof.piece_<Cut> are put together.
type Step3Form struct {
	Cut        int
	Fold       int
	PiecesFrom int
	RowsFrom   int
	Control    string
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

const step3SectionRows = `proof.sect_@CUT@ w where w.artifact_id = a.id and w.section = (o.number - 1) / @FOLD@ * @FOLD@ + 1 and w.lexeme = any (@LEX@)
                         and o.number - w.section between w.first and w.last`

const step3SectionHeld = `coalesce(coalesce((select array_to_tsvector(array_agg(w.lexeme::text)) from ` + step3SectionRows + `), '') @@ @LOOSE@, true)`

const step3SectionRead = `(select (select coalesce(string_agg('''' || replace(replace(w.lexeme, '\', '\\'), '''', '''''') || ''':' || w.places, ' '), '')::tsvector
                       from (select w.lexeme, (select string_agg(least((e.at & 16383) + u.start, 16383)::text || (array['D', 'C', 'B', 'A'])[1 + ((e.at >> 14) & 3)], ',')
                                                 from unnest(w.at) e(at) join @LISTED@ on u.piece = (e.at >> 16)) as places
                               from ` + step3SectionRows + ` offset 0) w where w.places is not null)
                      from proof.lists_@CUT@ l where l.artifact_id = a.id and l.number = o.number)`

const step3Stored = `artifact_version_search(o.stored)`

func step3ChangedVersion() string {
	form := step3Form.Load()
	if form == nil || form.Cut == 0 {
		return `(select n.number, n.created_at, ` + versions.SearchOf("n") + ` as search from artifact_versions n
                         where n.artifact_id = a.id and ` + versions.IsDocument("n") + `
                         order by n.number desc limit 1)`
	}
	listed := `unnest(l.pieces, l.starts) u(piece, start)`
	if form.Control == Step3WithoutStarts {
		listed = `(select e.piece, 0 as start from unnest(l.pieces) e(piece)) u`
	}
	filled := func(sql string) string {
		return strings.NewReplacer("@LISTED@", listed, "@CUT@", fmt.Sprint(form.Cut), "@FOLD@", fmt.Sprint(form.Fold), "@LEX@", step3Lexemes, "@ANY@", step3AnyWord, "@LOOSE@", step3Loose).Replace(sql)
	}
	search := fmt.Sprintf(`case when d.number > %d then case when %s then coalesce(%s, %[5]s) end
                  when d.number > %[4]d and not %[2]s then null
                  else %[5]s end`, form.PiecesFrom, filled(step3Held), filled(step3Read), form.RowsFrom, step3Stored)
	if form.Fold > 0 {
		search = fmt.Sprintf(`case when o.number <= (d.number - 1) / %[1]d * %[1]d then case when %[2]s then coalesce(%[3]s, %[4]s) end
                  else %[4]s end`, form.Fold, filled(step3SectionHeld), filled(step3SectionRead), step3Stored)
	}
	return fmt.Sprintf(`(
      select o.number, o.created_at, %s as search
        from (select n.number, n.created_at, n.search as stored from artifact_versions n
               where n.artifact_id = a.id and %s
               order by n.number desc limit 1) o
      offset 0)`, search, versions.IsDocument("n"))
}
