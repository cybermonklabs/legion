package pgmigrate

import (
	"fmt"
	"slices"
	"testing"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

type allowListFixtureProbe struct {
	label string
	sql   string
	path  string
}

type allowListFixture struct {
	use    string
	kind   string
	fields []string
	probes []allowListFixtureProbe
}

// allowListFixtures is the test's own table of the graph migration reader's 17 allow-lists (by
// use, kind, and field JSONNames) paired with real SQL statements and exact paths recorded from
// the pinned parser.
var allowListFixtures = []allowListFixture{
	{
		use:    "constant",
		kind:   "A_Const",
		fields: []string{"ival", "fval", "sval", "bsval", "boolval", "isnull", "location"},
		probes: []allowListFixtureProbe{
			{label: "ival", sql: `insert into t values (1, 1.5, 'x', B'1', true, null)`, path: `.stmt/InsertStmt.selectStmt/SelectStmt.valuesLists[0]/List.items[0]/A_Const`},
			{label: "fval", sql: `insert into t values (1, 1.5, 'x', B'1', true, null)`, path: `.stmt/InsertStmt.selectStmt/SelectStmt.valuesLists[0]/List.items[1]/A_Const`},
			{label: "sval", sql: `insert into t values (1, 1.5, 'x', B'1', true, null)`, path: `.stmt/InsertStmt.selectStmt/SelectStmt.valuesLists[0]/List.items[2]/A_Const`},
			{label: "bsval", sql: `insert into t values (1, 1.5, 'x', B'1', true, null)`, path: `.stmt/InsertStmt.selectStmt/SelectStmt.valuesLists[0]/List.items[3]/A_Const`},
			{label: "boolval", sql: `insert into t values (1, 1.5, 'x', B'1', true, null)`, path: `.stmt/InsertStmt.selectStmt/SelectStmt.valuesLists[0]/List.items[4]/A_Const`},
			{label: "isnull", sql: `insert into t values (1, 1.5, 'x', B'1', true, null)`, path: `.stmt/InsertStmt.selectStmt/SelectStmt.valuesLists[0]/List.items[5]/A_Const`},
		},
	},
	{
		use:    "type name",
		kind:   "TypeName",
		fields: []string{"names", "typemod", "typmods", "arrayBounds", "location"},
		probes: []allowListFixtureProbe{
			{label: "varchar(3)[]", sql: `alter table t add column c varchar(3)[]`, path: `.stmt/AlterTableStmt.cmds[0]/AlterTableCmd.def/ColumnDef.typeName`},
		},
	},
	{
		use:    "written table",
		kind:   "RangeVar",
		fields: []string{"catalogname", "schemaname", "relname", "inh", "relpersistence", "alias", "location"},
		probes: []allowListFixtureProbe{
			{label: "update public.t as x", sql: `update public.t as x set a = 1 where id = 1`, path: `.stmt/UpdateStmt.relation`},
			{label: "the close's constraint", sql: `set constraints public.graph_transactions_close immediate`, path: `.stmt/ConstraintsSetStmt.constraints[0]/RangeVar`},
		},
	},
	{
		use:    "insert",
		kind:   "InsertStmt",
		fields: []string{"relation", "cols", "selectStmt", "onConflictClause", "override", "returningList", "withClause"},
		probes: []allowListFixtureProbe{
			{label: "insert on conflict do nothing", sql: `insert into t (a) values (1) on conflict (a) where a > 0 do nothing`, path: `.stmt/InsertStmt`},
		},
	},
	{
		use:    "VALUES query",
		kind:   "SelectStmt",
		fields: []string{"valuesLists", "limitOption", "op"},
		probes: []allowListFixtureProbe{
			{label: "values select", sql: `insert into t (a) values (1) on conflict (a) where a > 0 do nothing`, path: `.stmt/InsertStmt.selectStmt/SelectStmt`},
		},
	},
	{
		use:    "list items",
		kind:   "List",
		fields: []string{"items"},
		probes: []allowListFixtureProbe{
			{label: "VALUES row", sql: `insert into t (a) values (1) on conflict (a) where a > 0 do nothing`, path: `.stmt/InsertStmt.selectStmt/SelectStmt.valuesLists[0]/List`},
			{label: "IN list", sql: `update t set a = 1 where id in (1, 2)`, path: `.stmt/UpdateStmt.whereClause/A_Expr.rexpr/List`},
		},
	},
	{
		use:    "update",
		kind:   "UpdateStmt",
		fields: []string{"relation", "targetList", "whereClause", "fromClause", "returningList", "withClause"},
		probes: []allowListFixtureProbe{
			{label: "update statement", sql: `update public.t as x set a = 1 where id = 1`, path: `.stmt/UpdateStmt`},
		},
	},
	{
		use:    "set column",
		kind:   "ResTarget",
		fields: []string{"name", "val", "location"},
		probes: []allowListFixtureProbe{
			{label: "set target", sql: `update public.t as x set a = 1 where id = 1`, path: `.stmt/UpdateStmt.targetList[0]/ResTarget`},
		},
	},
	{
		use:    "key conjunction",
		kind:   "BoolExpr",
		fields: []string{"boolop", "args", "location"},
		probes: []allowListFixtureProbe{
			{label: "and expression", sql: `update t set a = 1 where id = 1 and k = 2`, path: `.stmt/UpdateStmt.whereClause/BoolExpr`},
		},
	},
	{
		use:    "key comparison",
		kind:   "A_Expr",
		fields: []string{"kind", "name", "lexpr", "rexpr", "location"},
		probes: []allowListFixtureProbe{
			{label: "equality expression", sql: `update public.t as x set a = 1 where id = 1`, path: `.stmt/UpdateStmt.whereClause/A_Expr`},
		},
	},
	{
		use:    "key row",
		kind:   "RowExpr",
		fields: []string{"args", "row_format", "location"},
		probes: []allowListFixtureProbe{
			{label: "row expression", sql: `update t set a = 1 where (id, k) in ((1, 2))`, path: `.stmt/UpdateStmt.whereClause/A_Expr.lexpr/RowExpr`},
		},
	},
	{
		use:    "column reference",
		kind:   "ColumnRef",
		fields: []string{"fields", "location"},
		probes: []allowListFixtureProbe{
			{label: "column reference", sql: `update public.t as x set a = 1 where id = 1`, path: `.stmt/UpdateStmt.whereClause/A_Expr.lexpr/ColumnRef`},
		},
	},
	{
		use:    "key cast",
		kind:   "TypeCast",
		fields: []string{"arg", "typeName", "location"},
		probes: []allowListFixtureProbe{
			{label: "cast literal", sql: `update t set a = 1 where id = '1'::bigint`, path: `.stmt/UpdateStmt.whereClause/A_Expr.rexpr/TypeCast`},
			{label: "an array literal argument", sql: `select graph_tx_lock_nodes('{block}'::text[], '{d#b}'::text[])`, path: `.stmt/SelectStmt.targetList[0]/ResTarget.val/FuncCall.args[0]/TypeCast`},
		},
	},
	{
		use:    "protocol select",
		kind:   "SelectStmt",
		fields: []string{"targetList", "limitOption", "op"},
		probes: []allowListFixtureProbe{
			{label: "a protocol call", sql: `select graph_tx_lock_nodes('{block}'::text[], '{d#b}'::text[])`, path: `.stmt/SelectStmt`},
		},
	},
	{
		use:    "protocol target",
		kind:   "ResTarget",
		fields: []string{"val", "location"},
		probes: []allowListFixtureProbe{
			{label: "the call's target", sql: `select graph_tx_lock_nodes('{block}'::text[], '{d#b}'::text[])`, path: `.stmt/SelectStmt.targetList[0]/ResTarget`},
		},
	},
	{
		use:    "protocol call",
		kind:   "FuncCall",
		fields: []string{"funcname", "args", "funcformat", "location"},
		probes: []allowListFixtureProbe{
			{label: "a qualified call with arguments", sql: `select public.graph_tx_lock_nodes('{block}'::text[], '{d#b}'::text[])`, path: `.stmt/SelectStmt.targetList[0]/ResTarget.val/FuncCall`},
		},
	},
	{
		use:    "close firing",
		kind:   "ConstraintsSetStmt",
		fields: []string{"constraints"},
		probes: []allowListFixtureProbe{
			{label: "the close made immediate", sql: `set constraints graph_transactions_close immediate`, path: `.stmt/ConstraintsSetStmt`},
		},
	},
}

// findNodeAtPath walks m from a RawStmt (cur == "") to the exact recorded path (".field",
// ".field[i]" for list elements, "/Kind" for a Node's oneof member).
func findNodeAtPath(m protoreflect.Message, cur, want string) (protoreflect.Message, bool) {
	if m.Descriptor().Name() == "Node" {
		fd := m.WhichOneof(m.Descriptor().Oneofs().ByName("node"))
		if fd == nil {
			return nil, false
		}
		inner := m.Get(fd).Message()
		return findNodeAtPath(inner, cur+"/"+string(inner.Descriptor().Name()), want)
	}
	if cur == want {
		return m, true
	}
	var hit protoreflect.Message
	var found bool
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.IsList() && fd.Kind() == protoreflect.MessageKind:
			for i := range v.List().Len() {
				if got, ok := findNodeAtPath(v.List().Get(i).Message(), fmt.Sprintf("%s.%s[%d]", cur, fd.JSONName(), i), want); ok {
					hit, found = got, true
					return false
				}
			}
		case !fd.IsList() && fd.Kind() == protoreflect.MessageKind:
			if got, ok := findNodeAtPath(v.Message(), cur+"."+fd.JSONName(), want); ok {
				hit, found = got, true
				return false
			}
		}
		return true
	})
	return hit, found
}

// parseNodeAtPath parses sql through parseTree and returns the node at path, failing the test if
// parsing fails or the path holds no node of kind.
func parseNodeAtPath(t *testing.T, sql, path, kind string) protoreflect.Message {
	t.Helper()
	tree, err := parseTree(sql)
	if err != nil {
		t.Fatalf("parseTree(%q): %v", sql, err)
	}
	if len(tree.GetStmts()) == 0 {
		t.Fatalf("parseTree(%q): no statements", sql)
	}
	node, ok := findNodeAtPath(tree.Stmts[0].ProtoReflect(), "", path)
	if !ok {
		t.Fatalf("no node at path %s in %q", path, sql)
	}
	if got := string(node.Descriptor().Name()); got != kind {
		t.Fatalf("node at path %s in %q has kind %q, want %q", path, sql, got, kind)
	}
	return node
}

// setNonZeroField populates fd on m with a non-zero value so protoreflect.Message.Range visits it.
func setNonZeroField(t *testing.T, m protoreflect.Message, fd protoreflect.FieldDescriptor) {
	t.Helper()
	if fd.IsList() {
		list := m.Mutable(fd).List()
		switch fd.Kind() {
		case protoreflect.MessageKind:
			list.Append(list.NewElement())
		case protoreflect.StringKind:
			list.Append(protoreflect.ValueOfString("x"))
		case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
			list.Append(protoreflect.ValueOfInt32(1))
		case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
			list.Append(protoreflect.ValueOfUint32(1))
		case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
			list.Append(protoreflect.ValueOfInt64(1))
		case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
			list.Append(protoreflect.ValueOfUint64(1))
		case protoreflect.BoolKind:
			list.Append(protoreflect.ValueOfBool(true))
		case protoreflect.EnumKind:
			list.Append(protoreflect.ValueOfEnum(1))
		default:
			t.Fatalf("unhandled list field kind %v for %s.%s", fd.Kind(), m.Descriptor().Name(), fd.JSONName())
		}
		return
	}
	switch fd.Kind() {
	case protoreflect.BoolKind:
		m.Set(fd, protoreflect.ValueOfBool(true))
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		m.Set(fd, protoreflect.ValueOfInt32(1))
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		m.Set(fd, protoreflect.ValueOfUint32(1))
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		m.Set(fd, protoreflect.ValueOfInt64(1))
	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		m.Set(fd, protoreflect.ValueOfUint64(1))
	case protoreflect.StringKind:
		m.Set(fd, protoreflect.ValueOfString("x"))
	case protoreflect.BytesKind:
		m.Set(fd, protoreflect.ValueOfBytes([]byte{1}))
	case protoreflect.EnumKind:
		m.Set(fd, protoreflect.ValueOfEnum(1))
	case protoreflect.MessageKind:
		m.Mutable(fd)
	default:
		t.Fatalf("unhandled field kind %v for %s.%s", fd.Kind(), m.Descriptor().Name(), fd.JSONName())
	}
}

func maxFieldNumber(md protoreflect.MessageDescriptor) protoreflect.FieldNumber {
	var maxNum protoreflect.FieldNumber
	for i := range md.Fields().Len() {
		if n := md.Fields().Get(i).Number(); n > maxNum {
			maxNum = n
		}
	}
	return maxNum
}

// The graph migration reader holds an explicit field allow-list for each of its 17 uses so that any
// field a later PostgreSQL grammar or libpg_query adds is refused until a caller reads it. This
// test holds the reader's registry to the exact 17 lists (use, kind, and field JSONNames), requires
// each real parsed node at its recorded path to be admitted, requires every declared field outside
// each list to be refused, and for the eight kinds that declare no field outside their list builds
// a test-only protobuf descriptor with one more declared field so admits is proven to refuse a
// newly declared field by descriptor name as well.
func TestTheGraphReaderRefusesAFieldOutsideItsList(t *testing.T) {
	t.Parallel()

	registered := make(map[string]*fieldList, len(fieldLists))
	for _, list := range fieldLists {
		if list == nil {
			t.Errorf("fieldLists contains a nil entry")
			continue
		}
		if _, dup := registered[list.use]; dup {
			t.Errorf("fieldLists declares use %q more than once", list.use)
		}
		registered[list.use] = list
	}

	expectedUses := make(map[string]allowListFixture, len(allowListFixtures))
	for _, want := range allowListFixtures {
		expectedUses[want.use] = want
		got, ok := registered[want.use]
		if !ok {
			t.Errorf("fieldLists is missing use %q (kind %s)", want.use, want.kind)
			continue
		}
		if got.kind != want.kind {
			t.Errorf("use %q: kind = %q, want %q", want.use, got.kind, want.kind)
		}
		for _, f := range want.fields {
			if !slices.Contains(got.fields, f) {
				t.Errorf("use %q (%s): field %q is missing from registry", want.use, want.kind, f)
			}
		}
		for _, f := range got.fields {
			if !slices.Contains(want.fields, f) {
				t.Errorf("use %q (%s): field %q is in registry but outside the expected list", want.use, got.kind, f)
			}
		}
		if len(got.fields) != len(want.fields) {
			t.Errorf("use %q (%s): field count = %d, want %d", want.use, want.kind, len(got.fields), len(want.fields))
		}
	}
	for _, got := range fieldLists {
		if got == nil {
			continue
		}
		if _, ok := expectedUses[got.use]; !ok {
			t.Errorf("fieldLists holds unexpected use %q (kind %s)", got.use, got.kind)
		}
	}

	wantZeroOutside := []string{"A_Const", "RangeVar", "InsertStmt", "List", "UpdateStmt", "A_Expr", "ColumnRef", "TypeCast"}
	var gotZeroOutside []string

	for _, want := range allowListFixtures {
		md := pg_query.File_pg_query_proto.Messages().ByName(protoreflect.Name(want.kind))
		if md == nil {
			t.Fatalf("use %q: pg_query message %q not found", want.use, want.kind)
		}
		var outside []protoreflect.FieldDescriptor
		for i := range md.Fields().Len() {
			fd := md.Fields().Get(i)
			if !slices.Contains(want.fields, fd.JSONName()) {
				outside = append(outside, fd)
			}
		}
		if len(outside) == 0 {
			gotZeroOutside = append(gotZeroOutside, want.kind)
		}

		t.Run(want.use, func(t *testing.T) {
			list := registered[want.use]
			if list == nil {
				t.Fatalf("use %q (%s) missing from fieldLists", want.use, want.kind)
			}

			// Every field named in the list must be the JSONName() of a declared field of its kind.
			declared := make(map[string]protoreflect.FieldDescriptor, md.Fields().Len())
			for i := range md.Fields().Len() {
				fd := md.Fields().Get(i)
				declared[fd.JSONName()] = fd
			}
			for _, f := range want.fields {
				if _, ok := declared[f]; !ok {
					t.Errorf("use %q (%s): field %q is not a JSONName of %s", want.use, want.kind, f, want.kind)
				}
			}
			for _, f := range list.fields {
				if _, ok := declared[f]; !ok {
					t.Errorf("use %q (%s): registry field %q is not a JSONName of %s", want.use, want.kind, f, want.kind)
				}
			}

			// (a) Each real parsed node at the recorded path is admitted.
			var baseNode protoreflect.Message
			for _, probe := range want.probes {
				node := parseNodeAtPath(t, probe.sql, probe.path, want.kind)
				if !list.admits(node) {
					t.Errorf("use %q (%s) [%s]: real node at %s was refused", want.use, want.kind, probe.label, probe.path)
				}
				if baseNode == nil {
					baseNode = node
				}
			}

			// (b) Every declared field outside the list is refused when set on the real node.
			if len(outside) > 0 {
				for _, fd := range outside {
					clone := proto.Clone(baseNode.Interface()).ProtoReflect()
					setNonZeroField(t, clone, fd)
					if !clone.Has(fd) {
						t.Fatalf("use %q (%s): failed to populate field %q", want.use, want.kind, fd.JSONName())
					}
					if list.admits(clone) {
						t.Errorf("use %q (%s): admitted node with outside field %q set", want.use, want.kind, fd.JSONName())
					}
				}
				return
			}

			// (c) Kinds with no declared field outside their list: copy the real node into a
			// dynamicpb message whose descriptor declares one extra field, as a later pg_query_go
			// would. The copy alone is admitted; with the extra field set it is refused.
			const extraField = "added_in_newer_pg_query"
			fdp := protodesc.ToFileDescriptorProto(pg_query.File_pg_query_proto)
			var target *descriptorpb.DescriptorProto
			for _, msg := range fdp.MessageType {
				if msg.GetName() == want.kind {
					target = msg
					break
				}
			}
			if target == nil {
				t.Fatalf("use %q (%s): message not found in FileDescriptorProto", want.use, want.kind)
			}
			target.Field = append(target.Field, &descriptorpb.FieldDescriptorProto{
				Name:     proto.String(extraField),
				JsonName: proto.String(extraField),
				Number:   proto.Int32(int32(maxFieldNumber(md)) + 1),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
			})
			fileDesc, err := protodesc.NewFile(fdp, &protoregistry.Files{})
			if err != nil {
				t.Fatalf("use %q (%s): protodesc.NewFile: %v", want.use, want.kind, err)
			}
			dynMD := fileDesc.Messages().ByName(protoreflect.Name(want.kind))
			dynMsg := dynamicpb.NewMessage(dynMD)
			wire, err := proto.Marshal(baseNode.Interface())
			if err != nil {
				t.Fatalf("use %q (%s): marshal real node: %v", want.use, want.kind, err)
			}
			if err := proto.Unmarshal(wire, dynMsg); err != nil {
				t.Fatalf("use %q (%s): unmarshal into dynamicpb: %v", want.use, want.kind, err)
			}
			if !list.admits(dynMsg) {
				t.Errorf("use %q (%s): dynamicpb copy of real node without extra field was refused", want.use, want.kind)
			}
			extraFD := dynMD.Fields().ByName(protoreflect.Name(extraField))
			dynMsg.Set(extraFD, protoreflect.ValueOfBool(true))
			if list.admits(dynMsg) {
				t.Errorf("use %q (%s): dynamicpb message with extra declared field %q set was admitted", want.use, want.kind, extraField)
			}
		})
	}

	if !slices.Equal(gotZeroOutside, wantZeroOutside) {
		t.Errorf("zero-outside kinds = %v, want %v", gotZeroOutside, wantZeroOutside)
	}
}

// A newer libpg_query wire encoding for a field that this version's generated protobuf types do not
// declare lands in the message's unknown bytes, which protoreflect.Message.Range never visits.
// fieldList.admits must refuse any allow-listed node carrying unknown bytes while admitting the
// same node without them.
func TestTheGraphReaderRefusesAnUnknownFieldOnAnAllowListedNode(t *testing.T) {
	t.Parallel()

	registered := make(map[string]*fieldList, len(fieldLists))
	for _, list := range fieldLists {
		if list != nil {
			registered[list.use] = list
		}
	}

	for _, want := range allowListFixtures {
		t.Run(want.use, func(t *testing.T) {
			list := registered[want.use]
			if list == nil {
				t.Fatalf("use %q (%s) missing from fieldLists", want.use, want.kind)
			}
			probe := want.probes[0]
			node := parseNodeAtPath(t, probe.sql, probe.path, want.kind)
			if !list.admits(node) {
				t.Fatalf("use %q (%s): real node without unknown bytes was refused", want.use, want.kind)
			}
			clone := proto.Clone(node.Interface()).ProtoReflect()
			unknownNum := maxFieldNumber(clone.Descriptor()) + 1
			raw := protowire.AppendTag(nil, unknownNum, protowire.VarintType)
			raw = protowire.AppendVarint(raw, 1)
			clone.SetUnknown(raw)
			if len(clone.GetUnknown()) == 0 {
				t.Fatalf("use %q (%s): SetUnknown left unknown bytes empty", want.use, want.kind)
			}
			if list.admits(clone) {
				t.Errorf("use %q (%s): admitted node carrying unknown field #%d", want.use, want.kind, unknownNum)
			}
		})
	}
}

// graphStatements reads each statement through parseTree and statementsOf: a comment-only
// migration yields a non-nil empty slice, so the reader tells it from a parse failure; the texts
// slice the original SQL across leading comments, quoted semicolons, multibyte UTF-8 characters,
// and a final statement with StmtLen 0; each statement's kind is its descriptor name; and names
// preserves a qualified name's length by mapping non-String parts such as A_Star to "".
func TestGraphStatementsReadEachStatementsKindAndText(t *testing.T) {
	t.Parallel()

	t.Run("comment only yields non-nil empty slice", func(t *testing.T) {
		const sql = "-- only a comment\n/* and another */\n"
		stmts, ok := graphStatements(sql)
		if !ok || stmts == nil || len(stmts) != 0 {
			t.Fatalf("graphStatements(%q) = %#v (nil=%v), ok=%v; want non-nil empty slice, true", sql, stmts, stmts == nil, ok)
		}
	})

	t.Run("syntax error yields nil, false", func(t *testing.T) {
		const sql = "selec 1"
		if stmts, ok := graphStatements(sql); stmts != nil || ok {
			t.Errorf("graphStatements(%q) = %#v, %v; want nil, false", sql, stmts, ok)
		}
	})

	t.Run("leading comment, quoted semicolon, multibyte UTF-8, and trailing statement without semicolon", func(t *testing.T) {
		const sql = "-- head\ninsert into t values ('a;b'); /* é */ select 'ü' as \"名\""
		stmts, ok := graphStatements(sql)
		if !ok || len(stmts) != 2 {
			t.Fatalf("graphStatements = %d stmts, ok=%v; want 2, true", len(stmts), ok)
		}
		if stmts[0].node != "InsertStmt" || stmts[0].text != "-- head\ninsert into t values ('a;b')" {
			t.Errorf("stmts[0] = {node:%q text:%q}, want InsertStmt and %q", stmts[0].node, stmts[0].text, "-- head\ninsert into t values ('a;b')")
		}
		if stmts[1].node != "SelectStmt" || stmts[1].text != " /* é */ select 'ü' as \"名\"" {
			t.Errorf("stmts[1] = {node:%q text:%q}, want SelectStmt and %q", stmts[1].node, stmts[1].text, " /* é */ select 'ü' as \"名\"")
		}
	})

	t.Run("a statement of any kind reads its descriptor name", func(t *testing.T) {
		stmts, ok := graphStatements("create sequence s")
		if !ok || len(stmts) != 1 || stmts[0].node != "CreateSeqStmt" {
			t.Fatalf("graphStatements = %#v, ok=%v; want one CreateSeqStmt", stmts, ok)
		}
	})

	for _, tc := range []struct {
		name string
		sql  string
		want []string
	}{
		{name: "ColumnRef with A_Star", sql: `select t.*`, want: []string{"t", ""}},
		{name: "ColumnRef with quoted qualifier", sql: `select "A".b`, want: []string{"A", "b"}},
		{name: "FuncCall qualified name", sql: `select pg_catalog.now()`, want: []string{"pg_catalog", "now"}},
	} {
		t.Run("names/"+tc.name, func(t *testing.T) {
			stmts, ok := graphStatements(tc.sql)
			if !ok || len(stmts) != 1 {
				t.Fatalf("graphStatements(%q) = %d stmts, ok=%v; want 1, true", tc.sql, len(stmts), ok)
			}
			val := stmts[0].tree.GetSelectStmt().GetTargetList()[0].GetResTarget().GetVal()
			var parts []*pg_query.Node
			switch {
			case val.GetColumnRef() != nil:
				parts = val.GetColumnRef().GetFields()
			case val.GetFuncCall() != nil:
				parts = val.GetFuncCall().GetFuncname()
			default:
				t.Fatalf("unexpected target value node in %q: %v", tc.sql, val)
			}
			if got := names(parts); !slices.Equal(got, tc.want) {
				t.Errorf("names(%q) = %#v, want %#v", tc.sql, got, tc.want)
			}
		})
	}
}

// Protobuf getters collapse an unset oneof arm with a zero value inside a set arm (0 in ival,
// false in boolval, and "" in sval). constant and aConst must read the selected A_Const arm rather
// than its Go zero value, on every constant form.
func TestConstantsReadTheArmTheParserSets(t *testing.T) {
	t.Parallel()

	const sql = `insert into t values (0, false, '', null, 1.5, B'1', array[1, 2], '{}'::jsonb)`
	stmts, ok := graphStatements(sql)
	if !ok || len(stmts) != 1 {
		t.Fatalf("graphStatements = %d stmts, ok=%v; want 1, true", len(stmts), ok)
	}
	items := stmts[0].tree.GetInsertStmt().GetSelectStmt().GetSelectStmt().GetValuesLists()[0].GetList().GetItems()
	cases := []struct {
		label      string
		isAConst   bool
		constNull  bool
		constOK    bool
		aConstNull bool
		aConstOK   bool
	}{
		{label: "0", isAConst: true, constOK: true, aConstOK: true},
		{label: "false", isAConst: true, constOK: true, aConstOK: true},
		{label: "''", isAConst: true, constOK: true, aConstOK: true},
		{label: "null", isAConst: true, constNull: true, constOK: true, aConstNull: true, aConstOK: true},
		{label: "1.5", isAConst: true, constOK: true, aConstOK: true},
		{label: "B'1'", isAConst: true, constOK: true, aConstOK: true},
		{label: "array[1, 2]", constOK: true},
		{label: "'{}'::jsonb"},
	}
	if len(items) != len(cases) {
		t.Fatalf("got %d VALUES items, want %d", len(items), len(cases))
	}
	for i, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			item := items[i]
			cNull, cOK := constant(item)
			if cNull != tc.constNull || cOK != tc.constOK {
				t.Errorf("constant(%s) = (null=%v, ok=%v), want (null=%v, ok=%v)", tc.label, cNull, cOK, tc.constNull, tc.constOK)
			}
			if tc.isAConst {
				ac := item.GetAConst()
				if ac == nil {
					t.Fatalf("%s: expected A_Const node, got %v", tc.label, item)
				}
				aNull, aOK := aConst(ac)
				if aNull != tc.aConstNull || aOK != tc.aConstOK {
					t.Errorf("aConst(%s) = (null=%v, ok=%v), want (null=%v, ok=%v)", tc.label, aNull, aOK, tc.aConstNull, tc.aConstOK)
				}
			}
		})
	}
}
