package pgmigrate

// TouchKind is what a Touch says a statement may change of the object it names.
type TouchKind int

const (
	// TouchRelation is the relation itself, or what its name denotes: its name, its size, its
	// partitions or inheritance children, or its indexes.
	TouchRelation TouchKind = iota + 1
	// TouchPart is a column or a constraint of the table and nothing else: no index is built or
	// dropped, and the table keeps its name, its tree and its files.
	TouchPart
	TouchType
	TouchFunction
)

// Touch is one object a statement may change, by the name the statement writes.
type Touch struct {
	Kind     TouchKind
	Relation RelationName // the relation, an index by its own name among them, or the type or the function
	Any      bool         // a placeholder stood for the name: matches every object of its kind
}

// Touches gives each object st may change, so a guard that judges a later statement by facts read
// before a run knows which of them an earlier statement may have changed. A relation's touch is
// TouchPart where st changes only a column or a constraint of it: an AddColumn, a RenameColumn,
// and an alter table subcommand that builds and drops no index (a TableStatement other than a
// detach, a trigger, a grant, a lock and the like among them). Every other relation st names is
// TouchRelation: a table it creates, drops, renames, truncates, attaches, detaches or makes a
// partition or an inheritance child of, the table whose indexes it builds, rebuilds or drops, a
// drop constraint's table among them, since PostgreSQL drops the index a constraint owns with it,
// and an index it names by its own name. A domain or a type it alters, renames or drops gives
// TouchType, and a function or a procedure it defines, alters, renames or drops TouchFunction. A
// data statement, a CreateType, whose type is new, the other NoTable statements, a RenameSchema, an
// Unclassified statement and DynamicSQL give none.
func Touches(st Statement) []Touch {
	var touches []Touch
	on := func(kind TouchKind, names ...RelationName) {
		for _, name := range names {
			if name != (RelationName{}) {
				touches = append(touches, Touch{Kind: kind, Relation: name, Any: name.Placeholder != ""})
			}
		}
	}
	switch s := st.(type) {
	case CreateTable:
		on(TouchRelation, s.Table, s.PartitionOf)
		on(TouchRelation, s.Inherits...)
	case NoTable:
		switch s.DropKind {
		case DropTable, DropView, DropMaterializedView, DropForeignTable, DropSequence:
			on(TouchRelation, s.Dropped...)
		case DropType:
			on(TouchType, s.Dropped...)
		case DropFunction, DropProcedure, DropRoutine:
			on(TouchFunction, s.Dropped...)
		}
	case RenameRelation:
		on(TouchRelation, s.Relation, s.To)
	case RenameColumn:
		on(TouchPart, s.Table)
	case DropConstraint:
		on(TouchRelation, s.Table)
	case TableStatement:
		if s.Detached != (RelationName{}) {
			on(TouchRelation, s.Table, s.Detached)
			break
		}
		on(TouchPart, s.Table)
	case Truncate:
		on(TouchRelation, s.Table)
	case RenameType:
		on(TouchType, s.From, s.To)
	case AlterDomain:
		on(TouchType, s.Domain)
	case AlterTypeAttribute:
		on(TouchType, s.Type)
	case AddColumn:
		on(TouchPart, s.Table)
	case AlterColumnType:
		on(TouchRelation, s.Table)
	case ReindexTable:
		on(TouchRelation, s.Table)
	case ClusterTable:
		on(TouchRelation, s.Table)
	case TableRewrite:
		on(TouchRelation, s.Table)
	case AddIndexConstraint:
		on(TouchRelation, s.Table)
	case PlaceholderConstraint:
		on(TouchRelation, s.Table)
	case AttachPartition:
		on(TouchRelation, s.Table, s.Partition)
	case IndexBuildStatement:
		on(TouchRelation, s.Table, s.Index)
	case UnclassifiedAlter:
		on(TouchRelation, s.Table, s.Inherits)
	case IndexDropStatement:
		on(TouchRelation, s.Indexes...)
	case ReindexIndex:
		on(TouchRelation, s.Index)
	case AlterIndexOther:
		on(TouchRelation, s.Index)
	case CreateFunction:
		on(TouchFunction, s.Name)
	case AlterFunction:
		on(TouchFunction, s.Function)
	case RenameFunction:
		on(TouchFunction, s.Function, s.To)
	}
	return touches
}
