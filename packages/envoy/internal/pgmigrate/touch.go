package pgmigrate

// TouchKind is what a Touch says a statement may change of the object it names.
type TouchKind int

const (
	// TouchRelation changes storage or indexes while preserving relation kind and topology.
	TouchRelation TouchKind = iota + 1
	// TouchPart is a column or a constraint of the table and nothing else: no index is built,
	// dropped or renamed, and the table keeps its name, its tree and its files.
	TouchPart
	TouchType
	TouchFunction
	// TouchIdentity also changes a relation's identity, kind, or partition/inheritance topology.
	TouchIdentity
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

// Touches gives each object st may change, so a guard judging later statements from pre-run facts
// knows which facts may no longer hold. TouchPart changes only a column or constraint, preserving
// the relation's identity, tree, storage and indexes. TouchRelation changes storage or indexes;
// TouchIdentity can also change the relation's identity, catalog kind or topology. Types and
// domains give TouchType, and function and procedure definitions give TouchFunction. Data writes,
// new types and other NoTable statements give no catalog effect. Each effect has its own reach:
// an ordinary index's owning table alone, a partition tree, an inheritance tree or every relation.
// Consumers resolve partition reach from unchanged catalog kinds and retain the inheritance tree
// when that kind or topology is unknown. A placeholder and TRUNCATE CASCADE have TouchAny reach.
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
		if kind == TouchRelation || kind == TouchIdentity || kind == TouchPart {
			reach = TouchInheritance
		}
		onReach(kind, reach, names...)
	}
	switch s := st.(type) {
	case CreateTable:
		on(TouchIdentity, s.Table, s.PartitionOf)
		on(TouchIdentity, s.Inherits...)
	case NoTable:
		switch s.DropKind {
		case DropTable, DropView, DropMaterializedView, DropForeignTable, DropSequence:
			on(TouchIdentity, s.Dropped...)
		case DropType:
			on(TouchType, s.Dropped...)
		case DropFunction, DropProcedure, DropRoutine:
			on(TouchFunction, s.Dropped...)
		}
	case RenameRelation:
		on(TouchIdentity, s.Relation, s.To)
	case RenameColumn:
		on(TouchPart, s.Table)
	case DropConstraint:
		on(TouchRelation, s.Table)
	case TableStatement:
		if s.Detached != (RelationName{}) {
			on(TouchIdentity, s.Table, s.Detached)
			break
		}
		if s.Kind == TableRename || s.Index != (RelationName{}) || s.DropsColumn {
			on(TouchRelation, s.Table)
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
		on(TouchIdentity, s.Table, s.Partition)
	case IndexBuildStatement:
		reach := TouchPartitions
		if s.Only {
			reach = TouchOwn
		}
		onReach(TouchRelation, reach, s.Table)
		onReach(TouchRelation, TouchOwn, s.Index)
	case UnclassifiedAlter:
		on(TouchIdentity, s.Table, s.Inherits)
	case IndexDropStatement:
		onReach(TouchRelation, TouchPartitions, s.Indexes...)
	case ReindexIndex:
		onReach(TouchRelation, TouchPartitions, s.Index)
	case AlterIndexOther:
		onReach(TouchRelation, TouchPartitions, s.Index)
	case CreateFunction:
		on(TouchFunction, s.Name)
	case AlterFunction:
		on(TouchFunction, s.Function)
	case RenameFunction:
		on(TouchFunction, s.Function, s.To)
	}
	return touches
}
