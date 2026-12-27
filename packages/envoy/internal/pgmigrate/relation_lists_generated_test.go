package pgmigrate

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgparser "github.com/wasilibs/go-pgquery/parser"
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
					refused, unconfined := schema != "public", schema == ""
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
					why, fix := AnySizeRefusal(placed)
					if (why != "") != refused {
						t.Errorf("AnySizeRefusal(%q) = %q; parser target schema %q requires refusal: %v", sql, why, target.GetSchemaname(), refused)
					}
					if confinement := confinementRefusal("writes", want[0]); unconfined && (why != confinement.why || fix != confinement.fix) {
						t.Errorf("AnySizeRefusal(%q) = (%q, %q); an unqualified template write target requires %v", sql, why, fix, confinement)
					}
				})
			}
		}
	}
}

func TestReadPiecesDistinguishesKeywordIdentifierClauseRoles(t *testing.T) {
	for _, query := range []relationSyntaxName{
		{"into_alias", "select 1 as into"},
		{"as_alias", "select 1 as as"},
		{"references_alias", "select 1 as references"},
		{"qualified_into", "select x.into from public.ib_source x"},
		{"qualified_as", "select x.as from public.ib_source x"},
		{"qualified_references", "select x.references from public.ib_source x"},
		{"qualified_into_alias", "select x.into as into from public.ib_source x"},
		{"nested_into", "select (select x.into from public.ib_source x) as into"},
		{"nested_expression", "select coalesce(x.into, 0) as into from public.ib_source x"},
		{"nested_alias", "select source.into from (select 1 as into) source"},
		{"cte_alias", "with source as (select 1 as into) select source.into from source"},
		{"quoted_identifier", `select x."into" as "into" from public.ib_source x`},
		{"into_type_cast", "select null::public.into as into"},
		{"as_type_cast", "select cast(null as public.as) as as"},
		{"references_type_cast", "select null::public.references as references"},
		{"literal_keywords", "select 'into as partition of inherits references' as into"},
	} {
		t.Run("no_creation/"+query.class, func(t *testing.T) {
			for _, depth := range []int{0, 1, 2} {
				t.Run(fmt.Sprintf("outer_%d", depth), func(t *testing.T) {
					sql := strings.Repeat("(", depth) + query.text + strings.Repeat(")", depth)
					assertRelationSyntax(t, sql, sql, nil, false)
				})
			}
		})
	}
	for _, query := range []relationSyntaxName{
		{"field_before_into", "select x.into k into @target@ from public.ib_source x"},
		{"alias_before_into", "select 1 as into into @target@"},
		{"nested_before_into", "select (select x.into from public.ib_source x) as into into @target@"},
		{"expression_before_into", "select coalesce(x.into, 0) as into into @target@ from public.ib_source x"},
		{"cte_before_into", "with source as (select 1 as into) select source.into as into into @target@ from source"},
		{"temporary_into", "select x.into k into temporary @target@ from public.ib_source x"},
		{"quoted_field_before_into", `select x.into k into @target@ from (values (1)) as x("into")`},
		{"ctas_keyword_alias", "create table @target@ as select x.as as references from public.ib_source x"},
		{"ctas_nested_query", "create table @target@ as (select (select x.into from public.ib_source x) as into)"},
	} {
		t.Run("creation/"+query.class, func(t *testing.T) {
			for _, name := range generatedSyntaxNames() {
				t.Run(name.class, func(t *testing.T) {
					for _, depth := range []int{0, 2} {
						if strings.HasPrefix(query.text, "create ") && depth != 0 {
							continue
						}
						t.Run(fmt.Sprintf("outer_%d", depth), func(t *testing.T) {
							template := strings.Repeat("(", depth) + strings.ReplaceAll(query.text, "@target@", name.text) + strings.Repeat(")", depth)
							source, concrete, replacements := renderRelationSyntaxFormat(t, template, "plain", "integer")
							assertRelationSyntax(t, source, concrete, replacements, true)
							if !strings.Contains(template, "%") {
								assertRelationSyntax(t, concrete, concrete, nil, false)
							}
						})
					}
				})
			}
		})
	}
	for _, keyword := range []string{"into", "as", "references", "partition", "of", "inherits"} {
		for _, qualifier := range []string{"public", "ib_other", "pg_temp"} {
			t.Run("target/"+keyword+"/"+qualifier, func(t *testing.T) {
				sql := "create table " + qualifier + "." + keyword + " (v integer)"
				assertRelationSyntax(t, sql, sql, nil, false)
			})
		}
		t.Run("type/"+keyword, func(t *testing.T) {
			for _, sql := range []string{
				"create table public.ib_child (v public." + keyword + ")",
				"create table public.ib_child (v public." + keyword + ") partition by list (v)",
				"create table public.ib_child (v text default ((null::public." + keyword + ")::text))",
				"alter table public.ib_child add column v public." + keyword,
			} {
				t.Run(sql, func(t *testing.T) {
					assertRelationSyntax(t, sql, sql, nil, false)
				})
			}
		})
		for _, parent := range []relationSyntaxName{
			{"public", "public." + keyword},
			{"non_public", "ib_other." + keyword},
			{"temporary", "pg_temp." + keyword},
			{"schema_placeholder", "%I." + keyword},
		} {
			t.Run("parent/"+keyword+"/"+parent.class, func(t *testing.T) {
				for _, form := range []relationSyntaxName{
					{"partition_of", "create table public.ib_child partition of @parent@ for values in (1)"},
					{"partition_of_partitioned", "create table public.ib_child partition of @parent@ for values in (1) partition by list (v)"},
					{"inherits", "create table public.ib_child (v integer) inherits (@parent@)"},
					{"inherits_list", "create table public.ib_child (v integer) inherits (public.ib_first, @parent@, public.ib_last)"},
					{"column_reference", "create table public.ib_child (v public.references references @parent@ (v))"},
					{"table_reference", "create table public.ib_child (v integer, foreign key (v) references @parent@ (v))"},
					{"added_column_reference", "alter table public.ib_child add column v public.references references @parent@ (v)"},
					{"added_table_reference", "alter table public.ib_child add constraint ib_fk foreign key (v) references @parent@ (v)"},
				} {
					t.Run(form.class, func(t *testing.T) {
						template := strings.ReplaceAll(form.text, "@parent@", parent.text)
						source, concrete, replacements := renderRelationSyntaxFormat(t, template, "plain", "integer")
						assertRelationSyntax(t, source, concrete, replacements, true)
						if !strings.Contains(template, "%") {
							assertRelationSyntax(t, concrete, concrete, nil, false)
						}
					})
				}
			})
		}
	}
}

func TestReadPiecesPreservesReferencesAfterPartialDefaults(t *testing.T) {
	for _, expression := range []relationSyntaxName{
		{"dollar_date", "date $$2026-01-01$$"},
		{"tagged_dollar_date", "date $ib_date$2026-01-01$ib_date$"},
		{"plain_date", "date '2026-01-01'"},
		{"parenthesized_date", "(date $$2026-01-01$$)"},
		{"nested_date", "coalesce(date $$2026-01-01$$, date $$2026-01-02$$)"},
	} {
		t.Run(expression.class, func(t *testing.T) {
			for _, target := range []relationSyntaxName{
				{"unqualified", "ib_parent"},
				{"public", "public.ib_parent"},
				{"non_public", "ib_other.ib_parent"},
				{"temporary", "pg_temp.ib_parent"},
				{"keyword_public", "public.references"},
				{"keyword_non_public", "ib_other.references"},
			} {
				t.Run(target.class, func(t *testing.T) {
					for _, form := range []relationSyntaxName{
						{"add_column", "alter table public.ib_child add column d date default @default@ references @parent@ (d)"},
						{"add_implicit_column", "alter table public.ib_child add d date default @default@ constraint ib_fk references @parent@ (d)"},
						{"add_after_reference", "alter table public.ib_child add column d date references public.ib_first (d) default @default@ references @parent@ (d)"},
						{"add_before_check", "alter table public.ib_child add column d date default @default@ check (d is not null) references @parent@ (d)"},
						{"create_column", "create table public.ib_child (d date default @default@ references @parent@ (d))"},
					} {
						t.Run(form.class, func(t *testing.T) {
							sql := strings.ReplaceAll(strings.ReplaceAll(form.text, "@default@", expression.text), "@parent@", target.text)
							assertRelationSyntax(t, sql, sql, nil, false)
						})
					}
				})
			}
		})
	}
}

func TestReadStatementsRetainsMandatoryFactsWithPartialExpressions(t *testing.T) {
	for _, sql := range []string{
		"alter table public.ib_child add column d date default date $$2026-01-01$$",
		"alter table public.ib_child add column d date default date $$2026-01-01$$ references public.ib_parent (d)",
		"alter table public.ib_child add column d date default date $$2026-01-01$$ references ib_other.ib_parent (d)",
		"alter table public.ib_child add column d date default date $$2026-01-01$$ references pg_temp.ib_parent (d)",
		"alter table public.ib_child add column d date references public.ib_first (d) default date $$2026-01-01$$ references ib_other.ib_parent (d)",
		"create table public.ib_child partition of public.as for values in (1)",
		"create table public.ib_child partition of ib_other.as for values in (1)",
		"create table public.ib_child (v public.references) inherits (public.as)",
	} {
		t.Run(sql, func(t *testing.T) {
			readsAsLibpgQueryDoes(t, sql)
		})
	}
}

type relationSyntaxName struct {
	class, text string
}

func generatedSyntaxNames() []relationSyntaxName {
	return []relationSyntaxName{
		{"literal", "ib_literal_target"},
		{"public", "public.ib_literal_target"},
		{"non_public", "ib_other.ib_literal_target"},
		{"temporary", "pg_temp.ib_literal_target"},
		{"placeholder", "%I"},
		{"public_placeholder", "public.%I"},
		{"non_public_placeholder", "ib_other.%I"},
		{"temporary_placeholder", "pg_temp.%I"},
		{"schema_placeholder", "%I.ib_literal_target"},
		{"both_placeholders", "%I.%I"},
	}
}

func TestReadPiecesPreservesGeneratedTargetQualifiers(t *testing.T) {
	for _, command := range []struct {
		name, text string
		cte        bool
	}{
		{"insert", "insert into @target@ (c) values (1)", true},
		{"update", "update @target@ set c = 1", true},
		{"update_only", "update only (@target@) set c = 1", true},
		{"delete", "delete from @target@ * where true", true},
		{"delete_only", "delete from only (@target@) where true", true},
		{"merge", "merge into @target@ using public.ib_source s on true when matched then delete", true},
		{"merge_only", "merge into only (@target@) using public.ib_source s on true when matched then delete", true},
		{"truncate", "truncate table @target@", false},
		{"lock", "lock table @target@ in share mode", false},
		{"analyze", "analyze @target@ (c)", false},
	} {
		t.Run(command.name, func(t *testing.T) {
			for _, name := range generatedSyntaxNames() {
				t.Run(name.class, func(t *testing.T) {
					contexts := []relationSyntaxName{{"direct", "@target@"}}
					if command.cte {
						contexts = append(contexts, relationSyntaxName{"cte", "@target@"})
					} else {
						contexts = append(contexts,
							relationSyntaxName{"first", "@target@, public.ib_last"},
							relationSyntaxName{"middle", "public.ib_first, @target@, public.ib_last"},
							relationSyntaxName{"last", "public.ib_first, @target@"})
					}
					for _, context := range contexts {
						t.Run(context.class, func(t *testing.T) {
							template := strings.ReplaceAll(command.text, "@target@", strings.ReplaceAll(context.text, "@target@", name.text))
							if context.class == "cte" {
								template = "with changed as (" + template + " returning c) select * from changed"
							}
							for _, profile := range []string{"plain", "quoted"} {
								t.Run(profile, func(t *testing.T) {
									source, concrete, replacements := renderRelationSyntaxFormat(t, template, profile, "integer")
									assertRelationSyntax(t, source, concrete, replacements, true)
									if !strings.Contains(template, "%") && profile == "plain" {
										assertRelationSyntax(t, concrete, concrete, nil, false)
									}
								})
							}
						})
					}
				})
			}
		})
	}
}

func TestReadPiecesPreservesParenthesizedQueryCreations(t *testing.T) {
	for _, query := range []relationSyntaxName{
		{"select_into", "select 1 as a into @target@"},
		{"temporary_into", "select 1 as a into temporary @target@"},
		{"unlogged_into", "select 1 as a into unlogged @target@"},
		{"scalar_subquery_into", "select (select 1) as a into @target@"},
		{"from_subquery_into", "select source.a into @target@ from (select 1 as a) source"},
		{"cte_into", "with source as (select 1 as a) select a into @target@ from source"},
	} {
		t.Run(query.class, func(t *testing.T) {
			for _, name := range generatedSyntaxNames() {
				t.Run(name.class, func(t *testing.T) {
					for _, depth := range []int{0, 1, 2} {
						t.Run(fmt.Sprintf("outer_%d", depth), func(t *testing.T) {
							template := strings.Repeat("(", depth) + strings.ReplaceAll(query.text, "@target@", name.text) + strings.Repeat(")", depth)
							source, concrete, replacements := renderRelationSyntaxFormat(t, template, "plain", "integer")
							assertRelationSyntax(t, source, concrete, replacements, true)
							if !strings.Contains(template, "%") {
								assertRelationSyntax(t, concrete, concrete, nil, false)
							}
						})
					}
				})
			}
		})
	}
	for _, query := range []relationSyntaxName{
		{"scalar_subquery", "select (select ib_inner_call ()) as a"},
		{"from_subquery", "select source.a from (select ib_inner_call () as a) source"},
		{"cte_subquery", "with source as (select ib_inner_call () as a) select a from source"},
		{"parenthesized_union", "((select ib_left_call ()) union (select ib_right_call ()))"},
	} {
		t.Run(query.class, func(t *testing.T) {
			assertRelationSyntax(t, query.text, query.text, nil, false)
		})
	}
}

func TestReadPiecesDistinguishesPLpgSQLInto(t *testing.T) {
	for _, query := range []relationSyntaxName{
		{"variable", "select ib_value_call () into v"},
		{"strict_variable", "select ib_value_call () into strict v"},
		{"scalar_subquery", "select (select ib_value_call ()) into v"},
		{"record", "select source.a into r from (select ib_value_call () as a) source"},
		{"cte", "with source as (select ib_value_call () as a) select a into v from source"},
		{"returning", "insert into public.ib_sink (c) values (ib_value_call ()) returning c into v"},
	} {
		t.Run(query.class, func(t *testing.T) {
			const declarations = "declare v integer; r record; "
			body := declarations + "begin " + query.text + "; end"
			source := "do $body$ " + body + " $body$"
			parsed, err := pgparser.ParsePlPgSqlToJSON("create function ib_syntax_into() returns void language plpgsql as $body$ " + body + " $body$")
			if err != nil {
				t.Fatalf("libpg_query refuses generated PL/pgSQL %q: %v", source, err)
			}
			var functions any
			if err := json.Unmarshal([]byte(parsed), &functions); err != nil {
				t.Fatal(err)
			}
			var queries []string
			var visit func(any)
			visit = func(value any) {
				switch value := value.(type) {
				case []any:
					for _, item := range value {
						visit(item)
					}
				case map[string]any:
					if statement, ok := value["PLpgSQL_stmt_execsql"].(map[string]any); ok {
						into, _ := statement["into"].(bool)
						sql, _ := plField(statement, "sqlstmt").(map[string]any)["query"].(string)
						if !into || sql == "" {
							t.Fatalf("PL/pgSQL AST did not place an INTO variable and SQL query: %#v", statement)
						}
						queries = append(queries, sql)
						return
					}
					for _, item := range value {
						visit(item)
					}
				}
			}
			visit(functions)
			if len(queries) != 1 {
				t.Fatalf("PL/pgSQL AST placed %d SQL queries; want one", len(queries))
			}
			assertRelationSyntax(t, source, queries[0], nil, false)
		})
	}
}

func TestReadPiecesPreservesCallsInRelationContexts(t *testing.T) {
	for _, slot := range []relationSyntaxName{
		{"on_call", "select 1 from public.ib_left l join public.ib_right r on @name@ (l.c) is not null"},
		{"on_relation", "create index ib_index on @name@ (c)"},
		{"join_call", "select 1 from public.ib_left l cross join @name@ () f"},
		{"join_relation", "select 1 from public.ib_left l join @name@ r on true"},
		{"from_call", "select * from @name@ ()"},
		{"from_relation", "select * from @name@"},
		{"into_relation", "insert into @name@ (c) values (1)"},
		{"into_call", "insert into public.ib_sink (c) select @name@ (1)"},
		{"table_relation", "create table @name@ (c integer)"},
		{"table_call", "create table public.ib_created as select @name@ (1) as c"},
		{"references_relation", "create table public.ib_created (c integer references @name@ (c))"},
		{"references_list", "create table public.ib_created (a integer references public.ib_first (c), b integer references @name@ (c), foreign key (a) references public.ib_last (c))"},
		{"references_call", "create table public.ib_created (c integer references public.ib_parent (c) check (@name@ (c) is not null))"},
		{"add_column_references", "alter table public.ib_existing add column c integer references @name@ (c)"},
		{"add_column_implicit_references", "alter table public.ib_existing add c integer references @name@ (c)"},
		{"add_foreign_key_references", "alter table public.ib_existing add foreign key (c) references @name@ (c)"},
		{"add_constraint_references", "alter table public.ib_existing add constraint ib_fk foreign key (c) references @name@ (c) not valid"},
		{"add_column_references_list", "alter table public.ib_existing add column c integer references public.ib_first (c) references @name@ (c) references public.ib_last (c)"},
		{"add_references_subcommands", "alter table public.ib_existing add column a integer references public.ib_first (c), add constraint ib_fk foreign key (b) references @name@ (c), add foreign key (d) references public.ib_last (c)"},
	} {
		t.Run(slot.class, func(t *testing.T) {
			for _, name := range generatedSyntaxNames() {
				t.Run(name.class, func(t *testing.T) {
					template := strings.ReplaceAll(slot.text, "@name@", name.text)
					for _, profile := range []string{"plain", "quoted", "query_function"} {
						t.Run(profile, func(t *testing.T) {
							source, concrete, replacements := renderRelationSyntaxFormat(t, template, profile, "integer")
							assertRelationSyntax(t, source, concrete, replacements, true)
							if !strings.Contains(template, "%") && profile == "plain" {
								assertRelationSyntax(t, concrete, concrete, nil, false)
							}
						})
					}
				})
			}
		})
	}
}

func TestReadPiecesPreservesSafeFormatSlots(t *testing.T) {
	slots := []relationSyntaxName{
		{"literal_values", "insert into public.ib_sink (a, b) values (%L, %L)"},
		{"identifier_and_values", "insert into %I (a, b) values (%L, %s)"},
		{"public_identifier_and_values", "insert into public.%I (a, b) values (%L, %s)"},
		{"keyword_identifier", "insert into %I (a, b) values (%L, %L)"},
		{"public_keyword_identifier", "insert into public.%I (a, b) values (%L, %L)"},
		{"dotted_identifier", "insert into %I (a, b) values (%L, %L)"},
		{"public_dotted_identifier", "insert into public.%I (a, b) values (%L, %L)"},
		{"null_literal", "insert into public.ib_sink (a, b) values (%L, %L)"},
		{"integer_value", "update public.ib_sink set c = %s where a = %L"},
		{"role_setting", "alter role %I in database %I set statement_timeout = %L"},
		{"create_role", "create role %I nologin"},
		{"grant_role", "grant %I to %I"},
		{"revoke_role", "revoke %I from %I"},
	}
	slots = append(slots,
		relationSyntaxName{"user_setting", "alter user %I in database %I set statement_timeout = %L"},
		relationSyntaxName{"join_column_identifier", "insert into public.ib_sink (a) select a.id from ib_a a join ib_b b on a.%I = b.id"},
		relationSyntaxName{"nullable_integer_operand", "select (%s + 1)"},
		relationSyntaxName{"two_nullable_integer_operands", "select (%s + 1), (%s + 2)"},
		relationSyntaxName{"call_gap", "select (ib_hidden %s (1))"},
		relationSyntaxName{"nested_call_gap", "select coalesce((ib_hidden %s (1)), 0)"},
		relationSyntaxName{"setting_call_gap", "values (pg_catalog.set_config %s (%L,%L,true))"},
		relationSyntaxName{"two_call_gaps", "select (ib_hidden %s %s (1))"},
		relationSyntaxName{"mixed_operand_and_call_gap", "select (%s + 1), (ib_hidden %s (1))"},
		relationSyntaxName{"role_database_keyword", "alter role ib_reader in %I ib_database set search_path to pg_catalog"},
		relationSyntaxName{"user_database_keyword", "alter user ib_reader in %I ib_database set search_path to pg_catalog"},
		relationSyntaxName{"role_nullable_before_in", "alter role ib_reader %s in database %I set search_path to pg_catalog"},
		relationSyntaxName{"user_nullable_before_in", "alter user ib_reader %s in database %I set search_path to pg_catalog"},
		relationSyntaxName{"role_nullable_database_gap", "alter role ib_reader in %s database %I set search_path to pg_catalog"},
		relationSyntaxName{"user_nullable_database_gap", "alter user ib_reader in %s database %I set search_path to pg_catalog"},
		relationSyntaxName{"role_two_nullable_database_gaps", "alter role ib_reader in %s database %s ib_database set search_path to pg_catalog"},
		relationSyntaxName{"user_two_nullable_database_gaps", "alter user ib_reader in %s database %s ib_database set search_path to pg_catalog"},
		relationSyntaxName{"preserve_add_column_integer_default", "alter table public.ib_sink add column preserved integer default %s"},
		relationSyntaxName{"preserve_index_integer_predicate", "create index ib_preserved on public.ib_sink (c) where c > %s"},
		relationSyntaxName{"preserve_index_integer_option", "create index ib_preserved on public.ib_sink (c) with (fillfactor = %s)"},
		relationSyntaxName{"preserve_create_table_integer_option", "create table public.ib_preserved (c integer) with (fillfactor = %s)"},
		relationSyntaxName{"preserve_alter_type_integer_using", "alter table public.ib_sink alter column c type bigint using c + %s"},
		relationSyntaxName{"preserve_extract_arguments", "select extract(epoch from %L ::timestamp), public.extract(%L)"},
		relationSyntaxName{"preserve_substring_arguments", "select substring(%L from %s)"},
		relationSyntaxName{"preserve_grant_column_identifier", "grant select (%I) on public.ib_sink to ib_reader"},
		relationSyntaxName{"preserve_grant_schema_identifier", "grant select on all tables in schema %I to ib_reader"},
		relationSyntaxName{"preserve_policy_value", "create policy ib_preserved on public.ib_sink using (c::text = %L)"},
		relationSyntaxName{"preserve_trigger_name", "create trigger %I before insert on public.ib_sink for each row execute function public.ib_hook()"},
		relationSyntaxName{"preserve_trigger_value", "create trigger ib_preserved before insert on public.ib_sink for each row when (new.c::text = %L) execute function public.ib_hook()"},
		relationSyntaxName{"preserve_extension_identifier", "create extension %I"},
		relationSyntaxName{"preserve_set_default_integer", "alter table public.ib_sink alter column c set default %s"},
		relationSyntaxName{"preserve_range_subtype", "create type public.ib_preserved as range (subtype = %I)"},
		relationSyntaxName{"preserve_composite_attribute", "create type public.ib_preserved as (%I integer)"},
		relationSyntaxName{"preserve_window_frame", "select sum(c) over (order by c rows %s preceding) from public.ib_sink"},
		relationSyntaxName{"preserve_cycle_identifier", "with recursive walk(n) as (select 1 union all select n + 1 from walk where n < 2) cycle n set %I using path select n from walk"},
		relationSyntaxName{"preserve_comment_arguments", "comment on function public.ib_hook(integer) is %L"},
		relationSyntaxName{"preserve_sequence_integer_option", "create sequence public.ib_preserved increment by %s"},
		relationSyntaxName{"preserve_parenthesized_order", "(select c from public.ib_sink) order by %I"},
		relationSyntaxName{"preserve_cast_type", "select cast(%L as %I)"},
		relationSyntaxName{"preserve_domain_integer_default_check", "create domain public.ib_preserved as integer default %s check (value > %s)"},
		relationSyntaxName{"preserve_aggregate_options", "select sum(c) filter (where c > %s) from public.ib_sink"},
		relationSyntaxName{"preserve_xml_document", "select xmlparse(document %L preserve whitespace)"},
		relationSyntaxName{"preserve_restrict_add_column_identifier", "alter table public.ib_sink add column preserved integer default %I"},
		relationSyntaxName{"preserve_restrict_add_column_literal", "alter table public.ib_sink add column preserved integer default %L"},
		relationSyntaxName{"preserve_restrict_using_identifier", "alter table public.ib_sink alter column c type bigint using %I"},
		relationSyntaxName{"preserve_restrict_using_literal", "alter table public.ib_sink alter column c type bigint using %L"},
		relationSyntaxName{"residual_xmltable_path_not_null", "select x.a from xmltable(%L passing (%L ::xml) columns a integer path %L not null) as x"},
		relationSyntaxName{"residual_xmltable_default_not_null", "select x.a from xmltable(%L passing (%L ::xml) columns a text default %L not null) as x"},
		relationSyntaxName{"residual_xmltable_nullable_options", "select x.a from xmltable(%L passing (%L ::xml) columns a integer path %L default %L null) as x"},
		relationSyntaxName{"residual_comment_cast", "comment on cast (integer as bigint) is %L"},
		relationSyntaxName{"residual_comment_operator", "comment on operator + (integer, integer) is %L"},
		relationSyntaxName{"residual_comment_opclass", "comment on operator class int4_ops using btree is %L"},
		relationSyntaxName{"residual_comment_opfamily", "comment on operator family integer_ops using btree is %L"},
		relationSyntaxName{"residual_comment_large_object", "comment on large object 123 is %L"},
		relationSyntaxName{"residual_comment_transform", "comment on transform for integer language plpgsql is %L"},
		relationSyntaxName{"residual_comment_language", "comment on procedural language plpgsql is %L"},
		relationSyntaxName{"residual_restrict_comment_target", "comment on cast (%I as bigint) is %L"},
		relationSyntaxName{"residual_index_opclass_integer", "create index ib_residual on public.ib_sink using gist (c gist_trgm_ops (siglen = %s))"},
		relationSyntaxName{"residual_index_expression_opclass_integer", "create index ib_residual on public.ib_sink using gist ((lower(c)) collate public.ib_collation gist_trgm_ops (siglen = %s))"},
		relationSyntaxName{"residual_exclude_opclass_integer", "alter table public.ib_sink add constraint ib_residual exclude using gist (c gist_trgm_ops (siglen = %s) with =)"},
		relationSyntaxName{"residual_create_exclude_opclass_integer", "create table public.ib_residual (c text, constraint ib_residual exclude using gist (c gist_trgm_ops (siglen = %s) with =))"},
		relationSyntaxName{"residual_restrict_opclass_literal", "create index ib_residual on public.ib_sink using gist (c gist_trgm_ops (siglen = %L))"},
		relationSyntaxName{"residual_view_owner", "alter view public.ib_view owner to %I"},
		relationSyntaxName{"residual_sequence_owner", "alter sequence public.ib_sequence owner to %I"},
		relationSyntaxName{"residual_syntax_separator_controls", "select position(%L in %L), substring(%L similar %L escape %L), json_array(%L absent on null), json_array(%L format json null on null), pg_catalog.similar_to_escape(%L)"},
		relationSyntaxName{"preserve_join_using_identifier", "select %L from public.ib_left a join public.ib_right b using (%I)"},
		relationSyntaxName{"preserve_for_read_only", "select %L for read only"},
		relationSyntaxName{"preserve_tablesample_integer", "select %L from public.ib_source tablesample system (%s) repeatable (%s)"},
		relationSyntaxName{"preserve_overriding_value", "insert into public.ib_sink overriding system value values (%L)"},
		relationSyntaxName{"preserve_create_user_identifier", "create user %I nologin"},
	)
	for _, predicate := range []relationSyntaxName{
		{"is_null", "%L is null"},
		{"is_not_null", "%L is not null"},
		{"is_json", "%L is json"},
		{"is_not_json", "%L is not json"},
		{"is_document", "%L ::xml is document"},
		{"is_not_document", "%L ::xml is not document"},
		{"distinct_from", "%L is distinct from %L"},
		{"not_distinct_from", "%L is not distinct from %L"},
		{"not_in", "%L not in (%L)"},
		{"similar_to", "%L similar to %L"},
	} {
		slots = append(slots, relationSyntaxName{"residual_syntax_" + predicate.class, "select json_array(" + predicate.text + " null on null)"})
	}
	for _, slot := range slots {
		t.Run(slot.class, func(t *testing.T) {
			integerTypes := []string{"smallint", "integer", "int", "bigint"}
			preserve := strings.HasPrefix(slot.class, "preserve_") || strings.HasPrefix(slot.class, "residual_")
			if preserve && !strings.Contains(slot.text, "%s") {
				integerTypes = []string{"integer"}
			}
			for _, integerType := range integerTypes {
				t.Run(integerType, func(t *testing.T) {
					profiles := []string{"plain", "quoted"}
					refusal := ""
					bodyDDL := false
					if preserve {
						profiles = []string{"plain"}
						switch slot.class {
						case "preserve_add_column_integer_default", "preserve_index_integer_predicate", "preserve_alter_type_integer_using", "preserve_set_default_integer", "preserve_sequence_integer_option", "preserve_domain_integer_default_check":
							bodyDDL = true
						case "preserve_index_integer_option", "preserve_create_table_integer_option":
							profiles, bodyDDL = []string{"positive_integer"}, true
						case "preserve_extract_arguments":
							profiles = []string{"timestamp_literal"}
						case "preserve_substring_arguments", "preserve_window_frame", "preserve_tablesample_integer":
							profiles = []string{"positive_integer"}
						case "preserve_grant_column_identifier", "preserve_grant_schema_identifier", "preserve_trigger_name", "preserve_extension_identifier", "preserve_composite_attribute", "preserve_cycle_identifier", "preserve_parenthesized_order", "preserve_join_using_identifier", "preserve_create_user_identifier":
							profiles = []string{"plain", "quoted", "database_keyword"}
						case "preserve_policy_value", "preserve_trigger_value", "preserve_comment_arguments":
							profiles, bodyDDL = []string{"plain", "quoted"}, true
						case "preserve_range_subtype", "preserve_cast_type":
							profiles = []string{"integer_type"}
						case "preserve_xml_document":
							profiles = []string{"xml_literal"}
						case "preserve_restrict_add_column_identifier", "preserve_restrict_add_column_literal", "preserve_restrict_using_identifier", "preserve_restrict_using_literal":
							profiles, refusal = []string{"integer_type"}, "template"
						case "residual_xmltable_path_not_null", "residual_xmltable_default_not_null", "residual_xmltable_nullable_options":
							profiles = []string{"xmltable_values"}
						case "residual_syntax_is_document", "residual_syntax_is_not_document":
							profiles = []string{"xml_literal"}
						case "residual_syntax_separator_controls":
							profiles = []string{"syntax_separators"}
						case "residual_comment_cast", "residual_comment_operator", "residual_comment_opclass", "residual_comment_opfamily", "residual_comment_large_object", "residual_comment_transform", "residual_comment_language":
							bodyDDL = true
						case "residual_index_opclass_integer", "residual_index_expression_opclass_integer", "residual_exclude_opclass_integer", "residual_create_exclude_opclass_integer":
							profiles, bodyDDL = []string{"positive_integer"}, true
						case "residual_view_owner", "residual_sequence_owner":
							profiles = []string{"plain", "quoted", "database_keyword"}
						case "residual_restrict_comment_target", "residual_restrict_opclass_literal":
							profiles, refusal = []string{"integer_type"}, "template"
						}
					}
					switch slot.class {
					case "keyword_identifier", "public_keyword_identifier":
						profiles = []string{"keyword"}
					case "dotted_identifier", "public_dotted_identifier":
						profiles = []string{"dotted"}
					case "null_literal":
						profiles = []string{"null"}
					case "role_setting", "user_setting":
						profiles = append(profiles, "database_keyword")
					case "join_column_identifier":
						profiles = append(profiles, "database_keyword")
						refusal = "callee"
					case "nullable_integer_operand":
						profiles = []string{"plain", "integers_null"}
					case "two_nullable_integer_operands":
						profiles = []string{"plain", "integers_null", "integer_first_null", "integer_second_null"}
					case "call_gap", "nested_call_gap", "setting_call_gap":
						profiles = []string{"plain", "integers_null"}
						refusal = "template"
					case "two_call_gaps", "mixed_operand_and_call_gap":
						profiles = []string{"plain", "integers_null", "integer_first_null", "integer_second_null"}
						refusal = "template"
					case "role_database_keyword", "user_database_keyword":
						profiles = []string{"database_keyword", "quoted"}
						refusal = "keyword"
					case "role_nullable_database_gap", "user_nullable_database_gap", "role_nullable_before_in", "user_nullable_before_in":
						profiles = []string{"plain", "integers_null"}
						refusal = "keyword"
					case "role_two_nullable_database_gaps", "user_two_nullable_database_gaps":
						profiles = []string{"plain", "integers_null", "integer_first_null", "integer_second_null"}
						refusal = "keyword"
					}
					for _, profile := range profiles {
						t.Run(profile, func(t *testing.T) {
							source, concrete, replacements := renderRelationSyntaxFormat(t, slot.text, profile, integerType)
							valid := true
							switch slot.class {
							case "call_gap", "nested_call_gap", "setting_call_gap", "two_call_gaps", "role_nullable_database_gap", "user_nullable_database_gap", "role_nullable_before_in", "user_nullable_before_in", "role_two_nullable_database_gaps", "user_two_nullable_database_gaps":
								valid = profile == "integers_null"
							case "mixed_operand_and_call_gap":
								valid = profile == "integers_null" || profile == "integer_second_null"
							case "role_database_keyword", "user_database_keyword":
								valid = profile == "database_keyword"
							}
							if preserve {
								assertRelationSyntax(t, concrete, concrete, nil, false, relationSyntaxRefusal{preserve: true})
							}
							assertRelationSyntax(t, source, concrete, replacements, true, relationSyntaxRefusal{class: refusal, valid: valid, preserve: preserve, bodyDDL: bodyDDL})
							if slot.class == "preserve_extract_arguments" {
								control := `select public.extract(1), "extract"(1)`
								assertRelationSyntax(t, control, control, nil, false, relationSyntaxRefusal{preserve: true})
							}
							if (slot.class == "dotted_identifier" || slot.class == "public_dotted_identifier") && !strings.Contains(concrete, `"ib_schema.ib_identifier_1"`) {
								t.Fatalf("PostgreSQL %%I must quote a dotted value as one identifier: %q", concrete)
							}
						})
					}
				})
			}
		})
	}
}

func renderRelationSyntaxFormat(t *testing.T, template, profile, integerType string) (source, concrete string, replacements map[int]string) {
	t.Helper()
	var rendered strings.Builder
	var arguments, declarations []string
	replacements = map[int]string{}
	integer := 0
	for i := 0; i < len(template); i++ {
		if template[i] != '%' {
			rendered.WriteByte(template[i])
			continue
		}
		i++
		if i == len(template) {
			t.Fatalf("generator ended a format template with %%: %q", template)
		}
		argument := len(arguments) + 1
		switch template[i] {
		case 'I':
			value := fmt.Sprintf("ib_identifier_%d", argument)
			switch profile {
			case "quoted":
				value = fmt.Sprintf("Ib.\"identifier\" %d", argument)
			case "query_function":
				value = "query_to_xml"
			case "keyword":
				value = "select"
			case "database_keyword":
				value = "database"
			case "dotted":
				value = fmt.Sprintf("ib_schema.ib_identifier_%d", argument)
			case "integer_type":
				value = "int4"
			}
			if i+1 < len(template) && template[i+1] == '.' {
				value = "ib_other"
				if profile == "quoted" {
					value = "public"
				} else if profile == "query_function" {
					value = "pg_temp"
				}
			}
			identifier := value
			if strings.ContainsAny(value, ". \"") || value == "select" {
				identifier = `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
			}
			replacements[rendered.Len()] = "%I"
			rendered.WriteString(identifier)
			arguments = append(arguments, relationSyntaxLiteral(value))
		case 'L':
			value := fmt.Sprintf("literal '%d' payload", argument)
			switch profile {
			case "timestamp_literal":
				value = "2026-01-01 00:00:00"
			case "integer_type":
				value = "1"
			case "xml_literal":
				value = "<probe/>"
			case "xmltable_values":
				values := []string{"/probe", "<probe><a>7</a></probe>", "a", "0"}
				value = values[argument-1]
			case "syntax_separators":
				values := []string{"a", "abc", "abc", "(a)(b)(c)", "!", "1", "1", "a"}
				value = values[argument-1]
			}
			if profile == "quoted" {
				value += ` \ payload`
			}
			if profile == "null" {
				rendered.WriteString("NULL")
				arguments = append(arguments, "NULL")
				continue
			}
			rendered.WriteString(relationSyntaxLiteral(value))
			arguments = append(arguments, relationSyntaxLiteral(value))
		case 's':
			integer++
			name := fmt.Sprintf("ib_integer_%d", argument)
			value := strconv.Itoa(-7 * argument)
			if profile == "positive_integer" {
				value = strconv.Itoa(7 * argument)
			}
			null := profile == "integers_null" || profile == "integer_first_null" && integer == 1 || profile == "integer_second_null" && integer == 2
			if null {
				declarations = append(declarations, name+" "+integerType+";")
			} else {
				declarations = append(declarations, name+" "+integerType+" := "+value+";")
				rendered.WriteString(value)
			}
			arguments = append(arguments, name)
		default:
			t.Fatalf("generator used an unsupported format placeholder %%%c", template[i])
		}
	}
	declaration := ""
	if len(declarations) != 0 {
		declaration = "declare " + strings.Join(declarations, " ") + " "
	}
	args := ""
	if len(arguments) != 0 {
		args = ", " + strings.Join(arguments, ", ")
	}
	source = "do $body$ " + declaration + "begin execute format(" + relationSyntaxLiteral(template) + args + "); end $body$"
	return source, rendered.String(), replacements
}

func relationSyntaxLiteral(value string) string {
	prefix := ""
	if strings.Contains(value, `\`) {
		prefix = "E"
		value = strings.ReplaceAll(value, `\`, `\\`)
	}
	return prefix + "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

type relationSyntaxRefusal struct {
	class    string
	valid    bool
	preserve bool
	bodyDDL  bool
}

type relationSyntaxReading struct {
	statements    []Statement
	calls         []RelationName
	retainedCalls []RelationName
	mustRefuse    bool
	unknownCall   bool
	confinement   map[int]anySize
}

func relationSyntaxObjectStart(t *testing.T, concrete string, at int) int {
	t.Helper()
	quoted := false
	for i := at; i >= 0 && i < len(concrete); i++ {
		switch concrete[i] {
		case '"':
			if quoted && i+1 < len(concrete) && concrete[i+1] == '"' {
				i++
			} else {
				quoted = !quoted
			}
		case '.':
			if !quoted {
				return i + 1
			}
		}
	}
	t.Fatalf("no schema separator after PostgreSQL AST name location %d in %q", at, concrete)
	return 0
}

func relationSyntaxAST(t *testing.T, concrete string, replacements map[int]string) relationSyntaxReading {
	t.Helper()
	tree, err := parseTree(concrete)
	if err != nil || len(tree.GetStmts()) != 1 {
		t.Fatalf("libpg_query refuses generated SQL %q: %v", concrete, err)
	}
	reading := relationSyntaxReading{confinement: map[int]anySize{}}
	name := func(n RelationName, relation bool, at int32) RelationName {
		objectAt := int(at)
		var schemaPlaceholder string
		if n.Schema != "" {
			schemaPlaceholder = replacements[objectAt]
			objectAt = relationSyntaxObjectStart(t, concrete, objectAt)
		}
		if relation && (schemaPlaceholder != "" || n.Schema != "" && n.Schema != "public") {
			reading.mustRefuse = true
		}
		placeholder := replacements[objectAt]
		if schemaPlaceholder != "" {
			n.Placeholder, n.SchemaPlaceholder = schemaPlaceholder, schemaPlaceholder
			n.Schema = ""
		}
		if n.Schema == "public" {
			n.Schema = ""
		}
		if placeholder != "" {
			n.Placeholder = placeholder
			n.Name = ""
		}
		return n
	}
	relation := func(rv *pg_query.RangeVar) RelationName {
		_, ok := relationListASTName(rv)
		if !ok {
			t.Fatalf("generated SQL has an unsupported AST relation: %q: %v", concrete, rv)
		}
		return name(RelationName{Schema: rv.GetSchemaname(), Name: rv.GetRelname()}, true, rv.GetLocation())
	}
	unconfined := func(rv *pg_query.RangeVar) bool {
		return rv.GetSchemaname() == "" && replacements[int(rv.GetLocation())] != ""
	}
	references := func(scope protoreflect.Message) []RelationName {
		var targets []*pg_query.RangeVar
		visitMessages(scope, func(message protoreflect.Message) {
			if constraint, ok := message.Interface().(*pg_query.Constraint); ok && constraint.GetPktable() != nil {
				targets = append(targets, constraint.GetPktable())
			}
		})
		slices.SortStableFunc(targets, func(a, b *pg_query.RangeVar) int {
			return int(a.GetLocation() - b.GetLocation())
		})
		var names []RelationName
		for _, target := range targets {
			names = append(names, relation(target))
		}
		return names
	}
	node := tree.GetStmts()[0].GetStmt()
	var writes []RelationName
	var confinement anySize
	for _, target := range relationListDMLASTTargets(tree) {
		write := relation(target)
		if confinement.why == "" && unconfined(target) {
			confinement = confinementRefusal("writes", write)
		}
		writes = append(writes, write)
	}
	create := func(rv *pg_query.RangeVar, ifNotExists bool) {
		target := relation(rv)
		temporary := rv.GetRelpersistence() == "t" || target.Schema == "pg_temp"
		reading.mustRefuse = reading.mustRefuse || temporary
		reading.statements = append(reading.statements, CreateTable{Table: target, Temporary: temporary, IfNotExists: ifNotExists})
	}
	if len(writes) != 0 {
		if confinement.why != "" {
			reading.confinement[len(reading.statements)] = confinement
		}
		reading.statements = append(reading.statements, DML{Writes: writes})
	}
	switch n := node.GetNode().(type) {
	case *pg_query.Node_SelectStmt:
		if into := n.SelectStmt.GetIntoClause(); into != nil {
			create(into.GetRel(), false)
		} else if len(writes) == 0 {
			reading.statements = append(reading.statements, DML{})
		}
	case *pg_query.Node_InsertStmt, *pg_query.Node_UpdateStmt, *pg_query.Node_DeleteStmt, *pg_query.Node_MergeStmt:
	case *pg_query.Node_TruncateStmt, *pg_query.Node_LockStmt, *pg_query.Node_VacuumStmt:
		statements, ok := relationListASTStatements(tree)
		if !ok {
			t.Fatalf("generated SQL is not a supported AST relation list: %q", concrete)
		}
		var targets []*pg_query.RangeVar
		switch n := node.GetNode().(type) {
		case *pg_query.Node_TruncateStmt:
			for _, target := range n.TruncateStmt.GetRelations() {
				targets = append(targets, target.GetRangeVar())
			}
		case *pg_query.Node_LockStmt:
			for _, target := range n.LockStmt.GetRelations() {
				targets = append(targets, target.GetRangeVar())
			}
		case *pg_query.Node_VacuumStmt:
			for _, target := range n.VacuumStmt.GetRels() {
				targets = append(targets, target.GetVacuumRelation().GetRelation())
			}
		}
		for i, st := range statements {
			switch st := st.(type) {
			case Truncate:
				st.Table = relation(targets[i])
				if unconfined(targets[i]) {
					st.refusal = confinementRefusal("writes", st.Table)
					reading.confinement[len(reading.statements)] = st.refusal
				}
				reading.statements = append(reading.statements, st)
			case TableStatement:
				rv := targets[i]
				st.Table = name(RelationName{Schema: rv.GetSchemaname(), Name: rv.GetRelname()}, st.Kind == TableLock, rv.GetLocation())
				if st.Kind == TableLock && unconfined(rv) {
					st.refusal = confinementRefusal("locks", st.Table)
					reading.confinement[len(reading.statements)] = st.refusal
				}
				reading.statements = append(reading.statements, st)
			}
		}
	case *pg_query.Node_CreateStmt:
		create(n.CreateStmt.GetRelation(), n.CreateStmt.GetIfNotExists())
		created := reading.statements[len(reading.statements)-1].(CreateTable)
		created.Partitioned = n.CreateStmt.GetPartspec() != nil
		for _, parent := range n.CreateStmt.GetInhRelations() {
			if n.CreateStmt.GetPartbound() != nil {
				created.PartitionOf = relation(parent.GetRangeVar())
			} else {
				created.Inherits = append(created.Inherits, relation(parent.GetRangeVar()))
			}
		}
		created.References = references(n.CreateStmt.ProtoReflect())
		reading.statements[len(reading.statements)-1] = created
	case *pg_query.Node_AlterTableStmt:
		table := relation(n.AlterTableStmt.GetRelation())
		for _, command := range n.AlterTableStmt.GetCmds() {
			if n.AlterTableStmt.GetObjtype() == pg_query.ObjectType_OBJECT_VIEW || n.AlterTableStmt.GetObjtype() == pg_query.ObjectType_OBJECT_SEQUENCE {
				if command.GetAlterTableCmd().GetSubtype() != pg_query.AlterTableType_AT_ChangeOwner {
					t.Fatalf("generator has no expectation for non-owner VIEW/SEQUENCE alteration: %q", concrete)
				}
				reading.statements = append(reading.statements, NoTable{})
				continue
			}
			cmd := command.GetAlterTableCmd()
			targets := references(command.ProtoReflect())
			switch cmd.GetSubtype() {
			case pg_query.AlterTableType_AT_AddColumn:
				column := addedColumn(cmd.GetDef().GetColumnDef(), &libpgQueryWalk{})
				reading.statements = append(reading.statements, AddColumn{Table: table, Column: column, References: targets})
			case pg_query.AlterTableType_AT_ColumnDefault, pg_query.AlterTableType_AT_AddIdentity:
				reading.statements = append(reading.statements, TableStatement{Kind: TableSafeAlter, Table: table, Column: cmd.GetName()})
			case pg_query.AlterTableType_AT_AlterColumnType:
				definition := cmd.GetDef().GetColumnDef()
				schema, typ, dimensions, modifiers := typeParts(definition.GetTypeName())
				reading.statements = append(reading.statements, AlterColumnType{Table: table, Column: cmd.GetName(), Type: typ, TypeSchema: schema, TypeArrayDimensions: dimensions, TypeModifiers: modifiers, Using: definition.GetRawDefault() != nil})
			case pg_query.AlterTableType_AT_AddConstraint:
				constraint := cmd.GetDef().GetConstraint()
				switch constraint.GetContype() {
				case pg_query.ConstrType_CONSTR_FOREIGN:
					reading.statements = append(reading.statements, TableStatement{Kind: TableSafeAlter, Table: table, References: targets})
				case pg_query.ConstrType_CONSTR_EXCLUSION:
					reading.statements = append(reading.statements, AddIndexConstraint{Table: table, Kind: ConstraintExclusion, Name: constraint.GetConname()})
				default:
					t.Fatalf("generator has no expectation for ALTER TABLE constraint %v: %q", constraint, concrete)
				}
			default:
				t.Fatalf("generator has no expectation for ALTER TABLE subtype %v: %q", cmd.GetSubtype(), concrete)
			}
		}
	case *pg_query.Node_CreateTableAsStmt:
		create(n.CreateTableAsStmt.GetInto().GetRel(), n.CreateTableAsStmt.GetIfNotExists())
	case *pg_query.Node_IndexStmt:
		s := n.IndexStmt
		reading.statements = append(reading.statements, IndexBuildStatement{Table: relation(s.GetRelation()), Index: name(RelationName{Name: s.GetIdxname()}, false, -1), Unique: s.GetUnique(), Concurrent: s.GetConcurrent(), Only: !s.GetRelation().GetInh()})
	case *pg_query.Node_CreateRoleStmt, *pg_query.Node_GrantRoleStmt, *pg_query.Node_AlterRoleSetStmt:
		reading.statements = append(reading.statements, NoTable{ChangesRole: true})
	case *pg_query.Node_GrantStmt:
		grant := n.GrantStmt
		kind := TableGrant
		if !grant.GetIsGrant() {
			kind = TableRevoke
		}
		if grant.GetTargtype() == pg_query.GrantTargetType_ACL_TARGET_OBJECT && grant.GetObjtype() == pg_query.ObjectType_OBJECT_TABLE {
			for _, object := range grant.GetObjects() {
				reading.statements = append(reading.statements, TableStatement{Kind: kind, Table: relation(object.GetRangeVar())})
			}
		} else {
			reading.statements = append(reading.statements, TableStatement{Kind: kind})
		}
	case *pg_query.Node_CreatePolicyStmt:
		reading.statements = append(reading.statements, TableStatement{Kind: TablePolicy, Table: relation(n.CreatePolicyStmt.GetTable())})
	case *pg_query.Node_CreateTrigStmt:
		reading.statements = append(reading.statements, TableStatement{Kind: TableCreateTrigger, Table: relation(n.CreateTrigStmt.GetRelation())})
		parts := stringParts(n.CreateTrigStmt.GetFuncname())
		call := RelationName{Name: parts[len(parts)-1]}
		if len(parts) > 1 && parts[len(parts)-2] != "public" {
			call.Schema = parts[len(parts)-2]
		}
		reading.calls = append(reading.calls, call)
		reading.retainedCalls = append(reading.retainedCalls, call)
	case *pg_query.Node_CreateRangeStmt:
		parts := stringParts(n.CreateRangeStmt.GetTypeName())
		reading.statements = append(reading.statements, CreateType{Type: RelationName{Name: parts[len(parts)-1]}})
	case *pg_query.Node_CompositeTypeStmt:
		reading.statements = append(reading.statements, CreateType{Type: relation(n.CompositeTypeStmt.GetTypevar())})
	case *pg_query.Node_CreateDomainStmt:
		parts := stringParts(n.CreateDomainStmt.GetDomainname())
		reading.statements = append(reading.statements, AlterDomain{Domain: RelationName{Name: parts[len(parts)-1]}})
	case *pg_query.Node_CommentStmt:
		comment := TableStatement{Kind: TableComment}
		if n.CommentStmt.GetObjtype() == pg_query.ObjectType_OBJECT_FUNCTION {
			comment.CommentScope, comment.CommentTarget = CommentLocal, "function"
		}
		reading.statements = append(reading.statements, comment)
	case *pg_query.Node_CreateExtensionStmt, *pg_query.Node_CreateSeqStmt, *pg_query.Node_AlterOwnerStmt, *pg_query.Node_RenameStmt:
		reading.statements = append(reading.statements, NoTable{})
	default:
		t.Fatalf("generator has no expectation for PostgreSQL node %T: %q", node.GetNode(), concrete)
	}
	var calls []*pg_query.FuncCall
	syntaxFunctions := map[*pg_query.FuncCall]bool{}
	visitMessages(node.ProtoReflect(), func(message protoreflect.Message) {
		if expression, ok := message.Interface().(*pg_query.A_Expr); ok && expression.GetKind() == pg_query.A_Expr_Kind_AEXPR_SIMILAR {
			if call := expression.GetRexpr().GetFuncCall(); call != nil && slices.Equal(stringParts(call.GetFuncname()), []string{"pg_catalog", "similar_to_escape"}) {
				syntaxFunctions[call] = true
			}
		}
	})
	visitMessages(node.ProtoReflect(), func(message protoreflect.Message) {
		switch n := message.Interface().(type) {
		case *pg_query.Constraint:
			if n.GetPktable() != nil {
				relation(n.GetPktable())
			}
		case *pg_query.FuncCall:
			if n.GetFuncformat() == pg_query.CoercionForm_COERCE_SQL_SYNTAX || syntaxFunctions[n] {
				return
			}
			calls = append(calls, n)
		}
	})
	slices.SortStableFunc(calls, func(a, b *pg_query.FuncCall) int { return int(a.GetLocation() - b.GetLocation()) })
	for _, call := range calls {
		parts := stringParts(call.GetFuncname())
		called := RelationName{Name: parts[len(parts)-1]}
		if len(parts) > 1 {
			called.Schema = parts[len(parts)-2]
		}
		called = name(called, false, call.GetLocation())
		reading.unknownCall = reading.unknownCall || called.Placeholder != ""
		reading.calls = append(reading.calls, called)
	}
	return reading
}

func assertRelationSyntax(t *testing.T, source, concrete string, replacements map[int]string, template bool, refusal ...relationSyntaxRefusal) {
	t.Helper()
	expectedRefusal := ""
	preserve := len(refusal) != 0 && refusal[0].preserve
	if len(refusal) != 0 {
		expectedRefusal = refusal[0].class
	}
	var want relationSyntaxReading
	if expectedRefusal == "" {
		want = relationSyntaxAST(t, concrete, replacements)
	} else {
		_, err := parseTree(concrete)
		if (err == nil) != refusal[0].valid {
			t.Fatalf("independent rendering %q parse error = %v; want valid=%t", concrete, err, refusal[0].valid)
		}
		if err == nil {
			readsAsLibpgQueryDoes(t, concrete)
			oracle, err := libpgQueryRead(concrete)
			if err != nil {
				t.Fatal(err)
			}
			calls := callsOf(t, concrete)
			reading, err := ReadPieces(concrete)
			if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil {
				t.Fatalf("ReadPieces(%q) = %#v, %v; want one complete independent rendering", concrete, reading, err)
			}
			piece := reading.Pieces[0]
			for _, required := range oracle.calls {
				if !slices.Contains(calls, required) || !slices.Contains(piece.Calls, required) || !slices.Contains(piece.ExecutedCalls, required) {
					t.Errorf("independent rendering %q calls = %#v, piece calls = %#v, executed = %#v; missing required PostgreSQL AST call %#v", concrete, calls, piece.Calls, piece.ExecutedCalls, required)
				}
			}
		}
	}
	allowRefusal := want.mustRefuse || want.unknownCall
	if template {
		for _, st := range want.statements {
			switch st := st.(type) {
			case DML, Truncate:
			case NoTable:
				allowRefusal = allowRefusal || !st.ChangesRole
			case TableStatement:
				allowRefusal = allowRefusal || st.Kind != TableLock
			default:
				allowRefusal = true
			}
		}
	}
	check := func(reader string, placed []Placed, calls []RelationName, err error) {
		t.Helper()
		if expectedRefusal != "" {
			if err != nil {
				t.Errorf("%s(%q): %v; want a semantic template refusal", reader, source, err)
				return
			}
			if len(placed) != 1 {
				t.Errorf("%s(%q) = %#v, want exactly one template refusal", reader, source, placed)
				return
			}
			p := placed[0]
			if expectedRefusal == "callee" {
				why, fix := AnySizeRefusal(p)
				if _, ok := p.Statement.(DynamicSQL); !ok || why != dynamicCallee || fix != fixCallee {
					t.Errorf("%s(%q) = %#v, refusal (%q, %q); want DynamicSQL refused for its unknown final %%I in dotted field notation", reader, source, p.Statement, why, fix)
				}
				for _, call := range calls {
					if call.Placeholder != "" {
						t.Errorf("%s(%q) invents an unknown call %#v for a dotted field placeholder", reader, source, call)
					}
				}
			} else {
				requireTemplateRefusal(t, reader+"("+source+")", p, expectedRefusal)
			}
			if !p.InBody || !p.Template {
				t.Errorf("%s(%q) loses body/template placement: %#v", reader, source, p)
			}
			return
		}
		if err != nil {
			if preserve || !allowRefusal {
				t.Errorf("%s(%q): %v; PostgreSQL accepts the supported SQL %q", reader, source, err, concrete)
			}
			return
		}
		if preserve && template {
			for _, p := range placed {
				if !p.InBody || !p.Template {
					t.Errorf("%s(%q) loses preserved body/template placement: %#v", reader, source, p)
				}
			}
		}
		refused, unexpected := false, false
		var got []Statement
		for i, p := range placed {
			why, fix := AnySizeRefusal(p)
			if why != "" {
				refused = true
				if fix == "" {
					t.Errorf("%s(%q) refuses without a fix: %q", reader, source, why)
				}
			}
			if confinement, ok := want.confinement[i]; ok {
				if why != confinement.why || fix != confinement.fix {
					t.Errorf("%s(%q) refusal of %#v = (%q, %q); its unqualified template target requires %v", reader, source, p.Statement, why, fix, confinement)
				}
			} else if why != "" {
				unexpected = true
			}
			got = append(got, p.Statement)
		}
		if want.mustRefuse && !refused {
			t.Errorf("%s(%q) does not refuse unprovable public-schema confinement or temporary creation; concrete PostgreSQL SQL: %q; placed: %#v", reader, source, concrete, placed)
		}
		if !preserve && refused && allowRefusal && (len(got) != len(want.statements) || !slices.EqualFunc(got, want.statements, func(got, want Statement) bool {
			return reflect.TypeOf(got) == reflect.TypeOf(want)
		})) {
			return
		}
		if unexpected && !allowRefusal {
			t.Errorf("%s(%q) refuses a supported positive form: %#v", reader, source, placed)
		}
		normalize := func(statements []Statement) []Statement {
			result := make([]Statement, len(statements))
			for i, st := range statements {
				if role, ok := st.(NoTable); ok {
					result[i] = NoTable{ChangesRole: role.ChangesRole}
				} else {
					result[i] = st
				}
			}
			return result
		}
		if err := sameReadings(normalize(got), normalize(want.statements), nil, false); err != nil {
			t.Errorf("%s(%q): %v; concrete PostgreSQL SQL: %q", reader, source, err, concrete)
		}
		if preserve {
			for _, statement := range got {
				if why := ReadInPart(statement); why != "" {
					t.Errorf("%s(%q) loses complete classification of a preserved form: %q", reader, source, why)
				}
			}
		}
		for _, call := range want.calls {
			if reader == "ReadPieces.ExecutedCalls" && slices.Contains(want.retainedCalls, call) {
				continue
			}
			if !slices.ContainsFunc(calls, func(got RelationName) bool {
				return got == call
			}) {
				t.Errorf("%s(%q) calls %#v; lost PostgreSQL AST call %#v from %q", reader, source, calls, call, concrete)
			}
		}
		if template && !want.unknownCall && !allowRefusal {
			for _, call := range calls {
				if call.Placeholder != "" {
					t.Errorf("%s(%q) invents an unknown call %#v in a supported relation/value/role slot", reader, source, call)
				}
			}
		}
	}
	statements, calls, err := ReadStatementsAndCalls(source)
	placed := make([]Placed, len(statements))
	for i, st := range statements {
		placed[i] = Placed{Statement: st, InBody: strings.HasPrefix(source, "do "), Template: template}
	}
	check("ReadStatementsAndCalls", placed, calls, err)
	reading, err := ReadPieces(source)
	if err != nil {
		check("ReadPieces", nil, nil, err)
		return
	}
	if len(reading.Pieces) != 1 {
		t.Errorf("ReadPieces(%q) placed %d pieces; want one complete statement", source, len(reading.Pieces))
		return
	}
	piece := reading.Pieces[0]
	if preserve {
		if piece.Err != nil {
			t.Errorf("ReadPieces(%q) refuses a preserved form: %v", source, piece.Err)
		}
		for _, p := range piece.Placed {
			if got := BodyDDL(p); got != (template && refusal[0].bodyDDL) {
				t.Errorf("BodyDDL(%#v) = %t, want %t for preserved SQL %q", p, got, template && refusal[0].bodyDDL, concrete)
			}
		}
		for _, call := range want.retainedCalls {
			if !slices.Contains(piece.RetainedCalls, call) || slices.Contains(piece.ExecutedCalls, call) {
				t.Errorf("preserved trigger calls = %#v, executed = %#v; want %#v retained only", piece.RetainedCalls, piece.ExecutedCalls, call)
			}
		}
	}
	check("ReadPieces", piece.Placed, piece.Calls, piece.Err)
	check("ReadPieces.ExecutedCalls", piece.Placed, piece.ExecutedCalls, piece.Err)
}
