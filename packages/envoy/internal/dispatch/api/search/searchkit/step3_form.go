package searchkit

import (
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// Step3Form is how the search at a cut reads the words of a document that changed after the cut: empty is today's
// way, and a number is the size of the pieces in proof.piece_<number>.
type Step3Form struct {
	Cut        int
	PiecesFrom int
	RowsFrom   int
	Places     bool
	Control    string
}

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

const step3Placed = `(select (select coalesce(string_agg('''' || replace(replace(w.lexeme, '\', '\\'), '''', '''''') || ''':' || t.at, ' '), '')::tsvector
                       from proof.placed_@CUT@ w
                       cross join lateral (select string_agg(least((e.at & 16383) + u.start, 16383)::text || (array['D', 'C', 'B', 'A'])[1 + ((e.at >> 14) & 3)], ',') as at
                                             from unnest(w.at) e(at) join @LISTED@ on u.piece = (e.at >> 16)) t
                      where w.lexeme = any (@LEX@) and w.artifact_id = l.artifact_id and t.at is not null)
                      from proof.list_@CUT@ l where l.artifact_id = a.id and l.number = o.number)`

const step3Held = `coalesce(coalesce((select array_to_tsvector(array_agg(w.lexeme::text)) from proof.@ROWS@ w
                                       where w.lexeme = any (@LEX@) and w.artifact_id = a.id and o.number between w.first and w.last), '') @@ @LOOSE@, true)`

func step3ChangedVersion() string {
	today := `(select n.number, n.created_at, ` + versions.SearchOf("n") + ` as search from artifact_versions n
                         where n.artifact_id = a.id and ` + versions.IsDocument("n") + `
                         order by n.number desc limit 1)`
	form := step3Form.Load()
	if form == nil || form.Cut == 0 {
		return today
	}
	listed, read, held := `unnest(l.pieces, l.starts) u(piece, start)`, step3Read, "words"
	if form.Places {
		read, held = step3Placed, fmt.Sprintf("placed_%d", form.Cut)
	}
	if form.Control == "joined without their true starts" {
		listed = `(select e.piece, (sum(s.span) over (order by e.turn) - s.span)::int as start
                          from unnest(l.pieces) with ordinality e(piece, turn) join proof.piece_@CUT@ s on s.artifact_id = l.artifact_id and s.piece = e.piece) u`
	}
	read = strings.NewReplacer("@LISTED@", strings.ReplaceAll(listed, "@CUT@", fmt.Sprint(form.Cut)), "@CUT@", fmt.Sprint(form.Cut), "@LEX@", step3Lexemes, "@ANY@", step3AnyWord).Replace(read)
	holds := func(rows string) string {
		return strings.NewReplacer("@ROWS@", rows, "@LEX@", step3Lexemes, "@LOOSE@", step3Loose).Replace(step3Held)
	}
	return fmt.Sprintf(`(
      select o.number, o.created_at,
             case when d.number > %[2]d then case when %[3]s then coalesce(%[5]s, %[6]s) end
                  when d.number > %[1]d then case when %[4]s then %[6]s end
                  else %[6]s end as search
        from (select n.number, n.created_at, n.search as stored from artifact_versions n
               where n.artifact_id = a.id and %[7]s
               order by n.number desc limit 1) o
      offset 0)`, form.RowsFrom, form.PiecesFrom, holds(held), holds("words"), read, "artifact_version_search(o.stored)", versions.IsDocument("n"))
}
