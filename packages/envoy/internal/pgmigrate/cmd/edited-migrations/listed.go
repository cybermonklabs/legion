package main

import (
	"fmt"
	"iter"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
)

// ownerKind is the kind under which Dispatch's table records and owner files name an object.
type ownerKind string

const (
	ownerTable    ownerKind = "table"
	ownerView     ownerKind = "view"
	ownerSequence ownerKind = "sequence"
	ownerType     ownerKind = "type"
	ownerFunction ownerKind = "function"
)

// ownerObject identifies an object by the owner-registry kind and unqualified name under which a
// table record or owner file names it.
type ownerObject struct {
	kind ownerKind
	name string
}

func viewObject(kind pg.ObjectType) bool {
	return kind == pg.ObjectType_OBJECT_VIEW || kind == pg.ObjectType_OBJECT_MATVIEW
}

// ownerKindOf maps a parsed PostgreSQL object kind to the authoritative owner-registry kind, or ""
// for kinds that neither table records nor owner files name.
func ownerKindOf(kind pg.ObjectType) ownerKind {
	switch {
	case kind == pg.ObjectType_OBJECT_TABLE || kind == pg.ObjectType_OBJECT_FOREIGN_TABLE:
		return ownerTable
	case viewObject(kind):
		return ownerView
	case kind == sequenceObject:
		return ownerSequence
	case typeObject(kind):
		return ownerType
	case functionObject(kind) || kind == pg.ObjectType_OBJECT_AGGREGATE:
		return ownerFunction
	default:
		return ""
	}
}

// ownersMap returns the owner-file map set holds for non-table kind k.
func (k ownerKind) ownersMap(set *tables.Set) map[string]string {
	if set == nil {
		return nil
	}
	switch k {
	case ownerView:
		return set.ViewOwners
	case ownerSequence:
		return set.SequenceOwners
	case ownerType:
		return set.TypeOwners
	case ownerFunction:
		return set.FunctionOwners
	default:
		return nil
	}
}

// lookup returns the owner set declares for name under kind k and whether an entry exists.
func (k ownerKind) lookup(set *tables.Set, name string) (string, bool) {
	if set == nil {
		return "", false
	}
	if k == ownerTable {
		record, ok := set.Records[name]
		return record.Owner, ok
	}
	owner, ok := k.ownersMap(set)[name]
	return owner, ok
}

// owner returns the owner set names for an object of kind k named name, or "".
func (k ownerKind) owner(set *tables.Set, name string) string {
	owner, _ := k.lookup(set, name)
	return owner
}

// entries yields each (name, owner) entry set declares for kind k without cloning its maps.
func (k ownerKind) entries(set *tables.Set) iter.Seq2[string, string] {
	return func(yield func(string, string) bool) {
		if set == nil {
			return
		}
		if k == ownerTable {
			for name, record := range set.Records {
				if !yield(name, record.Owner) {
					return
				}
			}
			return
		}
		for name, owner := range k.ownersMap(set) {
			if !yield(name, owner) {
				return
			}
		}
	}
}

// declared returns the owner that the head names for an object of kind named name, else the one
// that the base names. The head wins where the two name different owners: a change of owner is a
// change of a record or an owner file, which the reviewer reads.
func (w *writeReader) declared(kind pg.ObjectType, name string) string {
	k := ownerKindOf(kind)
	if owner := k.owner(w.headSet, name); owner != "" {
		return owner
	}
	return k.owner(w.baseSet, name)
}

// creatorOf returns the owner of an object of kind that a statement creates, or names as the new
// name of a move, named name: the owner of the object that holds the name, else the owner whose
// record or owner file names it in public, else the file's owner.
func (w *writeReader) creatorOf(kind pg.ObjectType, name relation, held object) string {
	switch {
	case name.catalog != "" || name.name == "":
		// A catalog-qualified name can be another name of an existing object, so it names no new one.
		return ""
	case held.found():
		return held.owner
	}
	if name.schema == "" || name.schema == "public" {
		if owner := w.declared(kind, name.name); owner != "" {
			return owner
		}
	}
	return w.owner
}

// checkListed refuses action on the type or domain, or the function, name unless owner is the file's.
func (w *writeReader) checkListed(action string, kind pg.ObjectType, name relation, owner string) error {
	return w.checkOwner(action, objectKind(kind), name, owner)
}

// listed reads the type or domain, or the function, of kind named name.
func (w *writeReader) listed(kind pg.ObjectType, name relation) (object, error) {
	if name.catalog != "" {
		return object{}, nil
	}
	if functionObject(kind) {
		return w.overloads(name)
	}
	return w.catalog.typ(name)
}

// overloads reads the functions of name, which a statement names without their arguments: their
// owner where they all have one.
func (w *writeReader) overloads(name relation) (object, error) {
	routines, err := w.catalog.functions(sqltree.FunctionName{Schema: name.schema, Name: name.name})
	if err != nil || len(routines) == 0 {
		return object{}, err
	}
	o := routines[0].object
	for _, r := range routines[1:] {
		if r.owner != o.owner {
			o.owner = ""
		}
	}
	return o, nil
}

// changeListed checks a change to a type or domain, or a function, which the statement creates when
// create is set. An object the statement changes has the owner of its mark; one it creates the owner
// creatorOf gives it.
func (w *writeReader) changeListed(action string, kind pg.ObjectType, name relation, create bool) error {
	held, err := w.listed(kind, name)
	if err != nil {
		return err
	}
	owner := held.owner
	if create {
		owner = w.creatorOf(kind, name, held)
	}
	return w.checkListed(action, kind, name, owner)
}

// moveListed checks a rename or a schema change of a type or domain: the file's owner must own it
// and the owner of its new name.
func (w *writeReader) moveListed(action string, kind pg.ObjectType, from, to relation) error {
	if err := w.changeListed(action, kind, from, false); err != nil {
		return err
	}
	held, err := w.listed(kind, to)
	if err != nil {
		return err
	}
	return w.checkListed(action, kind, to, w.creatorOf(kind, to, held))
}

// moveFunction checks a rename or a schema change of the overload of the function from whose input
// argument types are args: the file's owner must own it and the owner of its new name.
func (w *writeReader) moveFunction(action string, from, to relation, args *[]string) error {
	const kind = pg.ObjectType_OBJECT_FUNCTION
	moved, err := w.function(from, args)
	if err != nil {
		return err
	}
	if err := w.checkListed(action, kind, from, moved.owner); err != nil {
		return err
	}
	held, err := w.function(to, args)
	if err != nil {
		return err
	}
	return w.checkListed(action, kind, to, w.creatorOf(kind, to, held))
}

// function reads the function name whose input argument types are args, or, for nil args, every
// overload of name.
func (w *writeReader) function(name relation, args *[]string) (object, error) {
	if name.catalog != "" {
		return object{}, nil
	}
	if args == nil {
		return w.overloads(name)
	}
	return w.catalog.function(name, *args)
}

func (w *writeReader) functionChange(action string, target *pg.ObjectWithArgs) error {
	name := qualifiedName(target.GetObjname())
	o, err := w.function(name, argumentTypes(target))
	if err != nil {
		return err
	}
	return w.checkListed(action, pg.ObjectType_OBJECT_FUNCTION, name, o.owner)
}

func (w *writeReader) createFunction(n *pg.CreateFunctionStmt) error {
	const kind = pg.ObjectType_OBJECT_FUNCTION
	name := qualifiedName(n.Funcname)
	args := createArguments(n)
	held, err := w.function(name, &args)
	if err != nil {
		return err
	}
	return w.checkListed(createAction(n.Replace), kind, name, w.creatorOf(kind, name, held))
}

func (w *writeReader) createView(n *pg.ViewStmt) error {
	name := relationOf(n.View)
	mode := createNew
	if n.Replace {
		mode = createOrReplace
	}
	_, err := w.createRelation(createAction(n.Replace), pg.ObjectType_OBJECT_VIEW, name, mode, temporary(n.View))
	// Only a view's owner rewrites the view: a refusal that names no owner, as for a catalog-qualified
	// name, has no owner to ask.
	if err != nil && n.Replace && name.catalog == "" {
		if held, readErr := w.catalog.relation(name, pg.ObjectType_OBJECT_VIEW); readErr == nil && held.owner != "" && held.owner != unowned && viewObject(held.kind) {
			return fmt.Errorf("%w; the view's owner rewrites it in that migration", err)
		}
	}
	return err
}

// The walk skips the statement's IntoClause, whose name this rule checks.
func (w *writeReader) createTableAs(n *pg.CreateTableAsStmt) error {
	kind := pg.ObjectType_OBJECT_TABLE
	if n.Objtype == pg.ObjectType_OBJECT_MATVIEW {
		kind = n.Objtype
	}
	rel := n.Into.GetRel()
	_, err := w.createRelation("create", kind, relationOf(rel), ifNotExistsMode(n.IfNotExists), temporary(rel))
	return err
}

// createInto checks the table that SELECT INTO creates.
func (w *writeReader) createInto(n *pg.IntoClause) error {
	_, err := w.createRelation("create", pg.ObjectType_OBJECT_TABLE, relationOf(n.Rel), createNew, temporary(n.Rel))
	return err
}
