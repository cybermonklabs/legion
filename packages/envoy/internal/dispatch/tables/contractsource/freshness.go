package contractsource

import (
	"go/token"
	"go/types"
	"slices"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqlsites"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	"golang.org/x/tools/go/ssa"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func instructionBefore(first, next ssa.Instruction) bool {
	if first == nil || next == nil || first.Parent() != next.Parent() {
		return false
	}
	if first.Block() != next.Block() {
		return first.Block().Dominates(next.Block())
	}
	instructions := first.Block().Instrs
	return slices.Index(instructions, first) < slices.Index(instructions, next)
}

func blockReaches(first, next *ssa.BasicBlock) bool {
	seen := map[*ssa.BasicBlock]bool{}
	pending := []*ssa.BasicBlock{first}
	for len(pending) != 0 {
		block := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if block == next {
			return true
		}
		if !seen[block] {
			seen[block] = true
			pending = append(pending, block.Succs...)
		}
	}
	return false
}

func canPrecede(first, next ssa.Instruction) bool {
	if first.Parent() != next.Parent() {
		return false
	}
	if first.Block() == next.Block() {
		return instructionBefore(first, next)
	}
	return blockReaches(first.Block(), next.Block())
}

func checkedSuccess(call *ssa.Call, target ssa.Instruction) bool {
	if !instructionBefore(call, target) {
		return false
	}
	var errorValue ssa.Value
	if types.Identical(call.Type(), types.Universe.Lookup("error").Type()) {
		errorValue = call
	} else if tuple, ok := call.Type().(*types.Tuple); ok {
		if refs := call.Referrers(); refs != nil {
			for _, reference := range *refs {
				if extract, ok := reference.(*ssa.Extract); ok && extract.Index == tuple.Len()-1 && types.Identical(extract.Type(), types.Universe.Lookup("error").Type()) {
					errorValue = extract
				}
			}
		}
	}
	if errorValue == nil {
		return false
	}
	for _, block := range call.Parent().Blocks {
		if len(block.Instrs) == 0 || len(block.Succs) != 2 {
			continue
		}
		branch, ok := block.Instrs[len(block.Instrs)-1].(*ssa.If)
		if !ok {
			continue
		}
		condition, ok := branch.Cond.(*ssa.BinOp)
		if !ok || condition.Op != token.EQL && condition.Op != token.NEQ {
			continue
		}
		other := condition.Y
		if condition.Y == errorValue {
			other = condition.X
		} else if condition.X != errorValue {
			continue
		}
		nilValue, ok := other.(*ssa.Const)
		if !ok || !nilValue.IsNil() {
			continue
		}
		success, failure := block.Succs[0], block.Succs[1]
		if condition.Op == token.NEQ {
			success, failure = failure, success
		}
		if success.Dominates(target.Block()) && !blockReaches(failure, target.Block()) {
			return true
		}
	}
	return false
}

func (a *analyzer) freshIdentifier(identifier ssa.Value, target ssa.CallInstruction, execution executionCall) bool {
	if target == nil || a.boundary != "" || execution.receiver == nil {
		return false
	}
	pkg, name := typeIdentity(execution.receiver.Type())
	if pkg != driverPath || name != "Tx" {
		return false
	}
	session, known := a.flow.identity(execution.receiver, map[ssa.Value]bool{})
	if !known {
		return false
	}
	for _, instruction := range a.executionCandidates {
		call, ok := instruction.(*ssa.Call)
		if !ok || call.Parent() != target.Parent() || call != target && !checkedSuccess(call, target) {
			continue
		}
		for _, creation := range a.executions(call.Common()) {
			if creation.object.Name() != "Exec" || !a.unrewritten(creation) {
				continue
			}
			other, known := a.flow.identity(creation.receiver, map[ssa.Value]bool{})
			if !known || other != session {
				continue
			}
			query, err := a.parseFragments(creation.args[creation.argument.Index], call)
			if err != nil || len(query.tree.Stmts) != 1 {
				continue
			}
			created := query.tree.Stmts[0].Stmt.GetCreateStmt()
			if created == nil || created.IfNotExists || created.Relation == nil || query.identifiers[created.Relation.Relname] != identifier {
				continue
			}
			if call == target || a.freshnessPreserved(call, target, session, identifier) {
				return true
			}
		}
	}
	return false
}

func (a *analyzer) unrewritten(execution executionCall) bool {
	if execution.argument.Index < 0 || execution.argument.Index >= len(execution.args) {
		return false
	}
	var options Site
	_, rewritten := a.options(&options, execution, execution.args[execution.argument.Index])
	return !rewritten && len(options.Unknown) == 0
}

func (a *analyzer) freshnessPreserved(creation *ssa.Call, target ssa.CallInstruction, session, identifier ssa.Value) bool {
	for _, block := range creation.Parent().Blocks {
		for _, instruction := range block.Instrs {
			if !canPrecede(instruction, target) {
				continue
			}
			switch instruction := instruction.(type) {
			case *ssa.Store:
				if a.mayAliasSession(instruction.Val, session) {
					return false
				}
			case *ssa.MakeClosure:
				for _, binding := range instruction.Bindings {
					if a.mayAliasSession(binding, session) {
						return false
					}
				}
			case *ssa.Go, *ssa.Defer:
				return false
			}
		}
	}
	for _, instruction := range a.flow.calls {
		if instruction == creation || instruction == target || !canPrecede(instruction, target) {
			continue
		}
		common := instruction.Common()
		var receiver ssa.Value
		if common.IsInvoke() {
			receiver = common.Value
		} else if len(common.Args) != 0 {
			receiver = common.Args[0]
		}
		usesSession := receiver != nil && a.mayAliasSession(receiver, session)
		for _, arg := range common.Args {
			usesSession = usesSession || a.mayAliasSession(arg, session)
		}
		if !usesSession {
			continue
		}
		executions := a.executions(common)
		if len(executions) != 1 || !a.unrewritten(executions[0]) || !a.mayAliasSession(executions[0].receiver, session) {
			return false
		}
		execution := executions[0]
		if !canPrecede(creation, instruction) {
			if execution.argument.Kind != sqlsites.StatementArgument {
				return false
			}
			continue
		}
		if execution.object.Name() != "Exec" {
			return false
		}
		query, err := a.parseFragments(execution.args[execution.argument.Index], instruction)
		if err != nil || len(query.tree.Stmts) != 1 {
			return false
		}
		if !preservesRelationBinding(query, identifier) {
			return false
		}
	}
	return true
}

func (a *analyzer) mayAliasSession(value, session ssa.Value) bool {
	if value == nil {
		return false
	}
	identity, known := a.flow.identity(value, map[ssa.Value]bool{})
	if known {
		return identity == session
	}
	pkg, name := typeIdentity(value.Type())
	return pkg == driverPath && name == "Tx"
}

func preservesRelationBinding(query fragmentQuery, identifier ssa.Value) bool {
	safe := true
	for _, statement := range query.tree.Stmts {
		sqltree.Walk(statement.Stmt.ProtoReflect(), func(node protoreflect.Message) error {
			switch n := node.Interface().(type) {
			case *pg.AlterTableStmt:
				if n.Relation == nil || query.identifiers[n.Relation.Relname] != identifier || len(n.Cmds) != 1 {
					safe = false
					break
				}
				command := n.Cmds[0].GetAlterTableCmd()
				if command == nil || command.Subtype != pg.AlterTableType_AT_AddConstraint {
					safe = false
					break
				}
				constraint := command.Def.GetConstraint()
				safe = safe && constraint != nil && constraint.Contype == pg.ConstrType_CONSTR_CHECK
			case *pg.FuncCall:
				name, known := sqltree.CallName(n)
				safe = safe && known && (name.Schema == "" || name.Schema == "pg_catalog") && name.Name == "split_part"
			default:
				kind := sqltree.StatementKind(node.Interface())
				if kind != "" && kind != "SelectStmt" && kind != "InsertStmt" && kind != "DeleteStmt" && kind != "AlterTableStmt" {
					safe = false
				}
			}
			return nil
		})
	}
	return safe
}
