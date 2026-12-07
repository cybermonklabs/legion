package main

import (
	"fmt"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func viewObject(kind pg.ObjectType) bool {
	return kind == pg.ObjectType_OBJECT_VIEW || kind == pg.ObjectType_OBJECT_MATVIEW
}

// registryKind is the kind under which the records and owner files name an object of kind, and
// under which a migration remembers the objects it creates.
func registryKind(kind pg.ObjectType) pg.ObjectType {
	switch {
	case kind == pg.ObjectType_OBJECT_FOREIGN_TABLE:
		return pg.ObjectType_OBJECT_TABLE
	case viewObject(kind):
		return pg.ObjectType_OBJECT_VIEW
	case typeObject(kind):
		return pg.ObjectType_OBJECT_TYPE
	case functionObject(kind):
		return pg.ObjectType_OBJECT_FUNCTION
	default:
		return kind
	}
}

// declaredOwner returns the owner that set names for an object of kind: the table record's owner, or
// the owner file that lists the view, the free sequence, the type or domain, or the function. The
// records and owner files name objects of public only.
func declaredOwner(set *tables.Set, kind pg.ObjectType, name relation) string {
	if set == nil || name.catalog != "" || name.schema != "public" {
		return ""
	}
	switch registryKind(kind) {
	case pg.ObjectType_OBJECT_TABLE:
		return set.Records[name.name].Owner
	case pg.ObjectType_OBJECT_VIEW:
		return set.ViewOwners[name.name]
	case sequenceObject:
		return set.SequenceOwners[name.name]
	case pg.ObjectType_OBJECT_TYPE:
		return set.TypeOwners[name.name]
	case pg.ObjectType_OBJECT_FUNCTION:
		return set.FunctionOwners[name.name]
	default:
		return ""
	}
}

// declared returns the owner that the head names for an object of kind, else the one that the base
// names, for an object that the pull request drops. The head wins where the two name different
// owners: a change of owner is a change of a record or an owner file, which the reviewer reads.
func (w *ownership) declared(kind pg.ObjectType, name relation) string {
	if owner := declaredOwner(w.headSet, kind, name); owner != "" {
		return owner
	}
	return declaredOwner(w.baseSet, kind, name)
}

// ownerOf returns the owner of the type or domain, or the function, of kind named name: the
// migration's owner for one that this migration created and has not dropped since, else the declared
// owner.
func (w *ownership) ownerOf(kind pg.ObjectType, name relation) string {
	created := w.created[tableObjectName{registryKind(kind), name}]
	if registryKind(kind) == pg.ObjectType_OBJECT_FUNCTION {
		created = len(w.createdFunctions[name]) != 0
	}
	if created {
		return w.owner
	}
	return w.declared(kind, name)
}

// creatorOf returns the owner of an object of kind that a statement creates or names as the new
// name of a move: the owner of the name, or the migration's owner where no one holds it.
func (w *ownership) creatorOf(kind pg.ObjectType, name relation) string {
	owner := w.ownerOf(kind, name)
	// A catalog-qualified name can be another name of an existing object, so it names no new one.
	if owner == "" && name.catalog == "" && name.name != "" {
		owner = w.owner
	}
	return owner
}

// remember records that this migration created an object of kind named name, or gave one that name.
// A function is remembered with rememberFunction.
func (w *ownership) remember(kind pg.ObjectType, name relation) {
	if w.created == nil {
		w.created = make(map[tableObjectName]bool)
	}
	w.created[tableObjectName{registryKind(kind), name}] = true
}

// forget records that this migration dropped the object of kind named name, or took the name from it.
// A function is forgotten with forgetFunction.
func (w *ownership) forget(kind pg.ObjectType, name relation) {
	delete(w.created, tableObjectName{registryKind(kind), name})
}

// rememberFunction records that this migration created or replaced the overload of the function name
// whose input argument types are signature, or gave that overload the name.
func (w *ownership) rememberFunction(name relation, signature string) {
	if w.createdFunctions == nil {
		w.createdFunctions = make(map[relation]map[string]bool)
	}
	if w.createdFunctions[name] == nil {
		w.createdFunctions[name] = make(map[string]bool)
	}
	w.createdFunctions[name][signature] = true
}

// forgetFunction records that this migration dropped the overload of the function name whose input
// argument types are signature, or took the name from it; anySignature forgets every overload. The
// other overloads stay the migration owner's.
func (w *ownership) forgetFunction(name relation, signature string) {
	if signature == anySignature {
		delete(w.createdFunctions, name)
		return
	}
	delete(w.createdFunctions[name], signature)
	if len(w.createdFunctions[name]) == 0 {
		delete(w.createdFunctions, name)
	}
}

func (w *writeReader) checkListed(action string, kind pg.ObjectType, name relation, owner string) error {
	return listedDiagnostic(w.checkOwner(action, objectKind(kind), name, owner), kind)
}

func listedDiagnostic(err error, kind pg.ObjectType) error {
	if err != nil && kind == sequenceObject {
		return fmt.Errorf("%w (sequence has no OWNED BY column)", err)
	}
	return err
}

// changeListed checks a change to a type or domain, or a function, which the statement creates when
// create is set. An object of a name that neither the head nor the base lists, and that this
// migration did not create, is refused, unless the statement creates it: it is then the migration
// owner's until the migration drops it.
func (w *writeReader) changeListed(action string, kind pg.ObjectType, name relation, create bool) error {
	owner := w.ownerOf(kind, name)
	if create {
		owner = w.creatorOf(kind, name)
	}
	if err := w.checkListed(action, kind, name, owner); err != nil {
		return err
	}
	if create {
		w.remember(kind, name)
	}
	return nil
}

// moveListed checks a rename or a schema change of a type or domain: the migration's owner must own
// its old name and its new name.
func (w *writeReader) moveListed(action string, kind pg.ObjectType, from, to relation) error {
	if err := w.changeListed(action, kind, from, false); err != nil {
		return err
	}
	return w.finishListedMove(action, kind, from, to)
}

// finishListedMove checks the new name of a move whose old name the migration's owner owns. A
// relation takes its new name as createRelation says. A new name of a type or domain that no list
// names is the migration owner's.
func (w *writeReader) finishListedMove(action string, kind pg.ObjectType, from, to relation) error {
	w.forget(kind, from)
	if !typeObject(kind) {
		_, err := w.createRelation(action, kind, to, createNew)
		return err
	}
	if err := w.checkListed(action, kind, to, w.creatorOf(kind, to)); err != nil {
		return err
	}
	w.remember(kind, to)
	return nil
}

// moveFunction checks a rename or a schema change of the overload of the function from whose input
// argument types are signature: the migration's owner must own its old name and its new name.
func (w *writeReader) moveFunction(action string, from, to relation, signature string) error {
	const kind = pg.ObjectType_OBJECT_FUNCTION
	if err := w.changeListed(action, kind, from, false); err != nil {
		return err
	}
	if err := w.checkListed(action, kind, to, w.creatorOf(kind, to)); err != nil {
		return err
	}
	w.forgetFunction(from, signature)
	w.rememberFunction(to, signature)
	return nil
}

func (w *writeReader) createView(n *pg.ViewStmt) error {
	name := relationOf(n.View)
	mode := createNew
	if n.Replace {
		mode = createOrReplace
	}
	_, err := w.createRelation(createAction(n.Replace), pg.ObjectType_OBJECT_VIEW, name, mode)
	// Only a view's owner rewrites the view: a refusal that names no owner, as for a catalog-qualified
	// name or a view that the base and head histories give two owners, has no owner to ask.
	if err != nil && n.Replace {
		if held := w.relationAt(name); held.owner != "" && viewObject(held.kind) {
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
	_, err := w.createRelation("create", kind, relationOf(n.Into.GetRel()), ifNotExistsMode(n.IfNotExists))
	return err
}

// createInto checks the table that SELECT INTO creates.
func (w *writeReader) createInto(n *pg.IntoClause) error {
	_, err := w.createRelation("create", pg.ObjectType_OBJECT_TABLE, relationOf(n.Rel), createNew)
	return err
}

func sequenceColumnChange(err error) error {
	if err != nil {
		return fmt.Errorf("%w (OWNED BY column)", err)
	}
	return nil
}
