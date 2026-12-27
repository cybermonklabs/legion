//go:build !race

package api

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *writeGuardGraph) registrySQLCall(call *ast.CallExpr, judge guardJudge) (op guardSQLCall, ok bool) {
	for _, f := range s.symbols(call.Fun) {
		if guardPackage(f) != guardRegistry {
			continue
		}
		args := call.Args[s.argumentOffset(call):]
		var sender ast.Expr
		for i, param := range slices.Collect(f.Signature().Params().Variables()) {
			if i < len(args) && registrySenderType(param.Type()) {
				sender = args[i]
				break
			}
		}
		if sender == nil {
			continue
		}
		ok = true
		op.method = f.Name()
		origin, _ := s.rawOrigin(sender, judge.trace())
		op.raw = op.raw || origin != nil
		op.tx = op.tx || guardType(s.info.TypeOf(sender)) == guardPGX+".Tx" || guardType(s.info.TypeOf(sender)) == guardStore+".classedTx"
		switch registryOperation(f) {
		case "batch":
			if len(args) == 3 {
				op.method, op.texts = "SendBatch", s.completeBatchSQL(args[2])
			} else {
				op.texts = []ast.Expr{nil}
			}
			return
		case "take":
			op.texts = s.takeSQL(s.callReceiver(call), map[*types.Var]bool{})
			return
		case "lock":
			return
		case "write":
			if body := s.declared[f.Origin()]; body != nil {
				for _, send := range s.calls[body] {
					if method := s.called(send.Fun); method != nil && method.Name() == "QueryRow" && len(send.Args) > 1 {
						op.texts = append(op.texts, send.Args[1])
					}
				}
			}
			if len(op.texts) == 0 {
				op.texts = []ast.Expr{nil}
			}
			return
		}
		op.unclassified = true
		op.texts = []ast.Expr{nil}
		return
	}
	return
}

func registryOperation(f *types.Func) string {
	switch guardReceiver(f) {
	case guardRegistry + ".Batch":
		if f.Name() == "Send" {
			return "batch"
		}
	case guardRegistry + ".Take":
		switch f.Name() {
		case "Exec", "Scan", "Query", "Try", "TryInExecMode", "PollTry":
			return "take"
		}
	case guardRegistry + ".Unlock":
		if f.Name() == "Try" || f.Name() == "TryInExecMode" {
			return "lock"
		}
	case guardRegistry + ".BatchPlan":
		switch f.Name() {
		case "ArmClock", "ColdStatements", "Prepared":
			return "lock"
		}
	}
	if f.Signature().Recv() == nil {
		switch f.Name() {
		case "ReportClosed", "LockTestHook":
			return "lock"
		case "DrainDeliveryChanges", "FillMeaningVectorsBatch":
			return "write"
		}
	}
	return "unknown"
}

func registrySenderType(t types.Type) bool {
	if t == nil {
		return false
	}
	if guardType(t) == guardPGX+".BatchResults" {
		return false
	}
	if rawAuditType(t) || guardType(t) == guardPGX+".Tx" {
		return true
	}
	iface, ok := t.Underlying().(*types.Interface)
	if !ok {
		return false
	}
	for method := range iface.Methods() {
		switch method.Name() {
		case "Exec", "Query", "QueryRow":
			signature := method.Signature()
			if signature.Params().Len() > 1 {
				if sql, ok := signature.Params().At(1).Type().Underlying().(*types.Basic); ok && sql.Info()&types.IsString != 0 {
					return true
				}
			}
		case "SendBatch":
			signature := method.Signature()
			if signature.Params().Len() == 2 && guardType(signature.Params().At(1).Type()) == guardPGX+".Batch" {
				return true
			}
		case "CopyFrom":
			if method.Signature().Params().Len() == 4 {
				return true
			}
		case "Begin", "BeginTx":
			signature := method.Signature()
			if signature.Params().Len() > 0 && signature.Results().Len() > 0 && guardType(signature.Results().At(0).Type()) == guardPGX+".Tx" {
				return true
			}
		}
	}
	return false
}

func (s *writeGuardGraph) takeSQL(expr ast.Expr, seen map[*types.Var]bool) []ast.Expr {
	if expr == nil || len(seen) > 16 {
		return []ast.Expr{nil}
	}
	if call, ok := ast.Unparen(expr).(*ast.CallExpr); ok {
		f := s.called(call.Fun)
		if guardPackage(f) == guardRegistry {
			if guardMethod(f, guardRegistry+".Take", "Embed") {
				args := call.Args[s.argumentOffset(call):]
				if len(args) > 0 {
					return []ast.Expr{args[0]}
				}
			}
			if f.Signature().Recv() == nil && (f.Name() == "TryBacklinkCountsMarkedAsks" || f.Name() == "TryBacklinkCountsAsksToFill") {
				return []ast.Expr{nil}
			}
			if f.Signature().Recv() == nil && guardType(guardResultType(s.info.TypeOf(call), 0)) == guardRegistry+".Take" {
				return nil
			}
		}
		bodies := s.direct(call)
		var texts []ast.Expr
		if len(bodies) == 0 {
			return []ast.Expr{nil}
		}
		for _, body := range bodies {
			if body.sig == nil || body.sig.Results().Len() != 1 || guardType(body.sig.Results().At(0).Type()) != guardRegistry+".Take" {
				texts = append(texts, nil)
				continue
			}
			result := body.sig.Results().At(0)
			if seen[result] || len(s.allReturns[body]) == 0 {
				texts = append(texts, nil)
				continue
			}
			seen[result] = true
			for _, ret := range s.allReturns[body] {
				if len(ret.Results) != 1 {
					texts = append(texts, nil)
				} else {
					texts = append(texts, s.takeSQL(ret.Results[0], seen)...)
				}
			}
			delete(seen, result)
		}
		return texts
	}
	if v := s.variable(expr); v != nil && !seen[v] {
		seen[v] = true
		defer delete(seen, v)
		var texts []ast.Expr
		if len(s.results[v]) > 0 || s.takeOpaque[v] {
			texts = append(texts, nil)
		}
		found := false
		for _, value := range s.values[v] {
			found = true
			texts = append(texts, s.takeSQL(value, seen)...)
		}
		for _, incoming := range s.incoming[v] {
			found = true
			if incoming.result != nil {
				texts = append(texts, nil)
			} else {
				texts = append(texts, s.takeSQL(incoming.value, seen)...)
			}
		}
		if found || len(texts) > 0 {
			return texts
		}
	}
	return []ast.Expr{nil}
}

func (s *writeGuardGraph) completeBatchSQL(expr ast.Expr) []ast.Expr {
	var texts []ast.Expr
	for _, queue := range s.batchQueries(expr, map[*types.Var]bool{}) {
		if len(queue.Args) > 0 {
			if rawSQLRewriter(s.info, queue.Args[1:]) {
				texts = append(texts, nil)
			} else {
				texts = append(texts, queue.Args[0])
			}
		}
	}
	if !s.batchContentsLocal(expr) || len(texts) == 0 {
		texts = append(texts, nil)
	}
	return texts
}

func (s *writeGuardGraph) batchContentsLocal(expr ast.Expr) bool {
	v := s.variable(expr)
	if v == nil || v.Kind() != types.LocalVar || len(s.incoming[v]) != 0 || len(s.results[v]) != 0 || len(s.values[v]) != 1 {
		return false
	}
	value := ast.Unparen(s.values[v][0])
	if address, ok := value.(*ast.UnaryExpr); ok && address.Op == token.AND {
		value = ast.Unparen(address.X)
	}
	literal, ok := value.(*ast.CompositeLit)
	if !ok || guardType(s.info.TypeOf(literal)) != guardPGX+".Batch" || len(literal.Elts) != 0 {
		return false
	}
	owner := s.enclosingAt(v.Pos())
	if owner == nil {
		return false
	}
	valid := true
	var parents []ast.Node
	ast.Inspect(owner.body, func(n ast.Node) bool {
		if n == nil {
			parents = parents[:len(parents)-1]
			return true
		}
		before := parents
		parents = append(parents, n)
		id, ok := n.(*ast.Ident)
		if !ok || s.info.Uses[id] == nil || s.variable(id) != v {
			return true
		}
		var child ast.Node = id
		for i := len(before) - 1; i >= 0; i-- {
			switch parent := before[i].(type) {
			case *ast.ParenExpr:
				child = parent
				continue
			case *ast.SelectorExpr:
				if parent.X == child && i > 0 {
					if call, ok := before[i-1].(*ast.CallExpr); ok && call.Fun == parent {
						f := s.called(call.Fun)
						if guardMethod(f, guardPGX+".Batch", "Queue") || guardMethod(f, guardPGX+".Batch", "Len") {
							return true
						}
					}
				}
			case *ast.CallExpr:
				for index, arg := range parent.Args {
					if arg != child {
						continue
					}
					f := s.called(parent.Fun)
					offset := s.argumentOffset(parent)
					if f != nil && ((f.Name() == "SendBatch" && index == offset+1) ||
						guardMethod(f, guardRegistry+".Batch", "Send") && index == offset+2 ||
						guardMethod(f, guardRegistry+".Batch", "Queue") && index == offset) {
						return true
					}
				}
			}
			break
		}
		valid = false
		return true
	})
	return valid
}

func TestRegistryStatementsRemainReadOrLock(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	var statements, unlocks int
	for _, source := range s.sources {
		if source.importPath != guardRegistry {
			continue
		}
		unread := func(expr ast.Expr) {
			owner := s.enclosingAt(expr.Pos())
			if field := s.variable(expr); field != nil && field.IsField() && field.Pkg() != nil && field.Pkg().Path() == guardRegistry &&
				(field.Name() == "unlockSQL" || field.Name() == "sql" && (owner == nil || owner.site != "advisorystore.Take.Embed")) {
				t.Errorf("%s: mutable registry %s", s.line(source, expr), field.Name())
			}
		}
		ast.Inspect(source.file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				for _, lhs := range n.Lhs {
					unread(lhs)
				}
			case *ast.RangeStmt:
				if n.Key != nil {
					unread(n.Key)
				}
				if n.Value != nil {
					unread(n.Value)
				}
			case *ast.UnaryExpr:
				if n.Op == token.AND {
					unread(n.X)
				}
			case *ast.CompositeLit:
				typ := s.info.TypeOf(n)
				if typ == nil {
					break
				}
				if ptr, ok := types.Unalias(typ).(*types.Pointer); ok {
					typ = ptr.Elem()
				}
				fields, ok := typ.Underlying().(*types.Struct)
				if !ok {
					break
				}
				for index, element := range n.Elts {
					var field *types.Var
					value := element
					if keyed, ok := element.(*ast.KeyValueExpr); ok {
						field = s.variable(keyed.Key)
						value = keyed.Value
					} else if index < fields.NumFields() {
						field = fields.Field(index)
					}
					if field == nil || field.Pkg() == nil || field.Pkg().Path() != guardRegistry ||
						!(guardType(typ) == guardRegistry+".Statement" && field.Name() == "sql" || field.Name() == "unlockSQL") {
						continue
					}
					if field.Name() == "sql" {
						statements++
					} else {
						unlocks++
					}
					text, known := s.text(value)
					if !known || !registryStatementSafe(text) && !(field.Name() == "sql" && s.registryFragment(value, text)) {
						t.Errorf("%s: registry %s is not constant Read/Lock SQL: %s", s.line(source, value), field.Name(), displaySQL(text, known))
					}
				}
			}
			return true
		})
	}
	if statements == 0 || unlocks == 0 {
		t.Fatalf("registry census read %d statements and %d unlocks", statements, unlocks)
	}
}

func registryStatementSafe(text string) bool {
	class := store.ClassOf(text)
	return !postgresNotify.MatchString(text) && (class == store.Read || class == store.Lock)
}

func (s *writeGuardGraph) registryFragment(value ast.Expr, text string) bool {
	constant, ok := s.object(value).(*types.Const)
	if !ok || constant.Pkg() == nil {
		return false
	}
	return registryFragmentValue(constant.Pkg().Path(), constant.Name(), text)
}

func registryFragmentValue(pkg, name, text string) bool {
	if pkg != guardRegistry {
		return false
	}
	expected := ""
	switch name {
	case "backlinkCountsMarkedAskTry":
		expected = "pg_try_advisory_xact_lock(hashtext('backlink_counts'), hashtext(m.target_id))"
	case "backlinkCountsAskToFillTry":
		expected = "pg_try_advisory_xact_lock(hashtext('backlink_counts'), hashtext(a))"
	}
	if expected == "" || text != expected {
		return false
	}
	scan := asof.Tokens(text)
	head := scan.Next()
	if head.Kind != asof.Word || scan.Next().Kind != asof.Open {
		return false
	}
	closed := false
	for next := scan.Next(); next.Kind != asof.End; next = scan.Next() {
		if closed || next.Kind == asof.Semicolon {
			return false
		}
		closed = next.Kind == asof.Close && next.Depth == 0
	}
	return closed && scan.Complete() && store.ClassOf("select "+text) == store.Lock &&
		store.ClassOf("select "+text[head.Start:head.End]+"()") == store.Lock
}

func TestRegistryFragmentCensusIsClosed(t *testing.T) {
	marked := "pg_try_advisory_xact_lock(hashtext('backlink_counts'), hashtext(m.target_id))"
	fill := "pg_try_advisory_xact_lock(hashtext('backlink_counts'), hashtext(a))"
	for _, row := range []struct {
		pkg, name, text string
		want            bool
	}{
		{guardRegistry, "backlinkCountsMarkedAskTry", marked, true},
		{guardRegistry, "backlinkCountsAskToFillTry", fill, true},
		{guardRegistry, "other", marked, false},
		{guardRegistry + "/other", "backlinkCountsMarkedAskTry", marked, false},
		{guardRegistry, "backlinkCountsMarkedAskTry", "delete from rows where pg_try_advisory_xact_lock(1)", false},
		{guardRegistry, "backlinkCountsMarkedAskTry", "pg_notify('changed','')", false},
		{guardRegistry, "backlinkCountsMarkedAskTry", "runtime", false},
		{guardRegistry, "backlinkCountsMarkedAskTry", fill, false},
		{guardRegistry, "backlinkCountsMarkedAskTry", marked + " into temp x", false},
		{guardRegistry, "backlinkCountsMarkedAskTry", marked + " +", false},
		{guardRegistry, "backlinkCountsMarkedAskTry", marked + "; delete from rows", false},
		{guardRegistry, "backlinkCountsMarkedAskTry", "pg_try_advisory_xact_lock(hashtext(),,hashtext(a))", false},
	} {
		if got := registryFragmentValue(row.pkg, row.name, row.text); got != row.want {
			t.Errorf("fragment %s %s %q: got %t want %t", row.pkg, row.name, row.text, got, row.want)
		}
	}
}

func registryBody(fn *lockFunction) bool { return fn.path == guardRegistry }

func (s *writeGuardGraph) registryFormalSend(fn *lockFunction, call *ast.CallExpr) bool {
	if !registryBody(fn) || fn.sig == nil {
		return false
	}
	var receiver ast.Expr
	if f := s.called(call.Fun); f != nil && guardPackage(f) == guardRegistry {
		args := call.Args[s.argumentOffset(call):]
		for index, param := range slices.Collect(f.Signature().Params().Variables()) {
			if registrySenderType(param.Type()) && index < len(args) {
				receiver = args[index]
				break
			}
		}
	}
	if receiver == nil {
		receiver = s.callReceiver(call)
	}
	v := s.variable(receiver)
	if v == nil || v.IsField() || v.Kind() != types.ParamVar || len(s.values[v]) != 0 || len(s.results[v]) != 0 || s.takeOpaque[v] {
		return false
	}
	for param := range fn.sig.Params().Variables() {
		if param == v && registrySenderType(param.Type()) {
			return true
		}
	}
	return false
}
