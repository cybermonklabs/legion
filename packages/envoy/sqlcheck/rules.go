package sqlcheck

import (
	_ "embed"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"sync"
)

// sqlbaseline reads these string constants from the base revision. Keep every
// rule here even when its baseline is empty.
const (
	placeRule   = "place"
	dynamicRule = "dynamic"
	ownerRule   = "owner"
)

//go:embed rules.go
var ruleSource []byte

var rules = sync.OnceValue(func() map[string]bool {
	names, err := ReadRuleRegistry(ruleSource)
	if err != nil {
		panic(err)
	}
	return names
})

// IsRule reports whether name is a rule in this revision.
func IsRule(name string) bool {
	return rules()[name]
}

// ReadRuleRegistry reads the rule declarations from rules.go at any revision.
func ReadRuleRegistry(data []byte) (map[string]bool, error) {
	file, err := parser.ParseFile(token.NewFileSet(), "rules.go", data, 0)
	if err != nil {
		return nil, err
	}
	names := make(map[string]bool)
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			values := spec.(*ast.ValueSpec)
			if len(values.Names) != len(values.Values) {
				return nil, errors.New("registry constants must each have a string value")
			}
			for _, value := range values.Values {
				literal, ok := value.(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					return nil, errors.New("registry constants must be literal strings")
				}
				name, err := strconv.Unquote(literal.Value)
				if err != nil || name == "" || names[name] {
					return nil, fmt.Errorf("invalid or repeated rule %s", literal.Value)
				}
				names[name] = true
			}
		}
	}
	return names, nil
}
