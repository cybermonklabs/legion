package main

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	pgquery "github.com/wasilibs/go-pgquery"
)

const (
	indexObject    = pg.ObjectType_OBJECT_INDEX
	sequenceObject = pg.ObjectType_OBJECT_SEQUENCE
)

type tableObjectName struct {
	kind pg.ObjectType
	name relation
}

type objectBinding struct {
	table      int // Slot zero means there is no readable table binding.
	live       bool
	constraint bool
	free       bool // A sequence with no OWNED BY column, not an ambiguous binding.
}

type historyTable struct {
	name, publicName relation
	known            bool
	view             pg.ObjectType // OBJECT_VIEW or OBJECT_MATVIEW for a view, zero for a table.
}

type tableEdge struct {
	parent, child int
	partition     bool
}

type constraintName struct {
	table int
	name  string
}

type objectHistory struct {
	names       map[relation]int
	tables      []historyTable
	objects     map[tableObjectName]objectBinding
	constraints map[constraintName]bool
	uncertain   map[relation]bool // Schemas with relation names PostgreSQL chose that we cannot read.
	edges       []tableEdge
	types       map[relation]bool
	routines    map[string][]*routineDefinition
}

type objectHistories struct{ base, head *objectHistory }

func (h objectHistories) clone() objectHistories {
	return objectHistories{base: h.base.clone(), head: h.head.clone()}
}

// Apply each version in order. A deployment with a recorded version won't run a
// replacement of that file, so base and head must each be able to explain a target.
func readObjectHistories(base, head, added []pgmigrate.Migration) (objectHistories, error) {
	versions := make(map[int]bool, len(added))
	for _, migration := range added {
		versions[migration.Version] = true
	}
	before := newObjectHistory()
	var after *objectHistory
	fork := func() {
		if after == nil {
			after = before.clone()
		}
	}
	for i, j := 0, 0; i < len(base) || j < len(head); {
		if j < len(head) && versions[head[j].Version] {
			j++ // Added files are judged separately in version order.
			continue
		}
		switch {
		case j == len(head) || i < len(base) && base[i].Version < head[j].Version:
			fork()
			if err := applyMigration(base[i], before); err != nil {
				return objectHistories{}, err
			}
			i++
		case i == len(base) || head[j].Version < base[i].Version:
			fork()
			if err := applyMigration(head[j], after); err != nil {
				return objectHistories{}, err
			}
			j++
		default:
			if base[i].SQL == head[j].SQL {
				if err := applyMigration(base[i], before, after); err != nil {
					return objectHistories{}, err
				}
			} else {
				fork()
				if err := applyMigration(base[i], before); err != nil {
					return objectHistories{}, err
				}
				if err := applyMigration(head[j], after); err != nil {
					return objectHistories{}, err
				}
			}
			i++
			j++
		}
	}
	// The head history is a copy of its own even where no version differs: the caller changes
	// each side's routines apart.
	fork()
	return objectHistories{base: before, head: after}, nil
}

func newObjectHistory() *objectHistory {
	return &objectHistory{
		names: make(map[relation]int), tables: []historyTable{{}}, objects: make(map[tableObjectName]objectBinding),
		constraints: make(map[constraintName]bool), uncertain: make(map[relation]bool),
	}
}

func (h *objectHistory) clone() *objectHistory {
	return &objectHistory{maps.Clone(h.names), slices.Clone(h.tables), maps.Clone(h.objects),
		maps.Clone(h.constraints), maps.Clone(h.uncertain), slices.Clone(h.edges), maps.Clone(h.types), maps.Clone(h.routines)}
}

func applyMigration(m pgmigrate.Migration, histories ...*objectHistory) error {
	parsed, err := pgquery.Parse(m.SQL)
	if err != nil {
		return fmt.Errorf("read table objects in %s: %w", m.Name, err)
	}
	applyStatements(parsed, m.SQL, histories...)
	return nil
}

func applyStatements(parsed *pg.ParseResult, sql string, histories ...*objectHistory) {
	for _, raw := range parsed.Stmts {
		applyStatement(raw, sql, histories...)
	}
}

// applyStatement records one statement of sql in each history. The histories share the definition
// of a function it creates, so the function's body is read once.
func applyStatement(raw *pg.RawStmt, sql string, histories ...*objectHistory) {
	routine, definition := newRoutine(raw, sql)
	for _, history := range histories {
		if history != nil {
			history.applyRoutine(raw.Stmt, routine, definition)
			history.apply(raw.Stmt)
		}
	}
}

// carryAddedFile records in both histories the changes of an accepted or admitted added file that a
// later added file of the pull request sees: its routine changes, and each drop, rename or move that
// takes a view's name out of the history, so that the later file can give the name to a relation of
// another owner. The file's relation creates and its other relation changes stay out of the history.
func carryAddedFile(m pgmigrate.Migration, histories objectHistories) error {
	parsed, err := pgquery.Parse(m.SQL)
	if err != nil {
		return fmt.Errorf("read routine and view changes in %s: %w", m.Name, err)
	}
	for _, stmt := range parsed.Stmts {
		routine, definition := newRoutine(stmt, m.SQL)
		for _, history := range [2]*objectHistory{histories.base, histories.head} {
			history.applyRoutine(stmt.Stmt, routine, definition)
			history.freeViewName(stmt.Stmt)
		}
	}
	return nil
}

// apply records stmt's relation changes.
func (h *objectHistory) apply(stmt *pg.Node) {
	switch stmt := stmt.Node.(type) {
	case *pg.Node_IndexStmt:
		n := stmt.IndexStmt
		table := relationOf(n.Relation)
		name := n.Idxname
		if name == "" {
			var ok bool
			name, ok = h.indexName(table, "idx", "", n.IndexParams, n.IndexIncludingParams, false)
			if !ok {
				h.uncertain[namespace(table)] = true
				return
			}
		}
		h.bind(tableObjectName{indexObject, inSchema(table, name)}, objectBinding{table: h.table(table)}, n.IfNotExists)
	case *pg.Node_CreateSeqStmt:
		n := stmt.CreateSeqStmt
		table := h.table(ownedBy(n.Options))
		h.bind(tableObjectName{sequenceObject, relationOf(n.Sequence)}, objectBinding{table: table, free: table == 0}, n.IfNotExists)
	case *pg.Node_AlterSeqStmt:
		n := stmt.AlterSeqStmt
		key := tableObjectName{sequenceObject, relationOf(n.Sequence)}
		if existing := h.objects[key]; existing.live {
			if table, set := sequenceOwnership(n.Options); set {
				existing.table = h.table(table)
				existing.free = existing.table == 0
				h.objects[key] = existing
			}
		}
	case *pg.Node_CreateStmt:
		h.createTable(stmt.CreateStmt)
	case *pg.Node_CreateForeignTableStmt:
		h.createTable(stmt.CreateForeignTableStmt.BaseStmt)
	case *pg.Node_CreateTableAsStmt:
		n := stmt.CreateTableAsStmt
		id := h.table(relationOf(n.Into.GetRel()))
		view := pg.ObjectType_OBJECT_TYPE_UNDEFINED
		if n.Objtype == pg.ObjectType_OBJECT_MATVIEW {
			view = n.Objtype
		}
		h.tables[id].known, h.tables[id].view = true, view
	case *pg.Node_SelectStmt:
		if into := stmt.SelectStmt.IntoClause; into != nil {
			h.tables[h.table(relationOf(into.Rel))].known = true
		}
	case *pg.Node_ViewStmt:
		id := h.table(relationOf(stmt.ViewStmt.View))
		h.tables[id].known, h.tables[id].view = true, pg.ObjectType_OBJECT_VIEW
	case *pg.Node_CreateEnumStmt:
		h.addType(qualifiedName(stmt.CreateEnumStmt.TypeName))
	case *pg.Node_CreateRangeStmt:
		h.addType(qualifiedName(stmt.CreateRangeStmt.TypeName))
	case *pg.Node_CompositeTypeStmt:
		h.addType(relationOf(stmt.CompositeTypeStmt.Typevar))
	case *pg.Node_CreateDomainStmt:
		h.addType(qualifiedName(stmt.CreateDomainStmt.Domainname))
	case *pg.Node_DefineStmt:
		if n := stmt.DefineStmt; n.Kind == pg.ObjectType_OBJECT_TYPE {
			h.addType(qualifiedName(n.Defnames))
		}
	case *pg.Node_AlterTableStmt:
		if n := stmt.AlterTableStmt; tableObject(n.Objtype) {
			h.alterTable(n)
		}
	case *pg.Node_RenameStmt:
		n := stmt.RenameStmt
		from := relationOf(n.Relation)
		switch {
		case n.RenameType == indexObject || n.RenameType == sequenceObject:
			h.moveObject(tableObjectName{n.RenameType, from}, inSchema(from, n.Newname))
		case tableObject(n.RenameType):
			h.moveTable(from, inSchema(from, n.Newname))
		case typeObject(n.RenameType):
			name := nameTarget(n.Object)
			h.moveType(name, inSchema(name, n.Newname))
		case n.RenameType == pg.ObjectType_OBJECT_TABCONSTRAINT:
			id := h.names[from]
			if h.constraints[constraintName{id, n.Subname}] {
				delete(h.constraints, constraintName{id, n.Subname})
				h.constraints[constraintName{id, n.Newname}] = true
			}
			index := tableObjectName{indexObject, inSchema(from, n.Subname)}
			if binding := h.objects[index]; binding.constraint && binding.table == id {
				h.moveObject(index, inSchema(from, n.Newname))
			}
		}
	case *pg.Node_AlterObjectSchemaStmt:
		n := stmt.AlterObjectSchemaStmt
		from := relationOf(n.Relation)
		to := from
		to.schema = n.Newschema
		if n.ObjectType == indexObject || n.ObjectType == sequenceObject {
			h.moveObject(tableObjectName{n.ObjectType, from}, to)
		} else if tableObject(n.ObjectType) {
			h.moveTable(from, to)
		} else if typeObject(n.ObjectType) {
			name := nameTarget(n.Object)
			to := name
			to.schema = n.Newschema
			h.moveType(name, to)
		}
	case *pg.Node_DropStmt:
		n := stmt.DropStmt
		for _, target := range n.Objects {
			name := objectRelation(target, false)
			if n.RemoveType == indexObject || n.RemoveType == sequenceObject {
				h.retire(tableObjectName{n.RemoveType, name})
			} else if tableObject(n.RemoveType) {
				h.dropTable(h.names[name])
			} else if typeObject(n.RemoveType) {
				delete(h.types, nameTarget(target))
			}
		}
	}
}

// freeViewName records stmt in the history when it takes the name of a view or materialized view
// that the history holds out of it: DROP VIEW or DROP MATERIALIZED VIEW, or a rename or SET SCHEMA,
// which ALTER TABLE can also name. It records no other change.
func (h *objectHistory) freeViewName(stmt *pg.Node) {
	switch n := stmt.Node.(type) {
	case *pg.Node_DropStmt:
		if viewObject(n.DropStmt.RemoveType) {
			for _, target := range n.DropStmt.Objects {
				if id := h.names[objectRelation(target, false)]; h.tables[id].view != 0 {
					h.dropTable(id)
				}
			}
		}
	case *pg.Node_RenameStmt:
		if tableObject(n.RenameStmt.RenameType) && h.liveTable(relationOf(n.RenameStmt.Relation)).view != 0 {
			h.apply(stmt)
		}
	case *pg.Node_AlterObjectSchemaStmt:
		if tableObject(n.AlterObjectSchemaStmt.ObjectType) && h.liveTable(relationOf(n.AlterObjectSchemaStmt.Relation)).view != 0 {
			h.apply(stmt)
		}
	}
}

func (h *objectHistory) addType(name relation) {
	if h.types == nil {
		h.types = make(map[relation]bool)
	}
	h.types[name] = true
}

func (h *objectHistory) moveType(from, to relation) {
	if h.types[from] {
		delete(h.types, from)
		h.types[to] = true
	}
}

func (h *objectHistory) table(name relation) int {
	id := h.names[name]
	if id == 0 && name.name != "" {
		id = len(h.tables)
		h.names[name] = id
		entry := historyTable{name: name}
		if name.catalog == "" && name.schema == "public" {
			entry.publicName = name
		}
		h.tables = append(h.tables, entry)
	}
	return id
}

func (h *objectHistory) bind(key tableObjectName, binding objectBinding, ifNotExists bool) {
	if previous := h.objects[key]; previous.live {
		if ifNotExists {
			return
		}
		if previous.table != binding.table || previous.free != binding.free {
			binding.table, binding.free = 0, false
		}
	}
	binding.live = true
	h.objects[key] = binding
}

func (h *objectHistory) retire(key tableObjectName) {
	if binding := h.objects[key]; binding.live {
		binding.live = false
		h.objects[key] = binding
		if binding.constraint {
			delete(h.constraints, constraintName{binding.table, key.name.name})
		}
	}
}

func (h *objectHistory) moveObject(key tableObjectName, to relation) {
	if key.name == to {
		return
	}
	if binding := h.objects[key]; binding.live {
		h.retire(key)
		h.bind(tableObjectName{key.kind, to}, binding, false)
		if binding.constraint {
			h.constraints[constraintName{binding.table, to.name}] = true
		}
	}
}

func (h *objectHistory) moveTable(from, to relation) {
	id := h.names[from]
	if id == 0 || from == to {
		return
	}
	delete(h.names, from)
	h.names[to] = id
	h.tables[id].name = to
	if to.catalog == "" && to.schema == "public" {
		h.tables[id].publicName = to
	}
	if namespace(from) != namespace(to) {
		for key, binding := range h.objects {
			if binding.live && binding.table == id && namespace(key.name) != namespace(to) {
				h.moveObject(key, inSchema(to, key.name.name))
			}
		}
	}
}

func (h *objectHistory) dropTable(id int) {
	h.retireTable(id)
	h.edges = slices.DeleteFunc(h.edges, func(edge tableEdge) bool {
		return !h.tableIsLive(edge.parent) || !h.tableIsLive(edge.child)
	})
}

func (h *objectHistory) tableIsLive(id int) bool {
	return id != 0 && h.names[h.tables[id].name] == id
}

func (h *objectHistory) retireTable(id int) {
	if !h.tableIsLive(id) {
		return
	}
	delete(h.names, h.tables[id].name)
	for key, binding := range h.objects {
		if binding.table == id {
			h.retire(key)
		}
	}
	for name := range h.constraints {
		if name.table == id {
			delete(h.constraints, name)
		}
	}
	for _, edge := range h.edges {
		if edge.parent == id && edge.partition {
			h.retireTable(edge.child)
		}
	}
	// Keep retired object bindings, but a later CREATE gets a new table identity.
}

func (h *objectHistory) createTable(n *pg.CreateStmt) {
	name := relationOf(n.Relation)
	id := h.table(name)
	if h.tables[id].known && n.IfNotExists {
		return
	}
	h.tables[id].known = true
	for _, parent := range n.InhRelations {
		h.addEdge(h.table(relationOf(parent.GetRangeVar())), id, n.Partbound != nil)
	}
	// Check all column-generated sequences before deriving constraint index names.
	var constraints []indexConstraint
	for _, element := range n.TableElts {
		constraints = h.columnObjects(id, element.GetColumnDef(), constraints)
		if c := element.GetConstraint(); c != nil {
			constraints = append(constraints, indexConstraint{"", c, c.Conname})
		}
		// PostgreSQL's TableLikeClause bitmask (not the protobuf enum ordinals).
		const likeIdentityOrIndexes = 1<<5 | 1<<6
		if like := element.GetTableLikeClause(); like != nil && like.Options&likeIdentityOrIndexes != 0 {
			h.uncertain[namespace(name)] = true
		}
	}
	h.recordConstraints(id, constraints)
}

func (h *objectHistory) alterTable(n *pg.AlterTableStmt) {
	name := relationOf(n.Relation)
	id := h.table(name)
	var constraints []indexConstraint
	for _, node := range n.Cmds {
		cmd := node.GetAlterTableCmd()
		switch cmd.GetSubtype() {
		case pg.AlterTableType_AT_AddColumn:
			constraints = h.columnObjects(id, cmd.Def.GetColumnDef(), constraints)
		case pg.AlterTableType_AT_AddIdentity:
			h.identitySequence(id, cmd.Name, cmd.Def.GetConstraint().GetOptions())
		case pg.AlterTableType_AT_AddConstraint:
			if c := cmd.Def.GetConstraint(); c != nil {
				constraints = append(constraints, indexConstraint{"", c, c.Conname})
			}
		case pg.AlterTableType_AT_DropConstraint:
			delete(h.constraints, constraintName{id, cmd.Name})
			key := tableObjectName{indexObject, inSchema(name, cmd.Name)}
			if binding := h.objects[key]; binding.constraint && binding.table == id {
				h.retire(key)
			}
		case pg.AlterTableType_AT_AttachPartition:
			h.addEdge(id, h.table(relationOf(cmd.Def.GetPartitionCmd().GetName())), true)
		case pg.AlterTableType_AT_DetachPartition, pg.AlterTableType_AT_DetachPartitionFinalize:
			if part := cmd.Def.GetPartitionCmd(); !part.GetConcurrent() {
				h.removeEdge(id, h.names[relationOf(part.GetName())])
			}
		case pg.AlterTableType_AT_AddInherit:
			h.addEdge(h.table(relationOf(cmd.Def.GetRangeVar())), id, false)
		case pg.AlterTableType_AT_DropInherit:
			h.removeEdge(h.names[relationOf(cmd.Def.GetRangeVar())], id)
		}
	}
	h.recordConstraints(id, constraints)
}

func (h *objectHistory) columnObjects(table int, col *pg.ColumnDef, constraints []indexConstraint) []indexConstraint {
	if col == nil {
		return constraints
	}
	h.columnSequence(table, col)
	for _, node := range col.Constraints {
		if c := node.GetConstraint(); c != nil {
			constraints = append(constraints, indexConstraint{col.Colname, c, c.Conname})
		}
	}
	return constraints
}

func (h *objectHistory) addEdge(parent, child int, partition bool) {
	edge := tableEdge{parent, child, partition}
	if !slices.Contains(h.edges, edge) {
		h.edges = append(h.edges, edge)
	}
}

func (h *objectHistory) removeEdge(parent, child int) {
	h.edges = slices.DeleteFunc(h.edges, func(edge tableEdge) bool { return edge.parent == parent && edge.child == child })
}

func (h *objectHistory) columnSequence(table int, col *pg.ColumnDef) {
	for _, constraint := range col.Constraints {
		if c := constraint.GetConstraint(); c.GetContype() == pg.ConstrType_CONSTR_IDENTITY {
			h.identitySequence(table, col.Colname, c.Options)
			return
		}
	}
	if names := col.TypeName.GetNames(); len(names) == 1 && len(col.TypeName.ArrayBounds) == 0 {
		switch names[0].GetString_().GetSval() {
		case "smallserial", "serial2", "serial", "serial4", "bigserial", "serial8":
			h.identitySequence(table, col.Colname, nil)
		}
	}
}

func (h *objectHistory) identitySequence(table int, column string, options []*pg.Node) {
	rel := h.tables[table].name
	for _, option := range options {
		if def := option.GetDefElem(); def.GetDefname() == "sequence_name" {
			key := objectRelation(def.Arg, false)
			if len(def.Arg.GetList().GetItems()) == 1 {
				key = inSchema(rel, key.name)
			}
			h.bind(tableObjectName{sequenceObject, key}, objectBinding{table: table}, false)
			return
		}
	}
	if name, ok := h.chooseName(rel, column, "seq", false); ok {
		h.bind(tableObjectName{sequenceObject, inSchema(rel, name)}, objectBinding{table: table}, false)
	}
}

func ownedBy(options []*pg.Node) relation {
	table, _ := sequenceOwnership(options)
	return table
}

func sequenceOwnership(options []*pg.Node) (relation, bool) {
	for _, option := range options {
		if def := option.GetDefElem(); def.GetDefname() == "owned_by" {
			return objectRelation(def.Arg, true), true // OWNED BY NONE has no table.
		}
	}
	return relation{}, false
}

type indexConstraint struct {
	column string
	def    *pg.Constraint
	name   string
}

// PRIMARY KEY and UNIQUE over the same simple columns may share an index.
// PostgreSQL keeps the primary index first and takes a name from a redundant
// constraint if the index would otherwise have no explicit name.
func (h *objectHistory) recordConstraints(table int, constraints []indexConstraint) {
	if len(constraints) == 0 {
		return
	}
	for i, c := range constraints {
		if c.def.Contype == pg.ConstrType_CONSTR_PRIMARY {
			copy(constraints[1:i+1], constraints[:i])
			constraints[0] = c
			break
		}
	}
	for i, c := range constraints {
		if c.def == nil {
			continue
		}
		if c.def.Contype == pg.ConstrType_CONSTR_PRIMARY || c.def.Contype == pg.ConstrType_CONSTR_UNIQUE {
			for j := i + 1; j < len(constraints); j++ {
				other := constraints[j]
				if other.def != nil && other.def.Contype == pg.ConstrType_CONSTR_UNIQUE && sameUniqueIndex(c, other) {
					if c.name == "" {
						c.name = other.name
					}
					constraints[j].def = nil
				}
			}
		}
		h.recordConstraint(table, c.column, c.name, c.def)
	}
}

func sameUniqueIndex(a, b indexConstraint) bool {
	if a.def.Indexname != "" || b.def.Indexname != "" ||
		a.def.AccessMethod != b.def.AccessMethod || a.def.NullsNotDistinct != b.def.NullsNotDistinct ||
		a.def.Deferrable != b.def.Deferrable || a.def.Initdeferred != b.def.Initdeferred {
		return false
	}
	keys := func(c indexConstraint) int {
		if c.column != "" && len(c.def.Keys) == 0 {
			return 1
		}
		return len(c.def.Keys)
	}
	key := func(c indexConstraint, i int) string {
		if len(c.def.Keys) == 0 {
			return c.column
		}
		return c.def.Keys[i].GetString_().GetSval()
	}
	if keys(a) == 0 || keys(a) != keys(b) || len(a.def.Including) != len(b.def.Including) {
		return false
	}
	for i := range keys(a) {
		if k := key(a, i); k == "" || k != key(b, i) {
			return false
		}
	}
	for i, node := range a.def.Including {
		if name := node.GetString_().GetSval(); name == "" || name != b.def.Including[i].GetString_().GetSval() {
			return false
		}
	}
	return true
}

func (h *objectHistory) recordConstraint(table int, column, name string, c *pg.Constraint) {
	rel := h.tables[table].name
	var label string
	switch c.Contype {
	case pg.ConstrType_CONSTR_PRIMARY:
		label = "pkey"
	case pg.ConstrType_CONSTR_UNIQUE:
		label = "key"
	case pg.ConstrType_CONSTR_EXCLUSION:
		label = "excl"
	}
	if label != "" {
		if c.Indexname != "" { // ADD CONSTRAINT ... USING INDEX
			existing := tableObjectName{indexObject, inSchema(rel, c.Indexname)}
			if binding := h.objects[existing]; !binding.live || binding.table != table {
				return
			}
			if name == "" {
				name = c.Indexname
			}
			h.moveObject(existing, inSchema(rel, name))
		} else if name == "" {
			switch {
			case label == "pkey":
				name, _ = h.chooseName(rel, "", label, true)
			case label == "excl":
				name, _ = h.indexName(rel, label, "", c.Exclusions, c.Including, true)
			default:
				if len(c.Keys) != 0 {
					column = ""
				}
				name, _ = h.indexName(rel, label, column, c.Keys, c.Including, true)
			}
		}
		if name == "" {
			h.uncertain[namespace(rel)] = true
			return
		}
		h.bind(tableObjectName{indexObject, inSchema(rel, name)}, objectBinding{table: table, constraint: true}, false)
	}
	if name != "" {
		h.constraints[constraintName{table, name}] = true
	}
}

func (h *objectHistory) indexName(table relation, label, first string, keys, includes []*pg.Node, constraint bool) (string, bool) {
	if first != "" && len(includes) == 0 {
		return h.chooseName(table, first, label, constraint)
	}
	var addition strings.Builder
	var seen []string
	if first != "" {
		addition.WriteString(first)
		seen = append(seen, first)
	}
	for _, columns := range [][]*pg.Node{keys, includes} {
		for _, node := range columns {
			if parts := node.GetList().GetItems(); len(parts) > 0 { // An EXCLUDE entry is [IndexElem, operator].
				node = parts[0]
			}
			part := node.GetString_().GetSval()
			if element := node.GetIndexElem(); element != nil {
				part = element.Name
			}
			if part == "" || slices.Contains(seen, part) {
				return "", false // Don't guess expression or deduplicated index-column names.
			}
			seen = append(seen, part)
			if addition.Len() != 0 {
				addition.WriteByte('_')
			}
			addition.WriteString(part)
		}
	}
	if addition.Len() == 0 {
		return "", false
	}
	return h.chooseName(table, addition.String(), label, constraint)
}

// PostgreSQL ChooseRelationName reserves 63 bytes for the name, truncates the
// longer component first, and numbers the label until the namespace is free.
func (h *objectHistory) chooseName(table relation, addition, label string, constraint bool) (string, bool) {
	if h.uncertain[namespace(table)] || table.name == "" {
		return "", false
	}
	for i := 0; ; i++ {
		suffix := label
		if i > 0 {
			suffix += strconv.Itoa(i)
		}
		n := 63 - len(suffix) - 1
		if addition != "" {
			n--
		}
		a, b := len(table.name), len(addition)
		for a+b > n {
			if a > b {
				a--
			} else {
				b--
			}
		}
		name := clipName(table.name, a)
		if addition != "" {
			name += "_" + clipName(addition, b)
		}
		name += "_" + suffix
		key := inSchema(table, name)
		if h.names[key] != 0 || h.objects[tableObjectName{indexObject, key}].live || h.objects[tableObjectName{sequenceObject, key}].live {
			continue
		}
		if constraint {
			collision := false
			for c := range h.constraints {
				if c.name == name && namespace(h.tables[c.table].name) == namespace(table) {
					collision = true
					break
				}
			}
			if collision {
				continue
			}
		}
		return name, true
	}
}

func clipName(name string, n int) string {
	for n < len(name) && !utf8.RuneStart(name[n]) {
		n--
	}
	return name[:n]
}

func namespace(rel relation) relation { return inSchema(rel, "") }
func inSchema(rel relation, name string) relation {
	rel.name = name
	return rel
}
