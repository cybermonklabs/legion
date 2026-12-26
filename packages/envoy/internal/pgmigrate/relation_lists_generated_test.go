package pgmigrate

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	pg_query "github.com/pganalyze/pg_query_go/v6"
)

func TestReadStatementsConsumesRelationListsOrRefusesThem(t *testing.T) {
	t.Parallel()
	rows := generatedRelationLists()
	var parsed, invalid, unsupported int
	for i, sql := range rows {
		t.Run(fmt.Sprintf("%04d", i), func(t *testing.T) {
			tree, parseErr := parseTree(sql)
			var want []Statement
			var supported bool
			if parseErr != nil {
				invalid++
			} else {
				parsed++
				want, supported = relationListASTStatements(tree)
				if !supported {
					unsupported++
					t.Logf("parser-accepted form outside the relation-name model: %s", sql)
				}
			}

			got, err := ReadStatements(sql)
			assertRelationListReading(t, sql, "ReadStatements", got, want, err, supported)

			reading, err := ReadPieces(sql)
			if err != nil {
				assertRelationListReading(t, sql, "ReadPieces", nil, want, err, supported)
				return
			}
			if len(reading.Pieces) != 1 {
				t.Fatalf("ReadPieces(%q) placed %d pieces without an error; want one classified or refused piece", sql, len(reading.Pieces))
			}
			piece := reading.Pieces[0]
			placed := make([]Statement, len(piece.Placed))
			for j, p := range piece.Placed {
				placed[j] = p.Statement
			}
			assertRelationListReading(t, sql, "ReadPieces", placed, want, piece.Err, supported)
		})
	}
	if len(rows) == 0 || parsed == 0 || invalid == 0 || unsupported == 0 {
		t.Fatalf("generator exercised no rows in a required class: rows=%d parsed=%d invalid=%d unsupported=%d", len(rows), parsed, invalid, unsupported)
	}
	t.Logf("%d deterministic rows: %d parser-accepted (%d unsupported catalog-qualified forms), %d parser-refused", len(rows), parsed, unsupported, invalid)
}

func assertRelationListReading(t *testing.T, sql, reader string, got, want []Statement, err error, supported bool) {
	t.Helper()
	if !supported {
		if err != nil {
			return
		}
		for _, st := range got {
			if _, ok := st.(Unclassified); !ok {
				continue
			}
			if why, _ := AnySizeRefusal(Placed{Statement: st}); why == "" {
				t.Errorf("%s(%q) returned Unclassified without an any-size refusal", reader, sql)
			}
			return
		}
		t.Errorf("%s(%q) accepted invalid or unsupported text as %#v; want a read error or Unclassified, never an empty or partial accepted reading", reader, sql, got)
		return
	}
	if err != nil {
		t.Errorf("%s(%q): %v; libpg_query accepts this supported form", reader, sql, err)
		return
	}
	if len(got) == 0 || !reflect.DeepEqual(got, want) {
		t.Errorf("%s(%q) = %#v; want direct libpg_query AST effects %#v", reader, sql, got, want)
	}
}

func relationListASTStatements(tree *pg_query.ParseResult) ([]Statement, bool) {
	if len(tree.GetStmts()) != 1 {
		return nil, false
	}
	var want []Statement
	switch node := tree.GetStmts()[0].GetStmt().GetNode().(type) {
	case *pg_query.Node_TruncateStmt:
		for _, relation := range node.TruncateStmt.GetRelations() {
			rv := relation.GetRangeVar()
			name, ok := relationListASTName(rv)
			if !ok {
				return nil, false
			}
			want = append(want, Truncate{Table: name, Only: !rv.GetInh(), Cascade: node.TruncateStmt.GetBehavior() == pg_query.DropBehavior_DROP_CASCADE})
		}
	case *pg_query.Node_LockStmt:
		for _, relation := range node.LockStmt.GetRelations() {
			name, ok := relationListASTName(relation.GetRangeVar())
			if !ok {
				return nil, false
			}
			want = append(want, TableStatement{Kind: TableLock, Table: name})
		}
	case *pg_query.Node_VacuumStmt:
		if node.VacuumStmt.GetIsVacuumcmd() {
			return nil, false
		}
		if len(node.VacuumStmt.GetRels()) == 0 {
			want = append(want, TableStatement{Kind: TableAnalyze})
		}
		for _, relation := range node.VacuumStmt.GetRels() {
			name, ok := relationListASTName(relation.GetVacuumRelation().GetRelation())
			if !ok {
				return nil, false
			}
			want = append(want, TableStatement{Kind: TableAnalyze, Table: name})
		}
	default:
		return nil, false
	}
	return want, len(want) != 0
}

func relationListASTName(rv *pg_query.RangeVar) (RelationName, bool) {
	if rv == nil || rv.GetCatalogname() != "" || rv.GetRelname() == "" {
		return RelationName{}, false
	}
	name := RelationName{Schema: rv.GetSchemaname(), Name: rv.GetRelname()}
	if name.Schema == "public" {
		name.Schema = ""
	}
	return name, true
}

func generatedRelationLists() []string {
	names := []string{
		"things", "MiXeD", "cascade", "only", "identity",
		`"cascade"`, `"only"`, `"CaScAdE"`, "PUBLIC.Things",
		"public.cascade", "public.only", "public.identity", "ib_other.cascade",
		`"Some Schema"."Mixed.Table"`, `"s""q"."t""q"`,
	}
	forms := []string{"%s", "%s *", "only %s", "only (%s)"}
	identities := []string{"", " restart identity", " continue identity"}
	behaviors := []string{"", " cascade", " restrict"}
	lockModes := []string{
		"", " in access share mode", " in row share mode", " in row exclusive mode",
		" in share update exclusive mode", " in share mode", " in share row exclusive mode",
		" in exclusive mode", " in access exclusive mode",
	}
	analyzeOptions := []string{
		"", " verbose", " (verbose)", " (verbose false)", " (skip_locked)",
		" (skip_locked false)", " (buffer_usage_limit 128)",
		" (buffer_usage_limit '128kB')", " (verbose true, skip_locked false, buffer_usage_limit '1MB')",
	}
	analyzeHeads := []string{"analyze", "analyse"}
	var rows []string
	variant := 0
	for _, name := range names {
		for _, form := range forms {
			target := fmt.Sprintf(form, name)
			for _, list := range []string{target, "public.anchor, " + target, target + ", public.last, only (ib_other.last)"} {
				truncateHead, lockHead := "truncate ", "lock "
				if variant%2 != 0 {
					truncateHead, lockHead = "truncate table ", "lock table "
				}
				for _, identity := range identities {
					for _, behavior := range behaviors {
						rows = append(rows, truncateHead+list+identity+behavior)
					}
				}
				nowait := ""
				if variant/len(lockModes)%2 != 0 {
					nowait = " nowait"
				}
				rows = append(rows, lockHead+list+lockModes[variant%len(lockModes)]+nowait)
				for spelling, head := range analyzeHeads {
					rows = append(rows, head+analyzeOptions[(variant+spelling)%len(analyzeOptions)]+" "+list)
				}
				variant++
			}
		}
	}
	for _, head := range []string{"lock ", "lock table "} {
		for _, mode := range lockModes {
			for _, nowait := range []string{"", " nowait"} {
				rows = append(rows, head+"public.cascade, only (ib_other.identity), public.\"only\" *"+mode+nowait)
			}
		}
	}
	for _, head := range analyzeHeads {
		for _, options := range analyzeOptions {
			rows = append(rows, head+options)
		}
		for i, name := range names {
			for j, columns := range []string{" (c)", " (cascade, identity)", ` ("only", "MiXeD", "c,d")`} {
				for _, list := range []string{name + columns, "public.anchor (a), " + name + columns, name + columns + ", ib_other.last (z)"} {
					rows = append(rows, head+analyzeOptions[(i+j)%len(analyzeOptions)]+" "+list)
				}
			}
		}
	}
	rows = append(rows,
		"truncate public.cascade",
		"truncate public.cascade cascade",
		"truncate only (public.identity), ib_other.cascade",
		"truncate only (ib_other.cascade), public.identity restart identity restrict",
		"truncate public.t, only (ib_other.cascade) continue identity cascade",
		"truncate public.t, only (public.u), public.cascade",
		"truncate", "truncate table", "truncate only", "truncate only ()", "truncate table only",
		"lock", "lock table", "lock only", "lock table only", "lock table only ()",
	)
	for _, head := range []string{"truncate", "truncate table", "lock", "lock table", "analyze", "analyse"} {
		for _, rest := range []string{
			" public.t,", " public.t,, public.u", " public.t, only", " public.t, only ()",
			" public.t, only (public.u", " public.t, only (public.u))", " public.t, public.",
			" public.t, public..u", " public.t, *", " public.t, (public.u)",
			" public.t, \"unterminated", " public.t )",
		} {
			rows = append(rows, head+rest)
		}
	}
	for _, tail := range []string{
		" restart", " restart cascade", " restart identity restart identity", " continue",
		" continue identity restart identity", " cascade restrict", " restrict cascade",
		" cascade junk", " restart identity cascade junk", " in share mode", " nowait",
	} {
		rows = append(rows, "truncate public.t, only (ib_other.u)"+tail)
	}
	for _, tail := range []string{
		" in", " in share", " in share mode junk", " in share mode nowait junk",
		" nowait nowait", " cascade", " restart identity", " in bogus mode", " in share nowait mode",
	} {
		rows = append(rows, "lock table public.t, only (ib_other.u)"+tail)
	}
	for _, head := range analyzeHeads {
		for _, tail := range []string{" cascade", " restrict", " restart identity", " nowait", " (c,)", " (c) junk", " (c) (d)", " verbose"} {
			rows = append(rows, head+" public.t, ib_other.u"+tail)
		}
		for _, options := range []string{"()", "(verbose,)", "(verbose true junk)", "(verbose true,, skip_locked)", "(verbose public.t"} {
			rows = append(rows, head+" "+options+" public.t")
		}
	}
	for _, name := range []string{"public.cascade", "public.only", `"Some Schema"."Mixed.Table"`} {
		for _, form := range []string{"(%s)", "only (%s) *", "only %s *"} {
			for _, head := range []string{"truncate ", "lock table ", "analyze ", "analyse "} {
				rows = append(rows, head+fmt.Sprintf(form, name))
			}
		}
	}
	for _, head := range []string{"truncate ", "lock table ", "analyze ", "analyse "} {
		for _, name := range []string{"db.public.t", `"db"."public"."cascade"`} {
			rows = append(rows, head+name, head+"public.anchor, "+name)
		}
	}
	for _, sql := range []string{
		"truncate table only (public.cascade), public.identity restart identity restrict",
		"lock table only (public.cascade), public.identity in access share mode nowait",
		"analyze (verbose true, skip_locked false) public.cascade (identity), public.identity (cascade)",
		"analyse public.cascade (identity), public.identity (cascade)",
	} {
		rows = append(rows, "/* leading */ "+strings.ReplaceAll(sql, " ", "\n/* between */ ")+"; -- trailing\n")
	}
	return rows
}
