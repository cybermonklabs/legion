package contractsource

import (
	"go/types"
	"strings"

	"golang.org/x/tools/go/ssa"
)

func storedField(store *ssa.Store) (string, string, bool) {
	field, ok := store.Addr.(*ssa.FieldAddr)
	if !ok {
		return "", "", false
	}
	pointer, ok := field.X.Type().Underlying().(*types.Pointer)
	if !ok {
		return "", "", false
	}
	structure, ok := pointer.Elem().Underlying().(*types.Struct)
	if !ok || field.Field >= structure.NumFields() {
		return "", "", false
	}
	pkg, name := typeIdentity(field.X.Type())
	return pkg + "." + name, structure.Field(field.Field).Name(), true
}

func (a *analyzer) queuedState(site *Site, session, batch ssa.Value) {
	for _, store := range a.flow.stores {
		owner, field, known := storedField(store)
		if !known || owner != driverPath+".QueuedQuery" || field != "SQL" {
			continue
		}
		address := store.Addr.(*ssa.FieldAddr)
		query, known := a.flow.identity(address.X, map[ssa.Value]bool{})
		call, called := query.(*ssa.Call)
		if !known || !called {
			site.Unknown = append(site.Unknown, "mutated queued SQL has an unresolved batch")
			continue
		}
		id, supported := driverCallee(call.Common())
		if !supported || id.Package != driverPath || id.Name != "Queue" || len(call.Common().Args) == 0 {
			site.Unknown = append(site.Unknown, "mutated queued SQL has an unresolved batch")
			continue
		}
		queuedBatch, known := a.flow.identity(call.Common().Args[0], map[ssa.Value]bool{})
		if !known {
			site.Unknown = append(site.Unknown, "mutated queued SQL has an unresolved batch")
			continue
		}
		if queuedBatch != batch {
			continue
		}
		texts, known := a.flow.texts(store.Val, map[ssa.Value]bool{})
		for _, queued := range a.executions(call.Common()) {
			if rewritten, handled := a.options(site, queued, store.Val); handled {
				texts, known = rewritten, true
			}
		}
		if !known || len(texts) == 0 {
			site.Unknown = append(site.Unknown, "mutated queued SQL is unresolved")
			continue
		}
		for _, text := range texts {
			if sqlText(text) {
				site.Statements = append(site.Statements, text)
			} else {
				a.addPrepared(site, session, text)
			}
		}
	}
}

func (a *analyzer) transactionSQLState() {
	for _, store := range a.flow.stores {
		owner, field, known := storedField(store)
		if !known || owner != driverPath+".TxOptions" || field != "BeginQuery" && field != "CommitQuery" {
			continue
		}
		texts, known := a.flow.texts(store.Val, map[ssa.Value]bool{})
		if !known || len(texts) == 0 {
			a.manifest.Unknown = append(a.manifest.Unknown, "transaction option SQL is unresolved: "+field)
			continue
		}
		for _, text := range texts {
			if strings.TrimSpace(text) != "" {
				a.manifest.Unknown = append(a.manifest.Unknown, "transaction option SQL requires execution dependency coverage: "+field)
			}
		}
	}
}
