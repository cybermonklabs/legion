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

func listedKindName(kind pg.ObjectType) string {
	if kind == pg.ObjectType_OBJECT_VIEW {
		return "view"
	}
	if typeObject(kind) {
		return typeName(kind)
	}
	return objectKind(kind)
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

// A single declaration can register a previously unlisted object or survive a
// removal from the head. Two declarations must agree, not transfer ownership.
func (w *ownership) listedOwners(kind pg.ObjectType, name relation) (base, head string) {
	return declaredOwner(w.baseSet, kind, name), declaredOwner(w.headSet, kind, name)
}

func (w *ownership) isView(name relation) bool {
	if w.localObjects[tableObjectName{pg.ObjectType_OBJECT_VIEW, name}] {
		return true
	}
	base, head := w.listedOwners(pg.ObjectType_OBJECT_VIEW, name)
	return base != "" || head != "" || w.history.base.hasView(name) || w.history.head.hasView(name)
}

func (h *objectHistory) hasView(name relation) bool {
	return h != nil && h.tables[h.names[name]].view
}

func (w *ownership) isFreeSequence(name relation) bool {
	key := tableObjectName{sequenceObject, name}
	return w.history.base != nil && w.history.head != nil &&
		w.history.base.objects[key].free && w.history.head.objects[key].free
}

func (h *objectHistory) hasListedObject(kind pg.ObjectType, name relation) bool {
	if h == nil {
		return false
	}
	switch registryKind(kind) {
	case pg.ObjectType_OBJECT_VIEW:
		return h.hasView(name)
	case pg.ObjectType_OBJECT_TYPE:
		return h.types[name]
	case sequenceObject:
		binding := h.objects[tableObjectName{sequenceObject, name}]
		return binding.live && binding.free
	}
	return false
}

func (w migrationJudge) checkListed(action string, kind pg.ObjectType, name relation, unlistedOK bool) error {
	before, after := w.listedOwners(kind, name)
	label := listedKindName(kind)
	if before != "" && after != "" && before != after {
		err := fmt.Errorf("cannot attribute %s %s %q to one owner: base names %q, head names %q", action, label, name, before, after)
		return listedDiagnostic(err, action, kind)
	}
	owner := before
	if owner == "" {
		owner = after
	}
	if owner == "" && (unlistedOK || w.localObjects[tableObjectName{registryKind(kind), name}]) {
		owner = w.owner
	}
	return listedDiagnostic(w.checkOwner(action, label, name, owner), action, kind)
}

func listedDiagnostic(err error, action string, kind pg.ObjectType) error {
	switch {
	case err != nil && kind == sequenceObject:
		return fmt.Errorf("%w (sequence has no OWNED BY column)", err)
	case err != nil && viewObject(kind) && action == "create or replace":
		return fmt.Errorf("%w; the view's owner rewrites it in that migration", err)
	default:
		return err
	}
}

func (w *writeReader) changeListed(action string, kind pg.ObjectType, name relation, create bool) error {
	newObject := create && !w.history.base.hasListedObject(kind, name) && !w.history.head.hasListedObject(kind, name)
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
	action := "create"
	if n.Replace {
		action = "create or replace"
	}
	return w.changeListed(action, pg.ObjectType_OBJECT_VIEW, relationOf(n.View), true)
}

func (w *writeReader) createTableAs(n *pg.CreateTableAsStmt) error {
	name := relationOf(n.Into.GetRel())
	if n.Objtype == pg.ObjectType_OBJECT_MATVIEW {
		return w.changeListed("create", n.Objtype, name, true)
	}
	return w.check(name, w.headSet.Records, true)
}

func (w *writeReader) createInto(n *pg.IntoClause) error {
	name := relationOf(n.Rel)
	if w.isView(name) {
		return nil // The CreateTableAsStmt rule checks a materialized view.
	}
	return w.check(name, w.headSet.Records, true)
}

func sequenceColumnChange(err error) error {
	if err != nil {
		return fmt.Errorf("%w (OWNED BY column)", err)
	}
	return nil
}
