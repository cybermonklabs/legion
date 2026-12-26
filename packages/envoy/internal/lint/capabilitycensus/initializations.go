package capabilitycensus

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

type effectiveTextDeclaration struct {
	declaration *program.TextDeclaration
	failures    []string
	assigned    bool
}

func (code *builtCode) installInitializations(prog *program.Program) {
	code.initializations = map[string]effectiveTextDeclaration{}
	for _, pkg := range prog.Packages {
		for _, initialization := range pkg.TextInitializations {
			raw := code.decls[initialization.Name]
			if raw == nil {
				continue
			}
			declared := *raw
			declared.Pieces = slices.Clone(raw.Pieces)
			values := []program.Text{initialization.Zero, initialization.Declared}
			failures := slices.Clone(initialization.Failures)
			for _, other := range prog.Packages {
				if other.Path != pkg.Path && slices.Contains(other.AssignedVars, raw.Name) {
					failures = append(failures, "the package-level variable "+raw.Name+", which another package of the module assigns")
				}
			}
			if initialization.Code != raw.Code || !initialization.Complete {
				failures = append(failures, "the initialization ledger of "+raw.Name+", which does not cover its declaration and every store")
			}
			for _, write := range initialization.Writes {
				if !write.Covered {
					failures = append(failures, "the package-level variable "+raw.Name+", which a function of the module assigns or escapes outside its supported initialization stores")
				}
			}
			for _, store := range initialization.Stores {
				values = append(values, store.Value)
				declared.Pieces = append(declared.Pieces, store.Pieces...)
			}
			if initialization.Initializer != nil {
				declared.Pieces = append(declared.Pieces, initialization.Initializer.Pieces...)
			}
			canonical := make([]program.Text, 0, len(values))
			seen := map[string]bool{}
			for _, value := range values {
				encoded, _ := json.Marshal(value)
				if !seen[string(encoded)] {
					seen[string(encoded)] = true
					canonical = append(canonical, value)
				}
			}
			declared.Value = program.Text{Kind: program.TextAll, Of: canonical}
			slices.Sort(declared.Pieces)
			declared.Pieces = slices.Compact(declared.Pieces)
			encoded, err := json.Marshal(initialization)
			if err != nil {
				failures = append(failures, "the initialization proof of "+raw.Name+", which the census cannot encode")
			}
			sum := sha256.Sum256(encoded)
			declared.Code = hex.EncodeToString(sum[:8])
			slices.Sort(failures)
			code.initializations[raw.Name] = effectiveTextDeclaration{declaration: &declared, failures: slices.Compact(failures)}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(code.initializations)) {
		held := code.initializations[name]
		active := map[string]bool{}
		completed := map[string]bool{}
		left := 1 << 16
		var visit func(program.Text, []program.Text) bool
		visit = func(text program.Text, args []program.Text) bool {
			left--
			if left < 0 || text.Unpinned {
				return false
			}
			key := ""
			context, _ := json.Marshal(args)
			switch text.Kind {
			case program.TextDecl:
				key = "decl " + text.Name
			case program.TextCall:
				encoded, _ := json.Marshal(text)
				key = "call " + string(encoded) + " " + string(context)
			case program.TextParam:
				return text.Value >= 0 && text.Value < len(args) && visit(args[text.Value], nil)
			case program.TextCycle:
				return false
			}
			if key != "" {
				if active[key] {
					return false
				}
				if completed[key] {
					return true
				}
				active[key] = true
				defer delete(active, key)
			}
			if text.Kind == program.TextCall && len(active) > 32 {
				return false
			}
			for _, child := range text.Of {
				if !visit(child, args) {
					return false
				}
			}
			switch text.Kind {
			case program.TextDecl:
				declared := code.decls[text.Name]
				if effective, ok := code.initializations[text.Name]; ok {
					declared = effective.declaration
					if len(effective.failures) > 0 || effective.assigned {
						return false
					}
				} else if code.assigned[text.Name] {
					return false
				}
				if declared == nil || !visit(declared.Value, nil) {
					return false
				}
			case program.TextCall:
				fn := code.funcs[text.Name]
				if fn == nil {
					return false
				}
				returns := fn.Returns
				if text.Result > 0 {
					if text.Result > len(fn.Results) {
						return false
					}
					returns = fn.Results[text.Result-1]
				}
				if len(returns) == 0 {
					return false
				}
				for _, returned := range returns {
					if !visit(returned, text.Of) {
						return false
					}
				}
			}
			if key != "" {
				completed[key] = true
			}
			return true
		}
		if !visit(program.Text{Kind: program.TextDecl, Name: name}, nil) {
			held.failures = append(held.failures, "the initialization of "+name+", whose executed dependencies are cyclic, missing, mutable, or exceed the census's traversal bound")
			code.initializations[name] = held
		}
	}
}

func (code *builtCode) effectiveDeclaration(name string) (*program.TextDeclaration, []string, bool) {
	if held, ok := code.initializations[name]; ok {
		return held.declaration, held.failures, held.assigned
	}
	return code.decls[name], nil, code.assigned[name]
}
