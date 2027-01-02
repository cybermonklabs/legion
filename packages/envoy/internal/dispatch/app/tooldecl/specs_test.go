package tooldecl_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

func checkSpecs(decls []tools.Declaration, specs []toolspec.DispatchTool) []error {
	if len(decls) == 0 || len(specs) == 0 {
		return []error{fmt.Errorf("UNKNOWN: %d declarations and %d tool specs, so no tool was compared", len(decls), len(specs))}
	}
	var errs []error
	arguments := map[string][]string{}
	for _, spec := range specs {
		for _, field := range spec.Arguments {
			arguments[spec.Name] = append(arguments[spec.Name], field.Name)
		}
		if _, ok := arguments[spec.Name]; !ok {
			arguments[spec.Name] = []string{}
		}
	}
	declared := map[string]int{}
	for _, decl := range decls {
		declared[decl.Tool]++
		args, ok := arguments[decl.Tool]
		if !ok {
			errs = append(errs, fmt.Errorf("%s: a declaration of no tool spec", decl.Tool))
			continue
		}
		known := func(where, argument string) {
			if !slices.Contains(args, argument) {
				errs = append(errs, fmt.Errorf("%s: %s names %q, which is no argument of the tool spec (%s)", decl.Tool, where, argument, strings.Join(args, ", ")))
			}
		}
		for _, argument := range decl.Policy {
			known("the policy", argument)
		}
		for _, cmd := range decl.Commands {
			path := strings.Join(cmd.Path, " ")
			for _, operand := range cmd.Operands {
				known(fmt.Sprintf("the operand %s of %s", operand.Name, path), operand.Binding)
			}
			for argument, value := range cmd.Fixed {
				known("a fixed argument of "+path, argument)
				if !json.Valid(value) {
					errs = append(errs, fmt.Errorf("%s: the fixed argument %s of %s is not JSON: %s", decl.Tool, argument, path, value))
				}
			}
		}
	}
	for _, spec := range specs {
		if declared[spec.Name] != 1 {
			errs = append(errs, fmt.Errorf("%s: the tool spec has %d declarations, want 1", spec.Name, declared[spec.Name]))
		}
	}
	return errs
}

func TestEachToolSpecHasOneDeclarationThatNamesItsArguments(t *testing.T) {
	t.Parallel()
	decls := tools.All()
	for _, err := range checkSpecs(decls, toolspec.DispatchTools) {
		t.Error(err)
	}
	t.Logf("compared %d declarations with %d tool specs", len(decls), len(toolspec.DispatchTools))
}

func TestTheSpecCheckNamesEachFaultPlantedInTheCatalogue(t *testing.T) {
	t.Parallel()
	bound := func(decls []tools.Declaration) (int, int) {
		for i, decl := range decls {
			for j, cmd := range decl.Commands {
				if len(cmd.Operands) > 0 {
					return i, j
				}
			}
		}
		t.Fatal("UNKNOWN: no declared command binds an operand")
		return 0, 0
	}
	cases := []struct {
		name  string
		plant func(decls []tools.Declaration) []tools.Declaration
		want  string
	}{
		{"zero declarations", func([]tools.Declaration) []tools.Declaration { return nil }, "UNKNOWN"},
		{"a tool spec with no declaration", func(decls []tools.Declaration) []tools.Declaration { return decls[1:] }, "has 0 declarations"},
		{"a declaration of no tool spec", func(decls []tools.Declaration) []tools.Declaration {
			return append(decls, tools.Declaration{Tool: "dispatch_no_such_tool"})
		}, "a declaration of no tool spec"},
		{"an operand bound to no argument", func(decls []tools.Declaration) []tools.Declaration {
			i, j := bound(decls)
			decls[i].Commands[j].Operands[0].Binding = "no_such_argument"
			return decls
		}, `"no_such_argument", which is no argument`},
		{"a fixed argument that is not JSON", func(decls []tools.Declaration) []tools.Declaration {
			i, j := bound(decls)
			decls[i].Commands[j].Fixed = map[string]json.RawMessage{decls[i].Commands[j].Operands[0].Binding: json.RawMessage("{")}
			return decls
		}, "is not JSON"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var text []string
			for _, err := range checkSpecs(tc.plant(tools.All()), toolspec.DispatchTools) {
				text = append(text, err.Error())
			}
			if joined := strings.Join(text, "\n"); !strings.Contains(joined, tc.want) {
				t.Fatalf("the spec check missed the planted fault %q (want %q):\n%s", tc.name, tc.want, joined)
			}
		})
	}
}
