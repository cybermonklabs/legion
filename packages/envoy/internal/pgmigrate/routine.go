package pgmigrate

import (
	"strconv"
	"strings"
)

type routineContext struct {
	qualifier string
	bindings  string
	trigger   bool
}

func (f CreateFunction) routineContext() routineContext {
	if f.Language != "plpgsql" {
		return routineContext{}
	}
	return routineContext{qualifier: f.Name.Name, bindings: f.parameters, trigger: f.trigger}
}

func appendBinding(out *strings.Builder, name string, datum plDatum) {
	fact := byte(datum.kind)
	if datum.integer {
		fact |= 8
	}
	out.WriteByte(fact)
	out.WriteString(name)
	out.WriteByte(0)
}

func (c routineContext) scope() plScope {
	scope := plScope{label: c.qualifier, names: map[string]plDatum{}}
	if c.trigger {
		scope.names["new"] = plDatum{kind: plRecord}
		scope.names["old"] = plDatum{kind: plRecord}
	}
	for remaining, ordinal := c.bindings, 1; remaining != ""; ordinal++ {
		fact := remaining[0]
		name, rest, complete := strings.Cut(remaining[1:], "\x00")
		if !complete {
			break
		}
		datum := plDatum{kind: plDatumKind(fact & 7), integer: fact&8 != 0}
		scope.names["$"+strconv.Itoa(ordinal)] = datum
		if name != "" {
			scope.names[name] = datum
		}
		remaining = rest
	}
	return scope
}

func (r *statementReader) routineBody(f CreateFunction) error {
	switch {
	case f.Language != "plpgsql" && f.Language != "sql":
		r.statements = append(r.statements, DynamicSQL{why: dynamicLanguage})
	case backslashBeforeQuote(f.Body):
		r.statements = append(r.statements, DynamicSQL{why: dynamicBackslash})
	case f.Language == "plpgsql":
		_, err := r.readPlpgsqlContext(f.Body, f.routineContext())
		return err
	default:
		return r.readSQL(f.Body)
	}
	return nil
}
