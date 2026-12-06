package sourcetest

import (
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	pgquery "github.com/wasilibs/go-pgquery"
)

// UpdateAssignments reads targets with PostgreSQL's lexer, including an upsert's UPDATE arm.
// Go builders can leave value expressions incomplete until runtime. Those gaps do not change
// a spelled SET target. Unknown marks an unreadable target, rather than an unreadable value.
type UpdateAssignments struct {
	Table   string
	Columns []string
	Unknown bool
}

func sqlWords(sql string) (words []string, depths []int, err error) {
	scanned, err := pgquery.Scan(sql)
	if err != nil {
		return nil, nil, err
	}
	tokens := scanned.GetTokens()
	words = make([]string, 0, len(tokens))
	depths = make([]int, 0, len(tokens))
	depth := 0
	for _, token := range tokens {
		word := sql[token.GetStart():token.GetEnd()]
		if strings.HasPrefix(word, "--") || strings.HasPrefix(word, "/*") {
			continue
		}
		words = append(words, strings.ToLower(word))
		depths = append(depths, depth)
		if word == "(" {
			depth++
		}
		if word == ")" {
			depth--
		}
	}
	return words, depths, nil
}
func identifierWord(word string) string {
	if strings.HasPrefix(word, "\"") {
		return strings.ReplaceAll(strings.Trim(word, "\""), "\"\"", "\"")
	}
	if word == "" || !(word[0] >= 'a' && word[0] <= 'z' || word[0] == '_') {
		return ""
	}
	switch word {
	case "select", "set", "values", "where", "from", "returning":
		return ""
	}
	return word
}

// The module reader also visits prose strings. Only an UPDATE/SET shape enters the SQL lexer;
// the lexer, not this candidate filter, decides whether keywords are quoted text.
const inventoryIdentifier = `(?:"(?:[^"]|"")+"|[a-z_][a-z0-9_$]*)`

var updateCandidate = regexp.MustCompile(`(?is)\bupdate\s+(?:only\s*\(?\s*)?` + inventoryIdentifier + `(?:\s*\.\s*` + inventoryIdentifier + `){0,2}\s*\)?(?:\s+(?:as\s+)?` + inventoryIdentifier + `)?\s+set\b|\bdo\s+update\s+set\b`)

func relationWord(words []string, index int) (string, int) {
	parenthesized := false
	if index < len(words) && words[index] == "only" {
		index++
		if index < len(words) && words[index] == "(" {
			parenthesized = true
			index++
		}
	}
	if index >= len(words) {
		return "", index
	}
	table := identifierWord(words[index])
	index++
	for index+1 < len(words) && words[index] == "." {
		table = identifierWord(words[index+1])
		index += 2
	}
	if parenthesized && index < len(words) && words[index] == ")" {
		index++
	}
	return table, index
}
func Updates(sql string) ([]UpdateAssignments, error) {
	candidate := sql
	if strings.Contains(sql, "/*") || strings.Contains(sql, "--") {
		candidate = pgmigrate.WithoutComments(sql)
	}
	if !updateCandidate.MatchString(candidate) {
		return nil, nil
	}
	words, depths, err := sqlWords(sql)
	if err != nil {
		return nil, err
	}
	return updatesOf(words, depths), nil
}
func updatesOf(words []string, depths []int) []UpdateAssignments {
	inserts := map[int]string{}
	var out []UpdateAssignments
	for index := range words {
		if words[index] == ";" {
			clear(inserts)
			continue
		}
		if words[index] == "insert" && index+1 < len(words) && words[index+1] == "into" {
			table, _ := relationWord(words, index+2)
			inserts[depths[index]] = table
		}
		if words[index] != "update" {
			continue
		}
		if index > 0 && (words[index-1] == "for" || words[index-1] == "key") {
			continue
		} // a row-lock clause
		cursor := index + 1
		table := ""
		if cursor < len(words) && words[cursor] == "set" {
			table = inserts[depths[index]]
		} else {
			table, cursor = relationWord(words, cursor)
			if cursor < len(words) && words[cursor] == "*" {
				cursor++
			}
			if cursor < len(words) && words[cursor] == "as" {
				cursor += 2
			} else if cursor < len(words) && words[cursor] != "set" {
				cursor++
			}
		}
		if table == "" || cursor >= len(words) || words[cursor] != "set" {
			continue
		}
		update := UpdateAssignments{Table: table}
		cursor++
		base := depths[index]
		wantTarget := true
		for cursor < len(words) {
			word := words[cursor]
			if depths[cursor] < base || word == ";" || (depths[cursor] == base && (word == "where" || word == "from" || word == "returning" || word == ")")) {
				break
			}
			if wantTarget {
				if word == "," {
					update.Unknown = true
					cursor++
					continue
				}
				if word == "(" {
					cursor++
					for cursor < len(words) && !(words[cursor] == ")" && depths[cursor] == base+1) {
						if words[cursor] != "," {
							update.Columns = append(update.Columns, identifierWord(words[cursor]))
						}
						cursor++
					}
					cursor++
				} else {
					update.Columns = append(update.Columns, identifierWord(word))
					cursor++
				}
				for cursor < len(words) && words[cursor] != "=" && depths[cursor] >= base {
					if depths[cursor] == base && (words[cursor] == "," || words[cursor] == "where" || words[cursor] == "from" || words[cursor] == "returning") {
						break
					}
					cursor++
				}
				if cursor >= len(words) || words[cursor] != "=" {
					update.Unknown = true
					break
				}
				wantTarget = false
				cursor++
				continue
			}
			if word == "," && depths[cursor] == base {
				wantTarget = true
			}
			cursor++
		}
		if len(update.Columns) == 0 {
			update.Unknown = true
		}
		out = append(out, update)
	}
	return out
}

// MutationTargets reads row targets even where a value expression is built at runtime. String
// literals and comments remain single PostgreSQL tokens, so quoted SQL text is never a write.
func MutationTargets(sql string) ([]Write, error) {
	lower := strings.ToLower(sql)
	if !strings.Contains(lower, "insert") && !strings.Contains(lower, "update") && !strings.Contains(lower, "delete") && !strings.Contains(lower, "merge") {
		return nil, nil
	}
	words, depths, err := sqlWords(sql)
	if err != nil {
		return nil, err
	}
	var out []Write
	for _, update := range updatesOf(words, depths) {
		out = append(out, Write{Table: update.Table, Kind: "update", Columns: update.Columns})
	}
	for index := range words {
		kind, next := "", index+1
		switch words[index] {
		case "insert", "merge":
			if next < len(words) && words[next] == "into" {
				kind = words[index]
				next++
			}
		case "delete":
			if next < len(words) && words[next] == "from" {
				kind = "delete"
				next++
			}
		}
		if kind == "" {
			continue
		}
		table, _ := relationWord(words, next)
		if table == "" {
			table = "<unreadable>"
		}
		out = append(out, Write{Table: table, Kind: kind})
	}
	return out, nil
}
