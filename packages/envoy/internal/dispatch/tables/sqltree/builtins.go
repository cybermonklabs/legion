package sqltree

import (
	_ "embed"
	"fmt"
	"strings"
	"sync"

	pg "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
)

const BuiltinHeader = "# Generated from packages/envoy: go run ./internal/dispatch/tables/cmd/tables -builtins internal/dispatch/tables/sqltree/builtins.txt -migrate -dsn <database-url>\n"

type Volatility string

const (
	Immutable Volatility = "i"
	Stable    Volatility = "s"
	Volatile  Volatility = "v"
)

func (v Volatility) rank() int {
	switch v {
	case Immutable:
		return 1
	case Stable:
		return 2
	case Volatile:
		return 3
	}
	return 0
}

// BuiltinFunction is one catalog row for all overloads of a qualified name.
type BuiltinFunction struct {
	Schema     string
	Name       string
	Volatility Volatility
}

func (fn BuiltinFunction) NameKey() FunctionName {
	return FunctionName{Schema: fn.Schema, Name: fn.Name}
}

// FormatBuiltinFunctions writes the inventory, keeping reasons only on volatile rows.
func FormatBuiltinFunctions(functions []BuiltinFunction, reasons map[FunctionName]string) string {
	var out strings.Builder
	out.WriteString(BuiltinHeader)
	for _, fn := range functions {
		key := fn.NameKey()
		out.WriteString(key.Schema)
		out.WriteByte('\t')
		out.WriteString(key.Name)
		out.WriteByte('\t')
		out.WriteString(string(fn.Volatility))
		if fn.Volatility == Volatile {
			if reason := reasons[key]; reason != "" {
				out.WriteByte('\t')
				out.WriteString(reason)
			}
		}
		out.WriteByte('\n')
	}
	return out.String()
}

// Builtin records the most volatile overload and, for a write-free volatile function, its reason.
type Builtin struct {
	FunctionName
	Volatility Volatility
	Reason     string
}

func ParseBuiltinInventory(text string) ([]Builtin, error) {
	body, ok := strings.CutPrefix(text, BuiltinHeader)
	if !ok {
		return nil, fmt.Errorf("line 1: expected the generated header")
	}
	var entries []Builtin
	var prev FunctionName
	line := 1
	for raw := range strings.Lines(body) {
		line++
		row, newline := strings.CutSuffix(raw, "\n")
		fields := strings.Split(row, "\t")
		if !newline || len(fields) < 3 || len(fields) > 4 || fields[0] == "" || fields[1] == "" || strings.ContainsRune(row, '\r') {
			return nil, fmt.Errorf("line %d: expected tab-separated schema, name, volatility and optional reason followed by a newline", line)
		}
		b := Builtin{FunctionName: FunctionName{Schema: fields[0], Name: fields[1]}, Volatility: Volatility(fields[2])}
		if b.Volatility.rank() == 0 {
			return nil, fmt.Errorf("line %d: invalid volatility %q for %s", line, b.Volatility, b.FunctionName)
		}
		if len(fields) == 4 {
			if b.Volatility != Volatile || strings.TrimSpace(fields[3]) == "" {
				return nil, fmt.Errorf("line %d: only a volatile function may have a non-empty write-free reason: %s", line, b.FunctionName)
			}
			b.Reason = fields[3]
		}
		if b.Schema < prev.Schema || b.Schema == prev.Schema && b.Name <= prev.Name {
			return nil, fmt.Errorf("line %d: %s is not in schema and name order or is duplicated", line, b.FunctionName)
		}
		entries = append(entries, b)
		prev = b.FunctionName
	}
	return entries, nil
}

//go:embed builtins.txt
var builtinText string

var builtins = sync.OnceValue(func() map[FunctionName]Builtin {
	entries, err := ParseBuiltinInventory(builtinText)
	if err != nil {
		panic(err)
	}
	return IndexBuiltins(entries)
})

// IndexBuiltins also indexes unqualified names. Prefer PostgreSQL's implicit
// pg_catalog search; for other schemas keep the most volatile possible match.
func IndexBuiltins(entries []Builtin) map[FunctionName]Builtin {
	m := make(map[FunctionName]Builtin, len(entries)*2)
	for _, b := range entries {
		m[b.FunctionName] = b
		unqualified := FunctionName{Name: b.Name}
		old := m[unqualified]
		if old.Schema != "pg_catalog" && (b.Schema == "pg_catalog" || b.Volatility.rank() > old.Volatility.rank()) {
			m[unqualified] = b
		} else if old.Schema != "pg_catalog" && b.Volatility == old.Volatility && b.Reason == "" {
			m[unqualified] = b
		}
	}
	return m
}

func LookupBuiltin(name FunctionName) (Builtin, bool) {
	b, ok := builtins()[name]
	return b, ok
}

// ObjectCall is a builtin's single index or sequence target.
func ObjectCall(name FunctionName) pg.ObjectType {
	if name.Schema != "" && name.Schema != "pg_catalog" {
		return pg.ObjectType_OBJECT_TYPE_UNDEFINED
	}
	switch name.Name {
	case "nextval", "setval":
		return pg.ObjectType_OBJECT_SEQUENCE
	case "brin_summarize_new_values", "brin_desummarize_range", "gin_clean_pending_list":
		return pg.ObjectType_OBJECT_INDEX
	}
	return pg.ObjectType_OBJECT_TYPE_UNDEFINED
}

// BuiltinCallRule names the relation effect or refuses a volatile call without a rule.
func BuiltinCallRule(b Builtin) (pg.ObjectType, error) {
	kind := ObjectCall(b.FunctionName)
	if kind != pg.ObjectType_OBJECT_TYPE_UNDEFINED || b.Volatility == Immutable || b.Volatility == Stable || b.Volatility == Volatile && b.Reason != "" {
		return kind, nil
	}
	return kind, fmt.Errorf("volatile built-in %s has no rule", b.FunctionName)
}

// RelationArgument reads a static regclass name, not a computed string or OID.
func RelationArgument(fn *pg.FuncCall) *pg.RangeVar {
	if len(fn.Args) == 0 {
		return nil
	}
	arg := fn.Args[0]
	if cast := arg.GetTypeCast(); cast != nil {
		arg = cast.Arg
	}
	value := arg.GetAConst().GetSval()
	if value == nil {
		return nil
	}
	// Both indexes and sequences use this qualified relation-name grammar.
	parsed, err := pgquery.Parse("ALTER SEQUENCE " + value.Sval + " RESTART")
	if err != nil || len(parsed.Stmts) != 1 {
		return nil
	}
	seq := parsed.Stmts[0].Stmt.GetAlterSeqStmt()
	if seq == nil || len(seq.Options) != 1 || seq.Options[0].GetDefElem().GetDefname() != "restart" {
		return nil
	}
	return seq.Sequence
}
