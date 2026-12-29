package refs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ClosureMeasureSettings is the setup that api's closureSettings sends in the transaction of
// refs.Closure.
const ClosureMeasureSettings = ClosureTag + "select set_config('jit', 'off', true), set_config('plan_cache_mode', 'force_generic_plan', true)"

const (
	ClosureOut    = "out"
	ClosureIn     = "in"
	ClosureHeldIn = "held-in"
)

var closureStatementNames = []string{ClosureOut, ClosureIn, ClosureHeldIn}

const ClosureToday = "today"

type ClosureLinkStatement struct {
	Name string
	SQL  string
	Args []any
}

// ClosureLinkStatements is the two link statements refs.Closure sends for issueKey and who, each
// with its tag and the arguments it binds: the out statement, then the in statement, or its held
// form for a reader who does not see every row. This file imports no testing package and names no
// helper of another test file, so a measurement build can compile it as a regular file of package
// refs and call it from package api.
func ClosureLinkStatements(issueKey string, who model.Actor) ([]ClosureLinkStatement, error) {
	argument, err := readerAccess(who)
	if err != nil {
		return nil, err
	}
	args := closureArgs(issueKey, who)
	statements := []ClosureLinkStatement{{Name: ClosureOut, SQL: ClosureTag + linksOutQuery(), Args: args}}
	if argument == nil {
		return append(statements, ClosureLinkStatement{Name: ClosureIn, SQL: ClosureTag + linksInQuery(), Args: args}), nil
	}
	return append(statements, ClosureLinkStatement{Name: ClosureHeldIn, SQL: ClosureTag + heldLinksInQuery(), Args: append(slices.Clone(args), argument)}), nil
}

func closureTodayTexts() map[string]string {
	return map[string]string{ClosureOut: linksOutQuery(), ClosureIn: linksInQuery(), ClosureHeldIn: heldLinksInQuery()}
}

// ClosureLinkVariant is one form of the three link statements, by statement name, untagged.
type ClosureLinkVariant struct {
	Name  string
	texts map[string]string
}

func (v ClosureLinkVariant) Text(statement string) string { return v.texts[statement] }

// Replace answers the variant's form of sql where sql is a link statement exactly as refs.Closure
// sends it, and sql itself otherwise.
func (v ClosureLinkVariant) Replace(sql string) string {
	today := closureTodayTexts()
	for _, name := range closureStatementNames {
		if sql == ClosureTag+today[name] {
			return ClosureTag + v.texts[name]
		}
	}
	return sql
}

func (v ClosureLinkVariant) with(name string, changes map[string]string) ClosureLinkVariant {
	texts := map[string]string{}
	for _, statement := range closureStatementNames {
		texts[statement] = v.texts[statement]
	}
	for statement, text := range changes {
		texts[statement] = text
	}
	return ClosureLinkVariant{Name: name, texts: texts}
}

// ClosureLinkVariants is today's statements, then S1, S2 and S4 each over today's, then S2 and S4
// each over S1. An error names the place where closure.go no longer holds the text a variant
// changes.
//
//   - S1 makes E1's two edits of the out statement: the declared_targets expression before
//     block_links, and declaredPointerTargets in place of block_pointer_targets. An out statement
//     that already holds both is S1 as it is.
//   - S2 leaves out of the out statement's read of an own document's block_refs, before their
//     pointer test, the rows whose target far maps to a node of own: the issue, an own document,
//     or a block that document_blocks holds under an own document's ref_key. far drops each such
//     row, and each stored mention it shadowed, which maps to the same node. A block that no
//     document holds stays, since moved_to_reach can carry it out of the issue.
//   - S4 drops a stored mention that a block link of the same source and target shadows through
//     an uncorrelated not in over block_links, which the planner can hash once, in place of a
//     correlated not exists. Every column compared is not null on both sides, so the two answer
//     alike.
func ClosureLinkVariants() ([]ClosureLinkVariant, error) {
	today := ClosureLinkVariant{Name: ClosureToday, texts: closureTodayTexts()}
	s1Out, err := withDeclaredTargetsOnce(today.texts[ClosureOut])
	if err != nil {
		return nil, err
	}
	s2Out, err := withOwnTargetsDropped(today.texts[ClosureOut], closureOwnTarget)
	if err != nil {
		return nil, err
	}
	s1s2Out, err := withOwnTargetsDropped(s1Out, closureOwnTarget)
	if err != nil {
		return nil, err
	}
	s4 := map[string]string{}
	for name, text := range today.texts {
		if s4[name], err = withHashedAntiJoin(name, text); err != nil {
			return nil, err
		}
	}
	s1s4Out, err := withHashedAntiJoin(ClosureOut, s1Out)
	if err != nil {
		return nil, err
	}
	s1s4 := map[string]string{ClosureOut: s1s4Out, ClosureIn: s4[ClosureIn], ClosureHeldIn: s4[ClosureHeldIn]}
	return []ClosureLinkVariant{
		today,
		today.with("S1", map[string]string{ClosureOut: s1Out}),
		today.with("S2", map[string]string{ClosureOut: s2Out}),
		today.with("S4", s4),
		today.with("S1+S2", map[string]string{ClosureOut: s1s2Out}),
		today.with("S1+S4", s1s4),
	}, nil
}

func spliceOnce(statement, text, old, replacement string) (string, error) {
	if count := strings.Count(text, old); count != 1 {
		return "", fmt.Errorf("the %s statement holds %d copies of the text a variant replaces, want one: closure.go no longer reads as the variant expects:\n%s", statement, count, old)
	}
	return strings.Replace(text, old, replacement, 1), nil
}

const closureBlockLinksOut = "\n\t\tblock_links (from_kind, from_id, kind, to_kind, to_id, counts) as ("

func withDeclaredTargetsOnce(out string) (string, error) {
	perRow, once := blockRefLinked("r", blockPointerTargets("r")), blockRefLinked("r", declaredPointerTargets("r"))
	if strings.Count(out, once) == 1 && strings.Count(out, declaredTargets) == 1 && !strings.Contains(out, blockPointerTargets("r")) {
		return out, nil
	}
	if strings.Contains(out, declaredTargets) {
		return "", errors.New("the out statement holds declared_targets but not E1's one read of them: closure.go is neither cd8b69e8's nor E1's")
	}
	read, err := spliceOnce(ClosureOut, out, perRow, once)
	if err != nil {
		return "", err
	}
	return spliceOnce(ClosureOut, read, closureBlockLinksOut, "\n\t\t"+declaredTargets+","+closureBlockLinksOut)
}

const closureOwnBlockRefs = "\n\t\t\t\tfrom block_refs r\n\t\t\t\twhere r.artifact_id = o.id\n"

const closureOwnTarget = `(case r.to_kind
					when 'issue' then r.to_id = $1
					when 'artifact' then r.to_id in (select own_target.ref_key from own_documents own_target)
					when 'block' then split_part(r.to_id, '#', 1) in (select own_target.ref_key from own_documents own_target)
					  and exists (select 1 from document_blocks held where held.node_id = r.to_id)
					else false end)`

func withOwnTargetsDropped(out, ownTarget string) (string, error) {
	return spliceOnce(ClosureOut, out, closureOwnBlockRefs,
		"\n\t\t\t\tfrom block_refs r\n\t\t\t\twhere r.artifact_id = o.id and not "+ownTarget+"\n")
}

func closureMentionSources(statement string) (kind, id string) {
	if statement == ClosureOut {
		return "s.kind", "s.id"
	}
	return "r.from_kind", "r.from_id"
}

func closureMentionAntiJoin(statement string) string {
	kind, id := closureMentionSources(statement)
	return "where not exists (\n\t\t\t\tselect 1 from block_links h\n\t\t\t\twhere r.kind = 'mentions' and h.from_kind = " + kind + " and h.from_id = " + id +
		"\n\t\t\t\t  and h.to_kind = r.to_kind and h.to_id = r.to_id\n\t\t\t)"
}

func closureHashedAntiJoin(statement string) string {
	kind, id := closureMentionSources(statement)
	return "where r.kind is distinct from 'mentions'\n\t\t\t   or (" + kind + ", " + id +
		", r.to_kind, r.to_id) not in (select h.from_kind, h.from_id, h.to_kind, h.to_id from block_links h)"
}

func withHashedAntiJoin(statement, text string) (string, error) {
	return spliceOnce(statement, text, closureMentionAntiJoin(statement), closureHashedAntiJoin(statement))
}

type ClosureDifference struct {
	OldOnly, NewOnly int
	Rows             []string
}

const closureDifferenceRowsKept = 20

// ClosureLinkDifference reads `(old except all new) union all (new except all old)` for two
// untagged forms of one link statement, old and changed, under args, counting each side and
// keeping its first rows.
func ClosureLinkDifference(ctx context.Context, q store.Queryer, old, changed string, args []any) (ClosureDifference, error) {
	rows, err := q.Query(ctx, ClosureTag+`
		select 'old only', o::text from ((`+old+`) except all (`+changed+`)) o
		union all
		select 'new only', n::text from ((`+changed+`) except all (`+old+`)) n`, args...)
	if err != nil {
		return ClosureDifference{}, err
	}
	defer rows.Close()
	var difference ClosureDifference
	for rows.Next() {
		var side, row string
		if err := rows.Scan(&side, &row); err != nil {
			return ClosureDifference{}, err
		}
		if side == "old only" {
			difference.OldOnly++
		} else {
			difference.NewOnly++
		}
		if len(difference.Rows) < closureDifferenceRowsKept {
			difference.Rows = append(difference.Rows, side+" "+row)
		}
	}
	return difference, rows.Err()
}

type ClosureBoundArgument struct {
	Type    string `json:"type"`
	Literal string `json:"literal"`
}

// ClosureBoundArguments is each argument of args as the statement sql takes it: the type the
// server gives its parameter and its text as an SQL literal, as an execute of a prepared sql
// binds it.
func ClosureBoundArguments(ctx context.Context, conn *pgx.Conn, sql string, args []any) ([]ClosureBoundArgument, error) {
	description, err := conn.Prepare(ctx, "", sql)
	if err != nil {
		return nil, fmt.Errorf("describe the statement: %w", err)
	}
	if len(description.ParamOIDs) != len(args) {
		return nil, fmt.Errorf("the statement takes %d parameters and was given %d arguments", len(description.ParamOIDs), len(args))
	}
	oids := make([]string, len(description.ParamOIDs))
	for index, oid := range description.ParamOIDs {
		oids[index] = strconv.FormatUint(uint64(oid), 10)
	}
	rows, err := conn.Query(ctx, `select format_type(p.oid::oid, null) from unnest(string_to_array($1, ',')) with ordinality p (oid, n) order by p.n`,
		strings.Join(oids, ","))
	if err != nil {
		return nil, fmt.Errorf("name the statement's parameter types: %w", err)
	}
	types, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("name the statement's parameter types: %w", err)
	}
	bound := make([]ClosureBoundArgument, len(args))
	for index, argument := range args {
		text, err := conn.TypeMap().Encode(description.ParamOIDs[index], pgtype.TextFormatCode, argument, nil)
		if err != nil {
			return nil, fmt.Errorf("write argument $%d (%T) as %s text: %w", index+1, argument, types[index], err)
		}
		literal := "null"
		if text != nil {
			literal = store.QuoteLiteral(string(text))
		}
		bound[index] = ClosureBoundArgument{Type: types[index], Literal: literal}
	}
	return bound, nil
}
