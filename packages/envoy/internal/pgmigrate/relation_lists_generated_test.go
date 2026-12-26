package pgmigrate

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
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

func TestReadStatementsConsumesDMLTargetsOrRefusesThem(t *testing.T) {
	t.Parallel()
	rows := generatedDMLRelationTargets()
	var parsed, invalid, unsupported, inherited, only int
	for i, sql := range rows {
		t.Run(fmt.Sprintf("%04d", i), func(t *testing.T) {
			tree, parseErr := parseTree(sql)
			var want []Statement
			supported := false
			if parseErr != nil {
				invalid++
			} else {
				parsed++
				targets := relationListDMLASTTargets(tree)
				if len(targets) == 0 {
					t.Fatalf("libpg_query accepted generated DML without a write target: %s", sql)
				}
				supported = true
				var writes []RelationName
				for _, target := range targets {
					name, ok := relationListASTName(target)
					if !ok {
						supported = false
					}
					writes = append(writes, name)
					if target.GetInh() {
						inherited++
					} else {
						only++
					}
				}
				want = []Statement{DML{Writes: writes}}
				if !supported {
					unsupported++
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
	if parsed == 0 || invalid == 0 || unsupported == 0 || inherited == 0 || only == 0 {
		t.Fatalf("generator missed a DML target class: rows=%d parsed=%d invalid=%d unsupported=%d inherited=%d only=%d", len(rows), parsed, invalid, unsupported, inherited, only)
	}
	t.Logf("%d deterministic DML rows: %d parser-accepted (%d unsupported catalog-qualified forms), %d parser-refused; targets: %d inherited, %d non-inherited", len(rows), parsed, unsupported, invalid, inherited, only)
}

func relationListDMLASTTargets(tree *pg_query.ParseResult) []*pg_query.RangeVar {
	if len(tree.GetStmts()) != 1 {
		return nil
	}
	var targets []*pg_query.RangeVar
	var visit func(protoreflect.Message)
	visit = func(message protoreflect.Message) {
		var target *pg_query.RangeVar
		switch node := message.Interface().(type) {
		case *pg_query.InsertStmt:
			target = node.GetRelation()
		case *pg_query.UpdateStmt:
			target = node.GetRelation()
		case *pg_query.DeleteStmt:
			target = node.GetRelation()
		case *pg_query.MergeStmt:
			target = node.GetRelation()
		}
		if target != nil {
			targets = append(targets, target)
		}
		message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
			switch {
			case field.IsList() && field.Message() != nil:
				list := value.List()
				for i := range list.Len() {
					visit(list.Get(i).Message())
				}
			case !field.IsList() && !field.IsMap() && field.Message() != nil:
				visit(value.Message())
			}
			return true
		})
	}
	visit(tree.GetStmts()[0].GetStmt().ProtoReflect())
	slices.SortStableFunc(targets, func(a, b *pg_query.RangeVar) int {
		return int(a.GetLocation() - b.GetLocation())
	})
	return targets
}

func generatedDMLRelationTargets() []string {
	names := []string{
		"ib_things", "MiXeD", "cascade", "only", "identity", `"select"`,
		"PUBLIC.Things", "public.only", "public.cascade", "ib_other.identity", "pg_temp.cascade",
		`"Some Schema"."Mixed.Table"`, `"s""q"."t""q"`,
	}
	commands := []string{
		"insert into %s (c) values (1)",
		"update %s set c = 1",
		"delete from %s where true",
		"merge into %s using public.ib_source as source on true when matched then delete",
	}
	var rows []string
	for _, name := range names {
		for _, form := range []string{"%s", "%s *", "only %s", "only (%s)"} {
			target := fmt.Sprintf(form, name)
			for _, command := range commands {
				sql := fmt.Sprintf(command, target)
				rows = append(rows, sql, "with changed as ("+sql+" returning c) select * from changed")
			}
		}
	}
	for _, command := range commands {
		for _, target := range []string{
			"", "only", "only ()", "only (public.ib_things", "only (public.ib_things))",
			"public.", "public..ib_things", "*", "(public.ib_things)",
			"only public.ib_things *", "only (public.ib_things) *", "public.ib_things, public.ib_other",
		} {
			sql := fmt.Sprintf(command, target)
			rows = append(rows, sql, "with changed as ("+sql+" returning c) select * from changed")
		}
		for _, target := range []string{"db.public.ib_things", `"db"."public"."cascade"`} {
			sql := fmt.Sprintf(command, target)
			rows = append(rows, sql, "with changed as ("+sql+" returning c) select * from changed")
		}
	}
	rows = append(rows,
		"insert", "insert into", "update", "delete", "delete from", "merge", "merge into",
		"insert into public.ib_things", "insert into public.ib_things (c)",
		"insert into public.ib_things values", "insert into public.ib_things default",
		"update public.ib_things", "update public.ib_things set", "update public.ib_things set c =",
		"update public.ib_things where true", "update public.ib_things (c) set c = 1",
		"delete from public.ib_things where", "delete from public.ib_things using",
		"delete from public.ib_things (c)",
		"merge into public.ib_things", "merge into public.ib_things using",
		"merge into public.ib_things using public.ib_source",
		"merge into public.ib_things using public.ib_source on",
		"merge into public.ib_things using public.ib_source on true",
		"with changed as (delete from only () returning c) insert into public.ib_things select c from changed",
		"with changed as (update only (ib_other.identity) set c = 1 returning c) insert into public.ib_things select c from changed",
		"with changed as (insert into public.ib_things (c) values (1) returning c) update only (ib_other.identity) set c = 2",
		"with changed as (delete from only (ib_other.identity) returning c), changed_again as (update public.ib_things * set c = 1 returning c) insert into public.ib_last select c from changed",
		"insert into public.ib_last (c) with changed as (delete from only (ib_other.identity) returning c) select c from changed",
	)
	for _, sql := range []string{
		"insert into public.cascade as target (c) values (1)",
		"update only (ib_other.identity) as target set c = 1",
		"delete from only (public.cascade) as target using public.ib_source where true",
		"merge into only (ib_other.identity) as target using public.ib_source as source on true when matched then delete",
	} {
		rows = append(rows, "/* leading */ "+strings.ReplaceAll(sql, " ", "\n/* between */ ")+"; -- trailing\n")
	}
	return rows
}

func TestReadPiecesPreservesDMLTemplateQualifiers(t *testing.T) {
	t.Parallel()
	const identifier = "ib_generated_target"
	for _, qualifier := range []string{"ib_other.", "pg_temp.", "public.", ""} {
		for _, command := range []string{
			"insert into %s (c) values (1)",
			"update %s set c = 1",
			"update only (%s) set c = 1",
			"delete from %s * where true",
			"delete from only (%s) where true",
			"merge into %s using public.ib_source as source on true when matched then delete",
			"merge into only (%s) using public.ib_source as source on true when matched then delete",
		} {
			format := fmt.Sprintf(command, qualifier+"%I")
			for _, cte := range []bool{false, true} {
				template := format
				if cte {
					template = "with changed as (" + template + " returning c) select * from changed"
				}
				t.Run(template, func(t *testing.T) {
					concrete := strings.ReplaceAll(template, "%I", `"`+identifier+`"`)
					tree, err := parseTree(concrete)
					if err != nil {
						t.Fatalf("libpg_query refuses the concrete generated template %q: %v", concrete, err)
					}
					targets := relationListDMLASTTargets(tree)
					if len(targets) != 1 || targets[0].GetRelname() != identifier || targets[0].GetCatalogname() != "" {
						t.Fatalf("libpg_query targets for %q = %v; want the single substituted identifier", concrete, targets)
					}
					target := targets[0]
					schema := target.GetSchemaname()
					refused := schema != "" && schema != "public"
					if schema == "public" {
						schema = ""
					}
					want := []RelationName{{Schema: schema, Placeholder: "%I"}}
					sql := "do $$ begin execute format('" + template + "', '" + identifier + "'); end $$"
					reading, err := ReadPieces(sql)
					if err != nil {
						t.Fatalf("ReadPieces(%q): %v", sql, err)
					}
					if len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil || len(reading.Pieces[0].Placed) != 1 {
						t.Fatalf("ReadPieces(%q) = %#v; want one placed template", sql, reading)
					}
					placed := reading.Pieces[0].Placed[0]
					dml, ok := placed.Statement.(DML)
					if !ok || !placed.InBody || !placed.Template || !placed.NameTemplate {
						t.Fatalf("ReadPieces(%q) placed %#v; want a data statement in a name template", sql, placed)
					}
					if !reflect.DeepEqual(dml.Writes, want) {
						t.Errorf("ReadPieces(%q) writes %#v; want parser-derived placeholder targets %#v (inherits=%v)", sql, dml.Writes, want, target.GetInh())
					}
					if why, _ := AnySizeRefusal(placed); (why != "") != refused {
						t.Errorf("AnySizeRefusal(%q) = %q; parser target schema %q requires refusal: %v", sql, why, target.GetSchemaname(), refused)
					}
				})
			}
		}
	}
}
