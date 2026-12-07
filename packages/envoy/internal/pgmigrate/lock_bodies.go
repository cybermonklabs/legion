package pgmigrate

import (
	"encoding/json"
	"fmt"
	"slices"
	"unicode/utf8"

	pgquery "github.com/wasilibs/go-pgquery"
)

// lockBody follows the container shapes captured in testdata/lock-bodies. Expressions are
// always parsed by PostgreSQL's typed SQL parser, never searched for SQL-looking words.
type lockBody struct {
	statements     []statement
	dynamic        bool
	timeoutUnknown bool
}

func parseLockBody(definition string) (body lockBody, err error) {
	if first := trappedLine.Load(); first != nil {
		return body, parserTrappedError{first: *first}
	}
	if !utf8.ValidString(definition) {
		return body, errNotUTF8
	}
	defer func() {
		if recover() != nil {
			line := firstLine(definition)
			trappedLine.CompareAndSwap(nil, &line)
			body, err = lockBody{}, errParserPanicked
		}
	}()
	data, err := pgquery.ParsePlPgSqlToJSON(definition)
	if err != nil {
		return body, err
	}
	return readLockBodyJSON([]byte(data))
}

func readLockBodyJSON(data []byte) (lockBody, error) {
	var tree any
	if err := json.Unmarshal(data, &tree); err != nil {
		return lockBody{}, fmt.Errorf("decode PL/pgSQL body: %w", err)
	}
	var result lockBody
	var visit func(any) error
	visit = func(value any) error {
		switch n := value.(type) {
		case []any:
			for _, item := range n {
				if err := visit(item); err != nil {
					return err
				}
			}
		case map[string]any:
			// Stable key order makes fallback diagnostics independent of map iteration.
			keys := make([]string, 0, len(n))
			for key := range n {
				keys = append(keys, key)
			}
			slices.Sort(keys)
			for _, key := range keys {
				child := n[key]
				if key == "PLpgSQL_stmt_dynexecute" || key == "PLpgSQL_stmt_dynfors" {
					result.dynamic, result.timeoutUnknown = true, true
					continue
				}
				if key == "dynquery" && child != nil {
					result.dynamic, result.timeoutUnknown = true, true
					continue
				}
				if key == "PLpgSQL_expr" {
					expression, ok := child.(map[string]any)
					if !ok {
						return fmt.Errorf("PLpgSQL_expr is not an object")
					}
					query, _ := expression["query"].(string)
					if query == "" {
						continue
					}
					mode, _ := expression["parseMode"].(float64)
					var err error
					query, err = lockBodySQL(query, int(mode))
					if err != nil {
						return err
					}
					statements, ok := parseStatements(query)
					if !ok {
						return fmt.Errorf("cannot parse PL/pgSQL expression (mode %v): %s", mode, firstLine(query))
					}
					for _, s := range statements {
						if _, changes := timeoutChange(s); changes || s.names.setConfig {
							result.timeoutUnknown = true
						}
					}
					result.statements = append(result.statements, statements...)
					continue
				}
				if err := visit(child); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if _, ok := tree.([]any); !ok {
		return lockBody{}, fmt.Errorf("PL/pgSQL output is not an array of functions")
	}
	if err := visit(tree); err != nil {
		return lockBody{}, err
	}
	return result, nil
}

func lockBodySQL(query string, mode int) (string, error) {
	switch mode {
	case 0:
		return query, nil
	case 2:
		return "SELECT " + query, nil
	case 3, 4, 5:
		// Reuse the existing scanner only to locate PL/pgSQL's assignment delimiter.
		// Both sides, including subscripts on the target, remain typed SQL expressions.
		start, end, depth := -1, -1, 0
		_ = scanSQL(query, func(token sqlToken) error {
			if start >= 0 || token.kind != sqlOther {
				return nil
			}
			switch query[token.start:token.end] {
			case "(", "[":
				depth++
			case ")", "]":
				depth--
			case ":=", "=":
				if depth == 0 {
					start, end = token.start, token.end
				}
			}
			return nil
		})
		if start < 0 {
			return "", fmt.Errorf("missing assignment delimiter in PL/pgSQL expression")
		}
		return "SELECT " + query[:start] + ", " + query[end:], nil
	default:
		return "", fmt.Errorf("unrecognized PL/pgSQL expression parse mode %d", mode)
	}
}

func (w *relationWalk) plpgsql(definition string, entry *StatementLock, bound *EffectiveLockTimeout, source string) error {
	body, err := parseLockBody(definition)
	if err != nil {
		return w.fallback(entry, bound, "unreadable "+source+": "+err.Error())
	}
	if body.dynamic {
		if err := w.fallback(entry, bound, "dynamic EXECUTE in "+source); err != nil {
			return err
		}
	}
	if body.timeoutUnknown {
		*bound = unknownLockTimeout("lock_timeout can change in " + source)
	}
	for _, s := range body.statements {
		if err := w.statement(s, entry, bound, true); err != nil {
			return err
		}
	}
	// A called body is not a top-level explicit SET that can restore knowledge.
	if body.timeoutUnknown || body.dynamic {
		*bound = unknownLockTimeout("lock_timeout can change in " + source)
	}
	return nil
}
