package pgmigrate

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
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

// allowListFixtures is the test's own table of the 23 allow-lists (by use, kind, and field
// JSONNames) paired with the real SQL statements and exact paths recorded from the pinned parser.
var allowListFixtures = []allowListFixture{
	{
		use:    "added column",
		kind:   "ColumnDef",
		fields: []string{"colname", "typeName", "is_local", "location", "constraints", "collClause", "compression", "storage_name"},
		probes: []allowListFixtureProbe{
			{
				label: "add column with storage, compression, collate, not null, default",
				sql:   `alter table t add column c text storage external compression pglz collate "C" not null default 'x'`,
				path:  `.stmt/AlterTableStmt.cmds[0]/AlterTableCmd.def/ColumnDef`,
			},
		},
	},
	{
		use:    "default call",
		kind:   "FuncCall",
		fields: []string{"funcname", "funcformat", "location"},
		probes: []allowListFixtureProbe{
			{
				label: "default now()",
				sql:   `alter table t add column c timestamptz default now()`,
				path:  `.stmt/AlterTableStmt.cmds[0]/AlterTableCmd.def/ColumnDef.constraints[0]/Constraint.raw_expr/FuncCall`,
			},
		},
	},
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
			{
				label: "varchar(3)[]",
				sql:   `alter table t add column c varchar(3)[]`,
				path:  `.stmt/AlterTableStmt.cmds[0]/AlterTableCmd.def/ColumnDef.typeName`,
			},
		},
	},
	{
		use:    "written table",
		kind:   "RangeVar",
		fields: []string{"catalogname", "schemaname", "relname", "inh", "relpersistence", "alias", "location"},
		probes: []allowListFixtureProbe{
			{
				label: "update public.t as x",
				sql:   `update public.t as x set a = 1 where id = 1`,
				path:  `.stmt/UpdateStmt.relation`,
			},
		},
	},
	{
		use:    "table alias",
		kind:   "Alias",
		fields: []string{"aliasname"},
		probes: []allowListFixtureProbe{
			{
				label: "update public.t as x",
				sql:   `update public.t as x set a = 1 where id = 1`,
				path:  `.stmt/UpdateStmt.relation.alias`,
			},
		},
	},
	{
		use:    "insert",
		kind:   "InsertStmt",
		fields: []string{"relation", "cols", "selectStmt", "onConflictClause", "override", "returningList", "withClause"},
		probes: []allowListFixtureProbe{
			{
				label: "insert on conflict do nothing",
				sql:   `insert into t (a) values (1) on conflict (a) where a > 0 do nothing`,
				path:  `.stmt/InsertStmt`,
			},
		},
	},
	{
		use:    "insert column",
		kind:   "ResTarget",
		fields: []string{"name", "location"},
		probes: []allowListFixtureProbe{
			{
				label: "insert column target",
				sql:   `insert into t (a) values (1) on conflict (a) where a > 0 do nothing`,
				path:  `.stmt/InsertStmt.cols[0]/ResTarget`,
			},
		},
	},
	{
		use:    "on conflict",
		kind:   "OnConflictClause",
		fields: []string{"action", "infer", "location"},
		probes: []allowListFixtureProbe{
			{
				label: "on conflict clause",
				sql:   `insert into t (a) values (1) on conflict (a) where a > 0 do nothing`,
				path:  `.stmt/InsertStmt.onConflictClause`,
			},
		},
	},
	{
		use:    "conflict target",
		kind:   "InferClause",
		fields: []string{"indexElems", "whereClause", "conname", "location"},
		probes: []allowListFixtureProbe{
			{
				label: "by index elements and where clause",
				sql:   `insert into t (a) values (1) on conflict (a) where a > 0 do nothing`,
				path:  `.stmt/InsertStmt.onConflictClause.infer`,
			},
			{
				label: "by constraint name",
				sql:   `insert into t (a) values (1) on conflict on constraint c do nothing`,
				path:  `.stmt/InsertStmt.onConflictClause.infer`,
			},
		},
	},
	{
		use:    "VALUES query",
		kind:   "SelectStmt",
		fields: []string{"valuesLists", "limitOption", "op"},
		probes: []allowListFixtureProbe{
			{
				label: "values select",
				sql:   `insert into t (a) values (1) on conflict (a) where a > 0 do nothing`,
				path:  `.stmt/InsertStmt.selectStmt/SelectStmt`,
			},
		},
	},
	{
		use:    "list items",
		kind:   "List",
		fields: []string{"items"},
		probes: []allowListFixtureProbe{
			{
				label: "VALUES row",
				sql:   `insert into t (a) values (1) on conflict (a) where a > 0 do nothing`,
				path:  `.stmt/InsertStmt.selectStmt/SelectStmt.valuesLists[0]/List`,
			},
			{
				label: "IN list",
				sql:   `update t set a = 1 where id in (1, 2)`,
				path:  `.stmt/UpdateStmt.whereClause/A_Expr.rexpr/List`,
			},
		},
	},
	{
		use:    "update",
		kind:   "UpdateStmt",
		fields: []string{"relation", "targetList", "whereClause", "fromClause", "returningList", "withClause"},
		probes: []allowListFixtureProbe{
			{
				label: "update statement",
				sql:   `update public.t as x set a = 1 where id = 1`,
				path:  `.stmt/UpdateStmt`,
			},
		},
	},
	{
		use:    "set column",
		kind:   "ResTarget",
		fields: []string{"name", "val", "location"},
		probes: []allowListFixtureProbe{
			{
				label: "set target",
				sql:   `update public.t as x set a = 1 where id = 1`,
				path:  `.stmt/UpdateStmt.targetList[0]/ResTarget`,
			},
		},
	},
	{
		use:    "key conjunction",
		kind:   "BoolExpr",
		fields: []string{"boolop", "args", "location"},
		probes: []allowListFixtureProbe{
			{
				label: "and expression",
				sql:   `update t set a = 1 where id = 1 and k = 2`,
				path:  `.stmt/UpdateStmt.whereClause/BoolExpr`,
			},
		},
	},
	{
		use:    "key comparison",
		kind:   "A_Expr",
		fields: []string{"kind", "name", "lexpr", "rexpr", "location"},
		probes: []allowListFixtureProbe{
			{
				label: "equality expression",
				sql:   `update public.t as x set a = 1 where id = 1`,
				path:  `.stmt/UpdateStmt.whereClause/A_Expr`,
			},
		},
	},
	{
		use:    "key row",
		kind:   "RowExpr",
		fields: []string{"args", "row_format", "location"},
		probes: []allowListFixtureProbe{
			{
				label: "row expression",
				sql:   `update t set a = 1 where (id, k) in ((1, 2))`,
				path:  `.stmt/UpdateStmt.whereClause/A_Expr.lexpr/RowExpr`,
			},
		},
	},
	{
		use:    "column reference",
		kind:   "ColumnRef",
		fields: []string{"fields", "location"},
		probes: []allowListFixtureProbe{
			{
				label: "column reference",
				sql:   `update public.t as x set a = 1 where id = 1`,
				path:  `.stmt/UpdateStmt.whereClause/A_Expr.lexpr/ColumnRef`,
			},
		},
	},
	{
		use:    "key cast",
		kind:   "TypeCast",
		fields: []string{"arg", "typeName", "location"},
		probes: []allowListFixtureProbe{
			{
				label: "cast literal",
				sql:   `update t set a = 1 where id = '1'::bigint`,
				path:  `.stmt/UpdateStmt.whereClause/A_Expr.rexpr/TypeCast`,
			},
		},
	},
	{
		use:    "protocol select",
		kind:   "SelectStmt",
		fields: []string{"targetList", "limitOption", "op"},
		probes: []allowListFixtureProbe{
			{
				label: "a protocol call",
				sql:   `select graph_tx_lock_nodes('{block}'::text[], '{d#b}'::text[])`,
				path:  `.stmt/SelectStmt`,
			},
		},
	},
	{
		use:    "protocol target",
		kind:   "ResTarget",
		fields: []string{"val", "location"},
		probes: []allowListFixtureProbe{
			{
				label: "the call's target",
				sql:   `select graph_tx_lock_nodes('{block}'::text[], '{d#b}'::text[])`,
				path:  `.stmt/SelectStmt.targetList[0]/ResTarget`,
			},
		},
	},
	{
		use:    "protocol call",
		kind:   "FuncCall",
		fields: []string{"funcname", "args", "funcformat", "location"},
		probes: []allowListFixtureProbe{
			{
				label: "a qualified call with arguments",
				sql:   `select public.graph_tx_lock_nodes('{block}'::text[], '{d#b}'::text[])`,
				path:  `.stmt/SelectStmt.targetList[0]/ResTarget.val/FuncCall`,
			},
		},
	},
	{
		use:    "close firing",
		kind:   "ConstraintsSetStmt",
		fields: []string{"constraints"},
		probes: []allowListFixtureProbe{
			{
				label: "the close made immediate",
				sql:   `set constraints graph_transactions_close immediate`,
				path:  `.stmt/ConstraintsSetStmt`,
			},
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

// The census's typed reader holds an explicit field allow-list for each of its 23 uses so that any
// field a later PostgreSQL grammar or libpg_query adds is refused until a caller reads it. This
// test holds the reader's registry to the exact 23 lists (use, kind, and field JSONNames), requires
// each real parsed node at its recorded path to be admitted, requires every declared field outside
// each list to be refused, and for the nine kinds that declare no field outside their list builds a
// test-only protobuf descriptor with one more declared field so admits is proven to refuse a newly
// declared field by descriptor name as well.
func TestTheTypedReaderRefusesAFieldOutsideItsList(t *testing.T) {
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

	wantZeroOutside := []string{
		"A_Const", "RangeVar", "InsertStmt", "InferClause", "List",
		"UpdateStmt", "A_Expr", "ColumnRef", "TypeCast",
	}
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
func TestTheTypedReaderRefusesAnUnknownFieldOnAnAllowListedNode(t *testing.T) {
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

// treeNamesOf reads the funcname of every FuncCall, CreateFunctionStmt, CreateTrigStmt and
// CreateEventTrigStmt the walk meets, a CreateEventTrigStmt nested inside a statement among them,
// at any depth: it sets setConfig for each that names set_config and leaves it false for other
// function names.
func TestTheTypedReaderReadsTheFunctionNameOfEachCreateFunctionAndCreateTrigger(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		sql  string
		want bool
	}{
		{
			name: "create function set_config",
			sql:  `create function set_config() returns trigger language plpgsql as $$ begin return null; end $$`,
			want: true,
		},
		{
			name: "create function s.set_config",
			sql:  `create function s.set_config() returns trigger language plpgsql as $$ begin return null; end $$`,
			want: true,
		},
		{
			name: "create trigger execute function set_config",
			sql:  `create trigger t before insert on x for each row execute function set_config()`,
			want: true,
		},
		{
			name: "create trigger execute function s.set_config",
			sql:  `create trigger t before insert on x for each row execute function s.set_config()`,
			want: true,
		},
		{
			name: "create function f",
			sql:  `create function f() returns trigger language plpgsql as $$ begin return null; end $$`,
			want: false,
		},
		{
			name: "create function s.f",
			sql:  `create function s.f() returns trigger language plpgsql as $$ begin return null; end $$`,
			want: false,
		},
		{
			name: "create trigger execute function f",
			sql:  `create trigger t before insert on x for each row execute function f()`,
			want: false,
		},
		{
			name: "create trigger execute function s.f",
			sql:  `create trigger t before insert on x for each row execute function s.f()`,
			want: false,
		},
		{
			name: "nested create event trigger execute function s.set_config",
			sql:  `create function f() returns void language sql begin atomic create event trigger e on ddl_command_start execute function s.set_config(); end`,
			want: true,
		},
		{
			name: "nested create trigger in create schema execute function set_config",
			sql:  `create schema s create trigger t before insert on x for each row execute function set_config()`,
			want: true,
		},
		{
			name: "nested create event trigger execute function s.g",
			sql:  `create function f() returns void language sql begin atomic create event trigger e on ddl_command_start execute function s.g(); end`,
			want: false,
		},
		{
			name: "nested create trigger in create schema execute function g",
			sql:  `create schema s create trigger t before insert on x for each row execute function g()`,
			want: false,
		},
		{
			name: "func call select set_config",
			sql:  `select set_config('a', 'b', true)`,
			want: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stmts, ok := parseStatements(tc.sql)
			if !ok || len(stmts) != 1 {
				t.Fatalf("parseStatements(%q) = %d stmts, ok=%v; want 1, true", tc.sql, len(stmts), ok)
			}
			got, ok := treeNamesOf(stmts[0].tree)
			if !ok {
				t.Fatalf("treeNamesOf(%q) ok=false, want true", tc.sql)
			}
			if got.setConfig != tc.want {
				t.Errorf("treeNamesOf(%q).setConfig = %v, want %v", tc.sql, got.setConfig, tc.want)
			}
		})
	}
}

// PostgreSQL refuses migration SQL that is not valid UTF-8, wherever the invalid byte appears.
// Without an explicit utf8.ValidString check before calling go-pgquery's Parse, an invalid byte in
// a SQL comment would be skipped by the lexer and accepted; the comment row is the control that
// pins the check in parseTree across parseStatements, parseTree, and concurrentIndex.
func TestTheTypedReaderRefusesATextThatIsNotUTF8(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		sql  string
	}{
		{name: "in a string literal", sql: "select 'a\xffb'"},
		{name: "in a quoted name", sql: "select 1 as \"a\xffb\""},
		{name: "in a dollar-quoted body", sql: "select $$a\xffb$$"},
		{name: "in a comment (control)", sql: "select 1 -- c\xff"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if stmts, ok := parseStatements(tc.sql); stmts != nil || ok {
				t.Errorf("parseStatements(%q) = %v, %v; want nil, false", tc.sql, stmts, ok)
			}
			tree, err := parseTree(tc.sql)
			if tree != nil || !errors.Is(err, errNotUTF8) || err.Error() != "the text is not valid UTF-8" {
				t.Errorf("parseTree(%q) = %v, %v; want nil, errNotUTF8 (%q)", tc.sql, tree, err, "the text is not valid UTF-8")
			}
			marked := "-- pgmigrate:non-transactional\n" + tc.sql
			_, err = concurrentIndex(marked)
			const wantErr = "parse non-transactional migration: the text is not valid UTF-8"
			if err == nil || err.Error() != wantErr {
				t.Errorf("concurrentIndex(%q) err = %v, want %q", marked, err, wantErr)
			}
		})
	}
}

// Once go-pgquery's Parse has trapped, parseTree refuses every later text in the process, as a
// text that does not parse, and names the first non-blank, non-comment line of the text that
// trapped (trappedLine). testdata/trapchild loads, with Load, a set whose one non-transactional
// migration is an index build, which Load admits; a set whose marked migration nests SELECT 2,500
// levels deep, on which the parser traps; and the first set again, which Load now refuses with the
// error that follows a trap, naming the first 80 bytes of the line that opens the trapping
// statement (skipping the marker line). The parse runs in another process, since a trap breaks the
// parser pool that every test of the package shares, and in a program of its own built through
// cmdtest.BuildCommand, since this package's test binary links testcontainers-go and so may not
// start itself (.github/scripts/testcontainers_links.py).
func TestTheTypedReaderRefusesEveryTextAfterATrap(t *testing.T) {
	t.Parallel()

	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "trapchild", Target: "./testdata/trapchild"})
	child := exec.CommandContext(testwait.Context(t), binary)
	var stderr bytes.Buffer
	child.Stderr = &stderr
	stdout, err := child.Output()
	if err != nil {
		t.Fatalf("run testdata/trapchild: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, &stderr)
	}
	want := "ok 1\n" +
		"migration 1_deep.up.sql: cannot parse non-transactional migration\n" +
		fmt.Sprintf("migration 1_index.up.sql: parse non-transactional migration: the parser trapped earlier in this process, on a text whose first line of SQL is %q\n", strings.Repeat("SELECT (", 10))
	if string(stdout) != want {
		t.Errorf("testdata/trapchild printed:\n%s\nwant:\n%s\nstderr:\n%s", stdout, want, &stderr)
	}
}

// firstLine, the line a trap keeps (trappedLine), skips blank lines and `--` comment lines and
// returns the first line after them (or the first line of sql whole where every line is blank or a
// comment), cut to at most 80 bytes and never inside a rune: a 3-byte rune that starts at byte 79
// is left out whole.
func TestFirstLineIsCutAtEightyBytesOnARuneBoundary(t *testing.T) {
	t.Parallel()

	a79, a80 := strings.Repeat("a", 79), strings.Repeat("a", 80)
	for _, row := range []struct{ name, sql, want string }{
		{"a short first line before a second", "select 1\nselect 2", "select 1"},
		{"a first line of exactly 80 bytes", a80 + "\nselect 2", a80},
		{"a first line of 81 bytes", a80 + "b", a80},
		{"a 3-byte rune starting at byte 79", a79 + "名b\nselect 2", a79},
		{"a blank first line is skipped", "\nselect 1", "select 1"},
		{"a marker line is skipped", "-- pgmigrate:non-transactional\nselect 1", "select 1"},
		{"blank lines and indented comments are skipped", "\n  -- c\n\n-- d\nselect 2\nselect 3", "select 2"},
		{"comments and blanks alone keep the first line", "-- a\n-- b", "-- a"},
		{"a long line after a comment is cut on a rune boundary", "-- c\n" + a79 + "名b\nselect 2", a79},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := firstLine(row.sql); got != row.want {
				t.Errorf("firstLine(%q) = %q (%d bytes), want %q (%d bytes)", row.sql, got, len(got), row.want, len(row.want))
			}
		})
	}
}

// treeNamesOf reads each raw parse node that declares relname or funcname. Over the pinned
// pg_query_go protobuf schema, exactly six messages declare either field: the five that treeNamesOf
// reads and WithCheckOption, a planner node that no raw parse tree holds. Holding this inventory
// fails the test if a future pg_query_go adds another holder. The rows also verify relation
// deduplication, sorting by catalog/schema/name, and walking past NULL list elements in shipped
// migrations.
func TestTheTypedWalkReadsEveryNodeThatNamesARelationOrAFunction(t *testing.T) {
	t.Parallel()

	t.Run("pg_query schema inventory of relname and funcname holders", func(t *testing.T) {
		// The five messages the walk reads, plus WithCheckOption, which is a planner-only node
		// that no raw parse tree holds and the walk intentionally does not read.
		expected := map[string]string{
			"RangeVar":            "read by walk (relation name)",
			"FuncCall":            "read by walk (function call name)",
			"CreateFunctionStmt":  "read by walk (created function name)",
			"CreateTrigStmt":      "read by walk (trigger function name)",
			"CreateEventTrigStmt": "read by walk (event trigger function name)",
			"WithCheckOption":     "not read by walk: planner node that no raw parse tree holds",
		}
		found := map[string]bool{}
		msgs := pg_query.File_pg_query_proto.Messages()
		for i := range msgs.Len() {
			md := msgs.Get(i)
			for j := range md.Fields().Len() {
				fd := md.Fields().Get(j)
				if fd.Name() == "relname" || fd.Name() == "funcname" || fd.JSONName() == "relname" || fd.JSONName() == "funcname" {
					found[string(md.Name())] = true
				}
			}
		}
		for name := range found {
			if _, ok := expected[name]; !ok {
				t.Errorf("pg_query message %q declares relname or funcname but is not in the walk inventory", name)
			}
		}
		for name, why := range expected {
			if !found[name] {
				t.Errorf("expected holder %q (%s) no longer declares relname or funcname", name, why)
			}
		}
	})

	for _, tc := range []struct {
		name string
		sql  string
		want []rangeVar
	}{
		{
			name: "bare and wrapped relation once",
			sql:  `insert into a select * from a`,
			want: []rangeVar{{Relname: "a"}},
		},
		{
			name: "duplicate relations deduplicated and sorted",
			sql:  `select * from b join a on true join b b2 on true`,
			want: []rangeVar{{Relname: "a"}, {Relname: "b"}},
		},
		{
			name: "qualified and quoted relations sorted by catalog, schema, name",
			sql:  `select * from s.t join c.s.t on true join "Mixed"."Table" on true join a on true`,
			want: []rangeVar{
				{Relname: "a"},
				{Schemaname: "Mixed", Relname: "Table"},
				{Schemaname: "s", Relname: "t"},
				{Catalogname: "c", Schemaname: "s", Relname: "t"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stmts, ok := parseStatements(tc.sql)
			if !ok || len(stmts) != 1 {
				t.Fatalf("parseStatements(%q) = %d stmts, ok=%v; want 1, true", tc.sql, len(stmts), ok)
			}
			got, ok := treeNamesOf(stmts[0].tree)
			if !ok {
				t.Fatalf("treeNamesOf(%q) ok=false, want true", tc.sql)
			}
			if !slices.Equal(got.relations, tc.want) {
				t.Errorf("treeNamesOf(%q).relations = %#v, want %#v", tc.sql, got.relations, tc.want)
			}
		})
	}

	t.Run("20261103205042_refs_grammar_seed.up.sql with NULL RangeFunction.functions element", func(t *testing.T) {
		data, err := os.ReadFile("../dispatch/store/migrations/20261103205042_refs_grammar_seed.up.sql")
		if err != nil {
			t.Fatalf("read migration: %v", err)
		}
		stmts, ok := parseStatements(string(data))
		if !ok || len(stmts) != 1 {
			t.Fatalf("parseStatements = %d stmts, ok=%v; want 1, true", len(stmts), ok)
		}
		got, ok := treeNamesOf(stmts[0].tree)
		if !ok {
			t.Fatal("treeNamesOf ok=false, want true")
		}
		want := []rangeVar{
			{Relname: "artifact_versions"},
			{Relname: "artifacts"},
			{Relname: "asks"},
			{Relname: "comments"},
			{Relname: "messages"},
			{Relname: "refs_grammar_owed"},
		}
		if !slices.Equal(got.relations, want) || got.setConfig {
			t.Errorf("treeNamesOf = %#v, want relations=%#v setConfig=false", got, want)
		}
	})

	t.Run("20261120204136_spec_writer_guard.up.sql with NULL distinctClause element", func(t *testing.T) {
		data, err := os.ReadFile("../dispatch/store/migrations/20261120204136_spec_writer_guard.up.sql")
		if err != nil {
			t.Fatalf("read migration: %v", err)
		}
		stmts, ok := parseStatements(string(data))
		if !ok || len(stmts) != 3 {
			t.Fatalf("parseStatements = %d stmts, ok=%v; want 3, true", len(stmts), ok)
		}
		wantByStmt := [][]rangeVar{
			{{Relname: "projects"}},
			{{Relname: "project_role_holder_marks"}, {Relname: "projects"}},
			{{Relname: "issue_role_holders"}, {Relname: "issues"}, {Relname: "project_role_holder_marks"}},
		}
		for i, want := range wantByStmt {
			got, ok := treeNamesOf(stmts[i].tree)
			if !ok {
				t.Fatalf("stmt[%d]: treeNamesOf ok=false, want true", i)
			}
			if !slices.Equal(got.relations, want) || got.setConfig {
				t.Errorf("stmt[%d]: treeNamesOf = %#v, want relations=%#v setConfig=false", i, got, want)
			}
		}
	})

	t.Run("nil and empty Node return ok=false", func(t *testing.T) {
		if _, ok := treeNamesOf(nil); ok {
			t.Errorf("treeNamesOf(nil) ok=true, want false")
		}
		if _, ok := treeNamesOf(&pg_query.Node{}); ok {
			t.Errorf("treeNamesOf(&Node{}) ok=true, want false")
		}
	})
}

// treeNamesOf refuses a statement where its own Node or a message of its tree carries unknown
// bytes, as fieldList.admits refuses such a node: a relation or a function name in a field these
// generated types do not declare lands there, and walk cannot range over them. The statement read
// without them answers both its relations; with them on the statement's own Node, or on the
// RangeVar of b, which it reaches through its SELECT, it answers ok false and no relation. Each row
// parses the statement afresh, so the rows share nothing.
func TestTheTypedWalkCannotReadAStatementThatCarriesUnknownFields(t *testing.T) {
	t.Parallel()

	const sql = `insert into a select * from b`
	parse := func(t *testing.T) *pg_query.Node {
		t.Helper()
		stmts, ok := parseStatements(sql)
		if !ok || len(stmts) != 1 {
			t.Fatalf("parseStatements(%q) = %d stmts, ok=%v; want 1, true", sql, len(stmts), ok)
		}
		return stmts[0].tree
	}

	t.Run("without unknown bytes", func(t *testing.T) {
		got, ok := treeNamesOf(parse(t))
		want := []rangeVar{{Relname: "a"}, {Relname: "b"}}
		if !ok || !slices.Equal(got.relations, want) {
			t.Errorf("treeNamesOf(%q) = %#v, ok=%v; want relations=%#v, true", sql, got, ok, want)
		}
	})

	t.Run("with unknown bytes on the statement's own Node", func(t *testing.T) {
		tree := parse(t)
		node := tree.ProtoReflect()
		raw := protowire.AppendTag(nil, maxFieldNumber(node.Descriptor())+1, protowire.VarintType)
		node.SetUnknown(protowire.AppendVarint(raw, 1))
		if got, ok := treeNamesOf(tree); ok || len(got.relations) != 0 {
			t.Errorf("treeNamesOf(%q) with unknown bytes on the statement's own Node = %#v, ok=%v; want no relation, false", sql, got, ok)
		}
	})

	t.Run("with unknown bytes on the RangeVar of b", func(t *testing.T) {
		tree := parse(t)
		from := tree.GetInsertStmt().GetSelectStmt().GetSelectStmt().GetFromClause()
		if len(from) != 1 || from[0].GetRangeVar().GetRelname() != "b" {
			t.Fatalf("the SELECT of %q reads from %v, want the one RangeVar b", sql, from)
		}
		b := from[0].GetRangeVar().ProtoReflect()
		raw := protowire.AppendTag(nil, maxFieldNumber(b.Descriptor())+1, protowire.VarintType)
		b.SetUnknown(protowire.AppendVarint(raw, 1))
		if got, ok := treeNamesOf(tree); ok || len(got.relations) != 0 {
			t.Errorf("treeNamesOf(%q) with unknown bytes on the RangeVar of b = %#v, ok=%v; want no relation, false", sql, got, ok)
		}
	})
}

// parseStatements is the contract for statement kinds, byte spans, and empty-vs-nil slices: a
// comment-only migration yields a non-nil empty slice so Census distinguishes it from a parse
// failure, spans slice the original SQL across leading comments, quoted semicolons, multibyte UTF-8
// characters, and a final statement with StmtLen 0, descriptor names feed statementKind's fallback
// text, and names preserves qualified-name length by mapping non-String parts such as A_Star to "".
func TestParseStatementsReadsEachStatementsKindAndText(t *testing.T) {
	t.Parallel()

	t.Run("comment only yields non-nil empty slice", func(t *testing.T) {
		const sql = "-- only a comment\n/* and another */\n"
		stmts, ok := parseStatements(sql)
		if !ok || stmts == nil || len(stmts) != 0 {
			t.Fatalf("parseStatements(%q) = %#v (nil=%v), ok=%v; want non-nil empty slice, true", sql, stmts, stmts == nil, ok)
		}
	})

	t.Run("syntax error yields nil, false and parser diagnostic", func(t *testing.T) {
		const sql = "selec 1"
		if stmts, ok := parseStatements(sql); stmts != nil || ok {
			t.Errorf("parseStatements(%q) = %#v, %v; want nil, false", sql, stmts, ok)
		}
		_, err := parseTree(sql)
		const wantErr = `syntax error at or near "selec"`
		if err == nil || err.Error() != wantErr {
			t.Errorf("parseTree(%q) err = %v, want %q", sql, err, wantErr)
		}
	})

	t.Run("leading comment, quoted semicolon, multibyte UTF-8, and trailing statement without semicolon", func(t *testing.T) {
		const sql = "-- head\ninsert into t values ('a;b'); /* é */ select 'ü' as \"名\""
		tree, err := parseTree(sql)
		if err != nil {
			t.Fatalf("parseTree: %v", err)
		}
		if len(tree.GetStmts()) != 2 {
			t.Fatalf("parseTree got %d RawStmts, want 2", len(tree.GetStmts()))
		}
		if got := tree.Stmts[0]; got.StmtLocation != 0 || got.StmtLen != 36 {
			t.Errorf("RawStmt[0] location=%d len=%d, want 0, 36", got.StmtLocation, got.StmtLen)
		}
		if got := tree.Stmts[1]; got.StmtLocation != 37 || got.StmtLen != 0 {
			t.Errorf("RawStmt[1] location=%d len=%d, want 37, 0", got.StmtLocation, got.StmtLen)
		}

		stmts, ok := parseStatements(sql)
		if !ok || len(stmts) != 2 {
			t.Fatalf("parseStatements = %d stmts, ok=%v; want 2, true", len(stmts), ok)
		}
		if stmts[0].node != "InsertStmt" || stmts[0].text != "-- head\ninsert into t values ('a;b')" {
			t.Errorf("stmts[0] = {node:%q text:%q}, want InsertStmt and %q", stmts[0].node, stmts[0].text, "-- head\ninsert into t values ('a;b')")
		}
		if stmts[1].node != "SelectStmt" || stmts[1].text != " /* é */ select 'ü' as \"名\"" {
			t.Errorf("stmts[1] = {node:%q text:%q}, want SelectStmt and %q", stmts[1].node, stmts[1].text, " /* é */ select 'ü' as \"名\"")
		}
	})

	t.Run("statementKind fallback uses descriptor name CreateSeqStmt", func(t *testing.T) {
		stmts, ok := parseStatements("create sequence s")
		if !ok || len(stmts) != 1 {
			t.Fatalf("parseStatements = %d stmts, ok=%v; want 1, true", len(stmts), ok)
		}
		if stmts[0].node != "CreateSeqStmt" {
			t.Fatalf("stmts[0].node = %q, want CreateSeqStmt", stmts[0].node)
		}
		const wantKind = "a statement Postgres parses as CreateSeqStmt"
		if got := statementKind(stmts[0].node); got != wantKind {
			t.Errorf("statementKind(%q) = %q, want %q", stmts[0].node, got, wantKind)
		}
	})

	for _, tc := range []struct {
		name string
		sql  string
		want pgx.Identifier
	}{
		{name: "ColumnRef with A_Star", sql: `select t.*`, want: pgx.Identifier{"t", ""}},
		{name: "ColumnRef with quoted qualifier", sql: `select "A".b`, want: pgx.Identifier{"A", "b"}},
		{name: "FuncCall qualified name", sql: `select pg_catalog.now()`, want: pgx.Identifier{"pg_catalog", "now"}},
	} {
		t.Run("names/"+tc.name, func(t *testing.T) {
			stmts, ok := parseStatements(tc.sql)
			if !ok || len(stmts) != 1 {
				t.Fatalf("parseStatements(%q) = %d stmts, ok=%v; want 1, true", tc.sql, len(stmts), ok)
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
// false in boolval, and "" in sval). constant, aConst, and keyLiteral must read the selected
// A_Const arm rather than its Go zero value, on every constant form and on the shipped
// empty-string default in 0007_enrollment_slot.up.sql.
func TestConstantsReadTheArmTheParserSets(t *testing.T) {
	t.Parallel()

	const sql = `insert into t values (0, false, '', null, 1.5, B'1', array[1, 2], '{}'::jsonb)`
	stmts, ok := parseStatements(sql)
	if !ok || len(stmts) != 1 {
		t.Fatalf("parseStatements = %d stmts, ok=%v; want 1, true", len(stmts), ok)
	}
	items := stmts[0].tree.GetInsertStmt().GetSelectStmt().GetSelectStmt().GetValuesLists()[0].GetList().GetItems()
	const int8OID uint32 = 20
	w := &writeReading{c: &classifier{}}

	cases := []struct {
		label      string
		isAConst   bool
		constNull  bool
		constOK    bool
		aConstNull bool
		aConstOK   bool
		keyLitOK   bool
	}{
		{label: "0", isAConst: true, constNull: false, constOK: true, aConstNull: false, aConstOK: true, keyLitOK: true},
		{label: "false", isAConst: true, constNull: false, constOK: true, aConstNull: false, aConstOK: true, keyLitOK: false},
		{label: "''", isAConst: true, constNull: false, constOK: true, aConstNull: false, aConstOK: true, keyLitOK: true},
		{label: "null", isAConst: true, constNull: true, constOK: true, aConstNull: true, aConstOK: true, keyLitOK: true},
		{label: "1.5", isAConst: true, constNull: false, constOK: true, aConstNull: false, aConstOK: true, keyLitOK: false},
		{label: "B'1'", isAConst: true, constNull: false, constOK: true, aConstNull: false, aConstOK: true, keyLitOK: false},
		{label: "array[1, 2]", isAConst: false, constNull: false, constOK: true, keyLitOK: false},
		{label: "'{}'::jsonb", isAConst: false, constNull: false, constOK: false, keyLitOK: false},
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
			klOK, err := w.keyLiteral(item, int8OID)
			if err != nil || klOK != tc.keyLitOK {
				t.Errorf("keyLiteral(%s, int8) = (%v, %v), want (%v, nil)", tc.label, klOK, err, tc.keyLitOK)
			}
		})
	}

	t.Run("0007_enrollment_slot.up.sql default empty string", func(t *testing.T) {
		data, err := os.ReadFile("../cipher/store/migrations/0007_enrollment_slot.up.sql")
		if err != nil {
			t.Fatalf("read migration: %v", err)
		}
		mStmts, ok := parseStatements(string(data))
		if !ok || len(mStmts) == 0 {
			t.Fatalf("parseStatements = %d stmts, ok=%v; want >= 1, true", len(mStmts), ok)
		}
		var defaultExpr *pg_query.Node
		for _, cr := range mStmts[0].tree.GetAlterTableStmt().GetCmds()[0].GetAlterTableCmd().GetDef().GetColumnDef().GetConstraints() {
			if c := cr.GetConstraint(); c != nil && c.GetContype() == pg_query.ConstrType_CONSTR_DEFAULT {
				defaultExpr = c.GetRawExpr()
				break
			}
		}
		if defaultExpr == nil || defaultExpr.GetAConst() == nil {
			t.Fatalf("expected CONSTR_DEFAULT A_Const in 0007_enrollment_slot.up.sql, got %v", defaultExpr)
		}
		if cNull, cOK := constant(defaultExpr); cNull || !cOK {
			t.Errorf("constant(default '') = (null=%v, ok=%v), want (false, true)", cNull, cOK)
		}
		if aNull, aOK := aConst(defaultExpr.GetAConst()); aNull || !aOK {
			t.Errorf("aConst(default '') = (null=%v, ok=%v), want (false, true)", aNull, aOK)
		}
		if klOK, err := w.keyLiteral(defaultExpr, int8OID); err != nil || !klOK {
			t.Errorf("keyLiteral(default '', int8) = (%v, %v), want (true, nil)", klOK, err)
		}
	})
}

// referencedByItsPrimaryKey compares the number of REFERENCES clauses in a migration with the
// number of keyTargets returned by foreignKeyTargets. So foreignKeyTargets must keep duplicates
// (two REFERENCES clauses to one table yield two targets), preserve column lists vs implicit
// primary-key references, normalize qualified and quoted table names via keyTable, and drop only
// a constraint whose pk_attrs holds a non-String element while keeping its sibling. Its callers
// read the targets' count and membership, never their order, so the rows compare them sorted.
func TestForeignKeyTargetsReadEachReferencesClause(t *testing.T) {
	t.Parallel()

	sorted := func(targets []keyTarget) []keyTarget {
		targets = slices.Clone(targets)
		slices.SortFunc(targets, func(a, b keyTarget) int {
			return cmp.Or(strings.Compare(a.table, b.table), slices.Compare(a.columns, b.columns))
		})
		return targets
	}
	equalTargets := func(a, b []keyTarget) bool {
		return slices.EqualFunc(sorted(a), sorted(b), func(x, y keyTarget) bool {
			return x.table == y.table && slices.Equal(x.columns, y.columns)
		})
	}

	for _, tc := range []struct {
		name string
		sql  string
		want []keyTarget
	}{
		{
			name: "two REFERENCES clauses to one table keep both targets",
			sql:  `create table child (a int references parent(id), b int references parent(id))`,
			want: []keyTarget{
				{table: "parent", columns: []string{"id"}},
				{table: "parent", columns: []string{"id"}},
			},
		},
		{
			name: "clause with column list and clause with none",
			sql:  `create table child (a int references parent(id, k), b int references parent)`,
			want: []keyTarget{
				{table: "parent", columns: []string{"id", "k"}},
				{table: "parent", columns: nil},
			},
		},
		{
			name: "qualified and quoted table names read as keyTable names them",
			sql:  `create table child (a int references public.parent(id), b int references other.parent(id), c int references "Public"."QuotedTable"(id), d int references "MixedSchema"."MixedTable"(id))`,
			want: []keyTarget{
				{table: "parent", columns: []string{"id"}},
				{table: "other.parent", columns: []string{"id"}},
				{table: "quotedtable", columns: []string{"id"}},
				{table: "mixedschema.mixedtable", columns: []string{"id"}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stmts, ok := parseStatements(tc.sql)
			if !ok || len(stmts) != 1 {
				t.Fatalf("parseStatements(%q) = %d stmts, ok=%v; want 1, true", tc.sql, len(stmts), ok)
			}
			got := foreignKeyTargets(stmts[0].tree)
			if !equalTargets(got, tc.want) {
				t.Errorf("foreignKeyTargets(%q) = %#v, want %#v", tc.sql, got, tc.want)
			}
		})
	}

	t.Run("non-String pk_attrs element drops that key and keeps its sibling", func(t *testing.T) {
		node := &pg_query.Node{
			Node: &pg_query.Node_CreateStmt{
				CreateStmt: &pg_query.CreateStmt{
					TableElts: []*pg_query.Node{
						{
							Node: &pg_query.Node_Constraint{
								Constraint: &pg_query.Constraint{
									Contype: pg_query.ConstrType_CONSTR_FOREIGN,
									Pktable: &pg_query.RangeVar{Relname: "dropped"},
									PkAttrs: []*pg_query.Node{
										{Node: &pg_query.Node_AStar{AStar: &pg_query.A_Star{}}},
									},
								},
							},
						},
						{
							Node: &pg_query.Node_Constraint{
								Constraint: &pg_query.Constraint{
									Contype: pg_query.ConstrType_CONSTR_FOREIGN,
									Pktable: &pg_query.RangeVar{Relname: "kept"},
									PkAttrs: []*pg_query.Node{
										{Node: &pg_query.Node_String_{String_: &pg_query.String{Sval: "id"}}},
									},
								},
							},
						},
					},
				},
			},
		}
		want := []keyTarget{{table: "kept", columns: []string{"id"}}}
		got := foreignKeyTargets(node)
		if !equalTargets(got, want) {
			t.Errorf("foreignKeyTargets = %#v, want %#v", got, want)
		}
	})
}
