package pgmigrate

// TouchKind is what a Touch says a statement may change of the object it names.
type TouchKind int

const (
	// TouchRelation is the relation itself, or what its name denotes: its name, its size, its
	// partitions or inheritance children, or its indexes.
	TouchRelation TouchKind = iota + 1
	// TouchPart is a column or a constraint of the table and nothing else: no index is built,
	// dropped or renamed, and the table keeps its name, its tree and its files.
	TouchPart
	TouchType
	TouchFunction
)

// TouchReach identifies which relations an effect can change.
type TouchReach uint8

const (
	// TouchOwn changes only the named relation and its owning table, if it is an index.
	TouchOwn TouchReach = iota
	// TouchPartitions changes the partition tree of a partitioned relation, otherwise its own storage.
	TouchPartitions
	// TouchInheritance changes the named relation and all its inheritance descendants.
	TouchInheritance
	// TouchAny can change any object of the touch's kind.
	TouchAny
)

// Touch is one object a statement may change, with the reach of that effect.
type Touch struct {
	Kind     TouchKind
	Relation RelationName
	Reach    TouchReach
}

// Touches gives each object st may change and how far its effect reaches. Consumers resolve a
// partition reach from the catalog, conservatively keeping the inheritance tree when the relation's
// kind is unknown or may have changed. A placeholder and TRUNCATE CASCADE have TouchAny reach.
func Touches(st Statement) []Touch {
	var touches []Touch
	onReach := func(kind TouchKind, reach TouchReach, names ...RelationName) {
		for _, name := range names {
			if name != (RelationName{}) {
				scope := reach
				if name.Placeholder != "" {
					scope = TouchAny
				}
				touches = append(touches, Touch{Kind: kind, Relation: name, Reach: scope})
			}
		}
	}
	on := func(kind TouchKind, names ...RelationName) {
		reach := TouchOwn
		if kind == TouchRelation || kind == TouchPart {
			reach = TouchInheritance
		}
		onReach(kind, reach, names...)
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
		if s.Kind == TableRename || s.Detached != (RelationName{}) || s.Index != (RelationName{}) || s.DropsColumn {
			on(TouchRelation, s.Table, s.Detached)
			break
		}
		on(TouchPart, s.Table)
	case Truncate:
		reach := TouchInheritance
		if s.Cascade {
			reach = TouchAny
		} else if s.Only {
			reach = TouchOwn
		}
		onReach(TouchRelation, reach, s.Table)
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
		reach := TouchPartitions
		if s.Only {
			reach = TouchOwn
		}
		onReach(TouchRelation, reach, s.Table)
		onReach(TouchRelation, TouchOwn, s.Index)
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
