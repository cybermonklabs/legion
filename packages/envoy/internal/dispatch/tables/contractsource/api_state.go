package contractsource

import (
	"go/token"
	"go/types"
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"golang.org/x/tools/go/ssa"

	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
)

func storedField(store *ssa.Store) (string, string, bool) {
	field, ok := store.Addr.(*ssa.FieldAddr)
	if !ok {
		return "", "", false
	}
	return fieldIdentity(field)
}

func fieldIdentity(field *ssa.FieldAddr) (string, string, bool) {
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
		for _, queued := range a.executions(call) {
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
		texts, known := a.optionTexts(store.Val)
		if !known || len(texts) == 0 {
			a.unresolved("transaction option SQL is unresolved: "+field, store, store.Parent())
			continue
		}
		if slices.ContainsFunc(texts, a.readsRelation) {
			a.unresolved("transaction option SQL requires execution dependency coverage: "+field, store, store.Parent())
		}
	}
}

// optionTexts spells out each text of a driver option.
func (a *analyzer) optionTexts(value ssa.Value) ([]string, bool) {
	if texts, known := a.flow.texts(value, map[ssa.Value]bool{}); known {
		return texts, true
	}
	roots, unread := a.textFlow().statements(value)
	var texts []string
	for _, root := range roots {
		composed, unknown := a.text.composition(root)
		spelled, few := composed.texts()
		if len(unknown) != 0 || !few {
			return nil, false
		}
		texts = append(texts, spelled...)
	}
	return texts, len(unread) == 0
}

// readsRelation reports a text that PostgreSQL does not parse, or whose statements name a table.
func (a *analyzer) readsRelation(text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	parsed, err := pgquery.Parse(text)
	if err != nil {
		return true
	}
	return slices.ContainsFunc(parsed.Stmts, func(statement *pg.RawStmt) bool {
		uses, err := sqltree.RelationUses(statement.Stmt.ProtoReflect())
		return err != nil || len(uses) != 0
	})
}

// optionValues lists the arguments of an execution that can hold a driver option. A slice that
// source makes and fills by index holds nil in every other place, which is no option.
func (a *analyzer) optionValues(value ssa.Value, call ssa.CallInstruction) ([]ssa.Value, bool) {
	if values, known := a.flow.elements(value, call); known {
		return values, true
	}
	var values []ssa.Value
	for range 8 {
		if value.Referrers() == nil {
			return nil, false
		}
		for _, reference := range *value.Referrers() {
			switch reference := reference.(type) {
			case *ssa.DebugRef, *ssa.Return:
			case *ssa.IndexAddr:
				for _, element := range *reference.Referrers() {
					switch element := element.(type) {
					case *ssa.DebugRef:
					case *ssa.UnOp:
						if element.Op != token.MUL {
							return nil, false
						}
					case *ssa.Store:
						if element.Addr != reference {
							return nil, false
						}
						values = append(values, element.Val)
					default:
						return nil, false
					}
				}
			case ssa.CallInstruction:
				if reference != call {
					return nil, false
				}
			default:
				return nil, false
			}
		}
		if _, made := value.(*ssa.MakeSlice); made {
			return values, true
		}
		sources, known := a.flow.sources(value)
		if !known || len(sources) != 1 {
			return nil, false
		}
		value = sources[0]
	}
	return nil, false
}
