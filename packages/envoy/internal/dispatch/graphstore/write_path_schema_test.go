package graphstore

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type mapWorkFunction struct {
	file      string
	body      string
	columns   []string
	arguments int
}

type mapSchema struct {
	keys      map[string]map[string]bool
	functions map[string][]mapWorkFunction
}

// A joined relation supplies work identities when the selected values include its
// primary key. The schema, not a table-name list, supplies those key columns.
func mapReadSchema(root string) (mapSchema, error) {
	schema := mapSchema{keys: map[string]map[string]bool{}, functions: map[string][]mapWorkFunction{}}
	keys := schema.keys
	directory := filepath.Join(root, filepath.FromSlash(storeMigrations))
	entries, err := os.ReadDir(directory)
	if err != nil {
		return mapSchema{}, err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".up.sql") {
			continue
		}
		source, err := os.ReadFile(filepath.Join(directory, entry.Name()))
		if err != nil {
			return mapSchema{}, err
		}
		for _, statement := range pgmigrate.Statements(string(source)) {
			if err := mapRecordWorkFunction(schema.functions, statement, "store/migrations/"+entry.Name()); err != nil {
				return mapSchema{}, err
			}
		}
		tokens := mapSQLTokens(string(source))
		table := ""
		for i, token := range tokens {
			if token.word == ";" && token.depth == 0 {
				table = ""
			}
			if token.word == "table" && i > 0 && (tokens[i-1].word == "create" || tokens[i-1].word == "alter") {
				at := i + 1
				if at+2 < len(tokens) && tokens[at].word == "if" {
					at += 3
				}
				table, _ = mapSQLName(tokens, at)
			}
			if table == "" || token.word != "primary" || i+1 >= len(tokens) || tokens[i+1].word != "key" {
				continue
			}
			if keys[table] == nil {
				keys[table] = map[string]bool{}
			}
			if i+2 < len(tokens) && tokens[i+2].word == "(" {
				depth := tokens[i+2].depth
				for _, column := range tokens[i+3:] {
					if column.depth == depth && column.word == ")" {
						break
					}
					if mapIdentifier.MatchString(column.word) {
						keys[table][column.word] = true
					}
				}
				continue
			}
			// A column-level primary key starts at the first token after the
			// preceding comma or opening parenthesis of the table definition.
			start := i - 1
			for start > 0 && !(tokens[start].word == "," && tokens[start].depth == token.depth) &&
				!(tokens[start].word == "(" && tokens[start].depth == token.depth-1) {
				start--
			}
			if start+1 < i && mapIdentifier.MatchString(tokens[start+1].word) {
				keys[table][tokens[start+1].word] = true
			}
		}
	}
	return schema, nil
}

func mapRecordWorkFunction(functions map[string][]mapWorkFunction, statement, file string) error {
	header := mapFunctionHeader.FindStringSubmatchIndex(statement)
	if header == nil {
		return nil
	}
	tokens := mapSQLTokens(statement)
	returns := -1
	for at := 0; at+2 < len(tokens); at++ {
		if tokens[at].word == "returns" && tokens[at+1].word == "table" && tokens[at+2].word == "(" {
			returns = at + 2
			break
		}
	}
	if returns < 0 {
		return nil
	}
	close := mapSQLClose(tokens, returns)
	if close < 0 {
		return fmt.Errorf("%s: unresolved table-returning function columns", file)
	}
	var columns []string
	first := true
	for _, token := range tokens[returns+1 : close] {
		if token.depth != tokens[returns].depth+1 {
			continue
		}
		if token.word == "," {
			first = true
		} else if first {
			columns = append(columns, token.word)
			first = false
		}
	}
	arguments := 0
	for open, token := range tokens {
		if token.word != "(" {
			continue
		}
		end := mapSQLClose(tokens, open)
		if end > open+1 {
			arguments = 1
			for _, arg := range tokens[open+1 : end] {
				if arg.word == "," && arg.depth == token.depth+1 {
					arguments++
				}
			}
		}
		break
	}
	body, err := mapSQLFunctionBody(statement[header[1]:])
	if err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	name := strings.ReplaceAll(statement[header[2]:header[3]], `"`, "")
	if dot := strings.LastIndex(name, "."); dot >= 0 {
		name = name[dot+1:]
	}
	name = strings.ToLower(strings.TrimSpace(name))
	for _, old := range functions[name] {
		if old.body == body && old.arguments == arguments && slices.Equal(old.columns, columns) {
			return nil
		}
	}
	functions[name] = append(functions[name], mapWorkFunction{file: file, body: body, columns: columns, arguments: arguments})
	return nil
}
