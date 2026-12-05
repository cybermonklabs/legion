package main

import (
	"fmt"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func viewObject(kind pg.ObjectType) bool {
	return kind == pg.ObjectType_OBJECT_VIEW || kind == pg.ObjectType_OBJECT_MATVIEW
}

func registryKind(kind pg.ObjectType) pg.ObjectType {
	switch {
	case viewObject(kind):
		return pg.ObjectType_OBJECT_VIEW
	case typeObject(kind):
		return pg.ObjectType_OBJECT_TYPE
	default:
		return kind
	}
}

func declaredOwner(set *tables.Set, kind pg.ObjectType, name relation) string {
	if set == nil || name.catalog != "" || name.schema != "public" {
		return ""
	}
	switch registryKind(kind) {
	case pg.ObjectType_OBJECT_VIEW:
		return set.ViewOwners[name.name]
	case sequenceObject:
		return set.SequenceOwners[name.name]
	case pg.ObjectType_OBJECT_TYPE:
		return set.TypeOwners[name.name]
	default:
		return ""
	}
}

func (w *ownership) listedOwners(kind pg.ObjectType, name relation) (base, head string) {
	return declaredOwner(w.baseSet, kind, name), declaredOwner(w.headSet, kind, name)
}

// listedOwner returns the owner that the base and head owner lists name for a view, free sequence,
// type or domain, or the migration's owner for an object of no list that this migration created.
// A single declaration can register a previously unlisted object or survive a removal from the
// head. Two declarations must agree, not transfer ownership: the error names both.
func (w *ownership) listedOwner(kind pg.ObjectType, name relation) (string, error) {
	return w.listedOwnerOf(kind, name, name)
}

// listedOwnerOf is listedOwner for an object that the owner lists name listed and this migration
// names local: a history that moves a view out of public keeps the public name the lists know.
func (w *ownership) listedOwnerOf(kind pg.ObjectType, listed, local relation) (string, error) {
	base, head := w.listedOwners(kind, listed)
	switch {
	case base != "" && head != "" && base != head:
		return "", fmt.Errorf("base names %q, head names %q", base, head)
	case base != "":
		return base, nil
	case head != "":
		return head, nil
	case w.localObjects[tableObjectName{registryKind(kind), local}]:
		return w.owner, nil
	}
	return "", nil
}

// viewKind returns OBJECT_VIEW or OBJECT_MATVIEW if the history holds a view of that name.
func (h *objectHistory) viewKind(name relation) pg.ObjectType {
	if h == nil {
		return pg.ObjectType_OBJECT_TYPE_UNDEFINED
	}
	return h.tables[h.names[name]].view
}

// sequenceFree reports whether the base and the head history each hold the sequence free of an
// OWNED BY column. A history holds it free when it binds it to no column, or when an owner list
// names it, or this migration made it free, and the history binds it to no live column: an added
// file's sequences are in no history.
func (w *ownership) sequenceFree(name relation) (base, head bool) {
	before, after := w.listedOwners(sequenceObject, name)
	listed := before != "" || after != "" || w.localObjects[tableObjectName{sequenceObject, name}]
	return w.history.base.freeSequence(name, listed), w.history.head.freeSequence(name, listed)
}

func (h *objectHistory) freeSequence(name relation, listed bool) bool {
	if h == nil {
		return false
	}
	binding := h.objects[tableObjectName{sequenceObject, name}]
	return binding.free || listed && !(binding.live && binding.table != 0)
}

func (w *ownership) isFreeSequence(name relation) bool {
	base, head := w.sequenceFree(name)
	return base && head
}

func (h *objectHistory) hasListedObject(kind pg.ObjectType, name relation) bool {
	if h == nil {
		return false
	}
	switch registryKind(kind) {
	case pg.ObjectType_OBJECT_VIEW:
		return h.viewKind(name) != 0
	case pg.ObjectType_OBJECT_TYPE:
		return h.types[name]
	case sequenceObject:
		binding := h.objects[tableObjectName{sequenceObject, name}]
		return binding.live && binding.free
	}
	return false
}

func (w migrationJudge) checkListed(action string, kind pg.ObjectType, name relation, unlistedOK bool) error {
	owner, conflict := w.listedOwner(kind, name)
	if owner == "" && conflict == nil && unlistedOK {
		owner = w.owner
	}
	return listedDiagnostic(withConflict(w.checkOwner(action, objectKind(kind), name, owner), conflict), kind)
}

// withConflict adds to a refusal the two owners that the base and head lists name.
func withConflict(err, conflict error) error {
	if err != nil && conflict != nil {
		return fmt.Errorf("%w: %v", err, conflict)
	}
	return err
}

func listedDiagnostic(err error, kind pg.ObjectType) error {
	if err != nil && kind == sequenceObject {
		return fmt.Errorf("%w (sequence has no OWNED BY column)", err)
	}
	return err
}

func (w *writeReader) changeListed(action string, kind pg.ObjectType, name relation, create bool) error {
	// A catalog-qualified name can be another name of an existing object, so it names no new one.
	newObject := create && name.catalog == "" &&
		!w.history.base.hasListedObject(kind, name) && !w.history.head.hasListedObject(kind, name)
	if err := w.checkListed(action, kind, name, newObject); err != nil {
		return err
	}
	if create && name.name != "" {
		w.rememberListed(kind, name)
	}
	return nil
}

func (w *writeReader) rememberListed(kind pg.ObjectType, name relation) {
	if w.localObjects == nil {
		w.localObjects = make(map[tableObjectName]bool)
	}
	w.localObjects[tableObjectName{registryKind(kind), name}] = true
}

func (w *writeReader) moveListed(action string, kind pg.ObjectType, from, to relation) error {
	if err := w.changeListed(action, kind, from, false); err != nil {
		return err
	}
	return w.finishListedMove(action, kind, from, to)
}

// Check the destination declaration before using the source's owner under the new name.
func (w *writeReader) finishListedMove(action string, kind pg.ObjectType, from, to relation) error {
	if err := w.checkListed(action, kind, to, true); err != nil {
		return err
	}
	delete(w.localObjects, tableObjectName{registryKind(kind), from})
	w.rememberListed(kind, to)
	return nil
}

func (w *writeReader) createView(n *pg.ViewStmt) error {
	err := w.changeListed(createAction(n.Replace), pg.ObjectType_OBJECT_VIEW, relationOf(n.View), true)
	if err != nil && n.Replace {
		return fmt.Errorf("%w; the view's owner rewrites it in that migration", err)
	}
	return err
}

// The walk skips the statement's IntoClause, whose name this rule checks.
func (w *writeReader) createTableAs(n *pg.CreateTableAsStmt) error {
	name := relationOf(n.Into.GetRel())
	if n.Objtype == pg.ObjectType_OBJECT_MATVIEW {
		return w.changeListed("create", n.Objtype, name, true)
	}
	return w.check(name, w.headSet.Records, true)
}

// createInto checks the table that SELECT INTO creates.
func (w *writeReader) createInto(n *pg.IntoClause) error {
	return w.check(relationOf(n.Rel), w.headSet.Records, true)
}

func sequenceColumnChange(err error) error {
	if err != nil {
		return fmt.Errorf("%w (OWNED BY column)", err)
	}
	return nil
}
