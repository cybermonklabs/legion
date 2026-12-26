package contractsource

import (
	"go/ast"

	"golang.org/x/tools/go/ssa"
)

type externalInputIndex struct {
	sites map[*ssa.CallCommon]ssa.CallInstruction
}

func (a *analyzer) externalIndex() *externalInputIndex {
	if a.externalInputs == nil {
		a.externalInputs = &externalInputIndex{sites: make(map[*ssa.CallCommon]ssa.CallInstruction, len(a.flow.calls))}
		for _, call := range a.flow.calls {
			a.externalInputs.sites[call.Common()] = call
		}
	}
	return a.externalInputs
}

func externalExported(function *ssa.Function) bool {
	return function.Parent() == nil && function.Pkg != nil && function.Pkg.Pkg.Name() != "main" && ast.IsExported(function.Name())
}
