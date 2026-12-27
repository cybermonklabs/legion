package pgmigrate

import (
	"cmp"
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

var triggerScalars = []string{"tg_name", "tg_when", "tg_level", "tg_op", "tg_relid", "tg_relname", "tg_table_name",
	"tg_table_schema", "tg_nargs", "tg_argv"}

func (c routineContext) scope() plScope {
	scope := plScope{label: c.qualifier, names: map[string]plDatum{}}
	for remaining, ordinal := c.bindings, 1; remaining != ""; ordinal++ {
		name, rest, complete := strings.Cut(remaining[1:], "\x00")
		if !complete {
			break
		}
		datum := boundDatum(remaining[0])
		scope.names["$"+strconv.Itoa(ordinal)] = datum
		if name != "" {
			scope.names[name] = datum
		}
		remaining = rest
	}
	if c.trigger {
		scope.names["new"] = plDatum{kind: plRecord}
		scope.names["old"] = plDatum{kind: plRecord}
		for _, name := range triggerScalars {
			scope.names[name] = plDatum{kind: plScalar}
		}
	}
	scope.names["found"] = plDatum{kind: plScalar}
	return scope
}

const (
	bindingUnknown = 'u'
	bindingScalar  = 's'
	bindingInteger = 'i'
	bindingRecord  = 'r'
)

func routineBindings(parameters []routineParameter) string {
	var b strings.Builder
	for _, p := range parameters {
		fact := byte(bindingUnknown)
		switch datum := p.datum(); {
		case datum.kind == plRecord:
			fact = bindingRecord
		case datum.integer:
			fact = bindingInteger
		case datum.kind == plScalar:
			fact = bindingScalar
		}
		b.WriteByte(fact)
		b.WriteString(p.name)
		b.WriteByte(0)
	}
	return b.String()
}

func boundDatum(fact byte) plDatum {
	switch fact {
	case bindingRecord:
		return plDatum{kind: plRecord}
	case bindingInteger:
		return plDatum{kind: plScalar, integer: true}
	case bindingScalar:
		return plDatum{kind: plScalar}
	}
	return plDatum{kind: plUnknown}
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

func (s *stmt) languageAt(i int) string {
	if i >= len(s.toks) {
		return ""
	}
	switch s.toks[i].kind {
	case sqlWord, sqlQuotedIdentifier:
		return strings.ToLower(s.single(i))
	}
	value, _ := literalValue(s.sql, s.toks[i])
	return strings.ToLower(value)
}

type routineHeader struct {
	name                 nameRef
	closeArgs, body, end int
	bodyEnd              int
	language             string
	unreadLanguage       bool
	trigger              bool
	refusal              anySize
	parsedBody, returned bool
}

func (s *stmt) functionHeader(i int) (routineHeader, bool) {
	h := routineHeader{body: -1, end: len(s.toks)}
	for j := i; j < len(s.toks); j++ {
		if s.punct(j, ";") {
			h.end = j
			break
		}
	}
	header := s.bounded(h.end)
	h.name = header.name(i)
	if !h.name.ok || !header.punct(h.name.to, "(") {
		return h, false
	}
	end, _, complete := header.expressionScope(h.name.to, h.end)
	if !complete {
		return h, false
	}
	h.closeArgs = end - 1
	for j := end; j < h.end; {
		next := j
		switch {
		case header.is(j, "returns", "table") && header.punct(j+2, "("):
			next, _, complete = header.expressionScope(j+2, h.end)
			if !complete {
				return h, false
			}
		case header.is(j, "returns") && !header.is(j+1, "null"):
			next = j + 1
			if header.is(next, "setof") {
				next++
			}
			var result pgType
			if result, next, complete = header.typeAt(next); !complete {
				return h, false
			}
			h.trigger = !header.is(j+1, "setof") && len(result.parts) > 0 && len(result.parts) <= 2 &&
				result.name() == "trigger" && (result.schema() == "" || result.schema() == "pg_catalog") &&
				!result.pct && result.dimensions == 0 && len(result.mods) == 0
		case header.is(j, "language"):
			if j+1 >= h.end {
				return h, false
			}
			next = j + 2
			if isStringLiteral(header.toks[j+1].kind) {
				if next, complete = header.stringLiteralEnd(j + 1); !complete {
					return h, false
				}
				value, decoded := literalValue(header.sql, header.toks[j+1])
				h.language = strings.ToLower(value)
				h.unreadLanguage = !decoded
			} else {
				h.language = header.languageAt(j + 1)
			}
		case header.is(j, "as") && h.body < 0:
			h.body = j + 1
			if next, complete = header.stringLiteralEnd(h.body); !complete {
				return h, false
			}
			if header.punct(next, ",") {
				if next, complete = header.stringLiteralEnd(next + 1); !complete {
					return h, false
				}
			}
		case header.is(j, "begin", "atomic") && h.body < 0:
			end, complete = s.boundedScope(j+2, len(s.toks), "end", true)
			if !complete || end < len(s.toks) && !s.punct(end, ";") {
				return h, false
			}
			h.body, h.bodyEnd, h.end, h.parsedBody = j+2, end-1, end, true
			return h, true
		case header.is(j, "return") && h.body < 0:
			if j+1 >= h.end {
				return h, false
			}
			h.body, h.bodyEnd, h.parsedBody, h.returned = j+1, h.end, true, true
			return h, true
		case header.is(j, "set"), header.is(j, "reset"):
			option := header.setReset(j, true)
			if next, complete = option.end, option.complete; !complete {
				return h, false
			}
			if !option.all {
				h.refusal = cmp.Or(h.refusal, functionSettingRefusal(option.setting))
			}
		case header.is(j, "transform"):
			next = j + 1
			for {
				if !header.is(next, "for", "type") {
					return h, false
				}
				if _, next, complete = header.typeAt(next + 2); !complete {
					return h, false
				}
				if !header.punct(next, ",") {
					break
				}
				next++
			}
		case header.is(j, "support"):
			name := header.name(j + 1)
			if !name.ok {
				return h, false
			}
			next = name.to
		case header.is(j, "external"), header.is(j, "security"):
			next = j + 1
			if header.is(j, "external") {
				if !header.is(next, "security") {
					return h, false
				}
				next++
			}
			if !header.is(next, "definer") && !header.is(next, "invoker") {
				return h, false
			}
			next++
		case header.is(j, "parallel"):
			if !header.is(j+1, "safe") && !header.is(j+1, "unsafe") && !header.is(j+1, "restricted") {
				return h, false
			}
			next = j + 2
		case header.is(j, "cost"), header.is(j, "rows"):
			next = j + 1
			if header.punct(next, "+") || header.punct(next, "-") {
				next++
			}
			if next >= h.end || header.toks[next].kind != sqlNumber {
				return h, false
			}
			next++
		case header.is(j, "called", "on", "null", "input"), header.is(j, "returns", "null", "on", "null", "input"):
			next = j + 4
			if header.is(j, "returns") {
				next++
			}
		case header.is(j, "not", "leakproof"):
			next = j + 2
		case header.is(j, "immutable"), header.is(j, "stable"), header.is(j, "volatile"), header.is(j, "strict"),
			header.is(j, "leakproof"), header.is(j, "window"):
			next = j + 1
		case header.is(j, "with") && header.punct(j+1, "("):
			next, _, complete = header.expressionScope(j+1, h.end)
			if !complete {
				return h, false
			}
		default:
			return h, false
		}
		if next <= j || next > h.end {
			return h, false
		}
		j = next
	}
	return h, h.body >= 0 || h.language != ""
}

type parameterMode uint8

const (
	parameterIn parameterMode = iota
	parameterOut
	parameterInOut
	parameterVariadic
	parameterTable
)

type routineParameter struct {
	mode    parameterMode
	name    string
	typ     pgType
	integer bool
}

func (p routineParameter) input() bool { return p.mode != parameterOut && p.mode != parameterTable }

func (p routineParameter) datum() plDatum {
	return plDatum{kind: plTypeKind(p.typ), integer: p.integer}
}

func (s *stmt) routineParameters(h routineHeader) ([]routineParameter, bool) {
	parameters, ok := s.parameterList(h.name.to+1, h.closeArgs)
	if !ok {
		return nil, false
	}
	if open := h.closeArgs + 3; s.is(h.closeArgs+1, "returns", "table") && s.punct(open, "(") {
		end := s.closing(open)
		items := s.items(open+1, end)
		if len(items) == 0 || s.punct(end-1, ",") {
			return nil, false
		}
		for _, item := range items {
			column, ok := s.tableColumn(item.from, item.to)
			if !ok {
				return nil, false
			}
			parameters = append(parameters, column)
		}
	}
	return parameters, true
}

func (s *stmt) parameterList(from, to int) ([]routineParameter, bool) {
	if from == to {
		return nil, true
	}
	if s.punct(to-1, ",") {
		return nil, false
	}
	var parameters []routineParameter
	for _, item := range s.items(from, to) {
		p, ok := s.routineParameter(item.from, item.to)
		if !ok {
			return nil, false
		}
		parameters = append(parameters, p)
	}
	return parameters, true
}

func (s *stmt) modeAt(i, end int) (parameterMode, int, bool) {
	if s.is(i, "in", "out") && i+2 < end {
		return parameterInOut, i + 2, true
	}
	var mode parameterMode
	switch s.word(i) {
	case "in":
		mode = parameterIn
	case "out":
		mode = parameterOut
	case "inout":
		mode = parameterInOut
	case "variadic":
		mode = parameterVariadic
	default:
		return parameterIn, i, false
	}
	if i+1 < end {
		return mode, i + 1, true
	}
	return parameterIn, i, false
}

func (s *stmt) routineParameter(from, to int) (routineParameter, bool) {
	p := routineParameter{mode: parameterIn}
	end := to
	for i := from; i < to; i++ {
		if s.punct(i, "(") || s.punct(i, "[") {
			i = s.closing(i)
			continue
		}
		if s.is(i, "default") || s.punct(i, "=") {
			if i+1 == to {
				return p, false
			}
			end = i
			break
		}
	}
	i := from
	mode, next, moded := s.modeAt(i, end)
	if moded {
		p.mode, i = mode, next
	}
	if s.is(i, "setof") {
		return p, false
	}
	bounded := s.bounded(end)
	typ, next, ok := bounded.typeAt(i)
	if !ok || next != end {
		if i >= end || !isNamePart(s.toks[i].kind) || reservedName(s.sql, s.toks, i) {
			return p, false
		}
		p.name = s.single(i)
		i++
		if s.is(i, "setof") {
			return p, false
		}
		if mode, next, ok := s.modeAt(i, end); ok {
			if moded {
				return p, false
			}
			p.mode, i = mode, next
		}
		typ, next, ok = bounded.typeAt(i)
	}
	if !ok || next != end || i >= end {
		return p, false
	}
	p.typ = typ
	p.integer = integerKeyword(s.sql, s.toks[i:end])
	return p, true
}

func (s *stmt) tableColumn(from, to int) (routineParameter, bool) {
	if from+1 >= to || !isNamePart(s.toks[from].kind) || reservedName(s.sql, s.toks, from) || s.is(from+1, "setof") {
		return routineParameter{}, false
	}
	typ, next, ok := s.bounded(to).typeAt(from + 1)
	if !ok || next != to {
		return routineParameter{}, false
	}
	return routineParameter{mode: parameterTable, name: s.single(from), typ: typ, integer: integerKeyword(s.sql, s.toks[from+1:to])}, true
}

func argumentIdentity(parameters []routineParameter) (args string, copiesType, underscoreArg bool) {
	var types []string
	for _, p := range parameters {
		if !p.input() {
			continue
		}
		types = append(types, p.typ.identity())
		copiesType = copiesType || p.typ.pct
		underscoreArg = underscoreArg || len(p.typ.parts) > 0 && strings.HasPrefix(p.typ.name(), "_")
	}
	return strings.Join(types, ", "), copiesType, underscoreArg
}
