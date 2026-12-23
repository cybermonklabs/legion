package program_test

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

// keepingSource plants the forms the carry rule admits besides a returned refusal itself: a refusal a
// function returns in a field of a composite literal (a layer judge's layerJudgement), which the
// caller's census table names as a part; a check whose return follows a cleanup that names no
// error (rows.Close()); and a context's Value, which the rule judges where the context is derived
// (Function.Derives). A composite literal the function keeps instead of returning carries
// nothing, and neither does a check that hands the error to anything before its return.
const keepingSource = `package planted

import (
	"context"
	"errors"
)

type judgement struct{ refusal error }

func refusal(input string) error {
	if input == "" {
		return errors.New("empty")
	}
	return nil
}

func returnedInField(input string) (judgement, error) {
	return judgement{refusal: refusal(input)}, nil
}

func checkedIntoField(input string) (*judgement, error) {
	if err := refusal(input); err != nil {
		return &judgement{refusal: err}, nil
	}
	return nil, nil
}

func keptInField(input string) error {
	kept := judgement{refusal: refusal(input)}
	_ = kept
	return nil
}

func cleanup() {}

func note(error) {}

func cleanedBeforeReturn(input string) error {
	if err := refusal(input); err != nil {
		cleanup()
		return err
	}
	return nil
}

func notedBeforeReturn(input string) error {
	if err := refusal(input); err != nil {
		note(err)
		return err
	}
	return nil
}

func valueOf(ctx context.Context) any {
	return ctx.Value("key")
}
`

// TestACompositeLiteralTheFunctionReturnsCarriesARefusal: a refusal returned in a composite
// literal's field, directly or checked first, is carried, and so is one a check returns after a
// cleanup; one kept in a composite literal that is not returned is not, nor one a check hands to a
// call before its return; and a context's Value is no result the rule reads.
func TestACompositeLiteralTheFunctionReturnsCarriesARefusal(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "planted.go", keepingSource, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	if _, err := (&types.Config{Importer: importer.ForCompiler(fset, "source", nil)}).Check("planted", fset, []*ast.File{file}, info); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"returnedInField": true, "checkedIntoField": true, "keptInField": false, "cleanedBeforeReturn": true, "notedBeforeReturn": false}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		sig := info.Defs[fn.Name].(*types.Func).Signature()
		keeping := program.ReadKeeping(info, fn.Body, sig, "planted."+fn.Name.Name, fn.Body)
		for call, kept := range keeping.Calls {
			name := types.ExprString(call.Fun)
			if fn.Name.Name == "valueOf" {
				t.Errorf("valueOf: the rule reads %s's result (%+v), which a context's Value answers", name, kept)
				continue
			}
			carried, judged := want[fn.Name.Name]
			if !judged || name != "refusal" {
				continue
			}
			if len(kept) != 1 || kept[0].Carried != carried {
				t.Errorf("%s: %s's result is kept as %+v, want carried %v", fn.Name.Name, name, kept, carried)
			}
			delete(want, fn.Name.Name)
		}
	}
	for name := range want {
		t.Errorf("%s: the rule reads no call of refusal", name)
	}
}

// orTestSource plants, in package api's path so that its at-call is api's ruleAtCall, a check that
// tests the call's error and then its at-call (err != nil || atCall != nil) and returns both, as
// reopenAboveAskStatesAtCall makes it in the body of a range over a function's sequence, and the
// same check in a plain body; and that check returning the error alone, which drops the at-call.
const orTestSource = `package api

import "errors"

type ruleAtCall struct{}

func asks(key string) (*ruleAtCall, error) {
	switch key {
	case "":
		return nil, errors.New("empty")
	case "asked":
		return &ruleAtCall{}, nil
	}
	return nil, nil
}

func each(keys []string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for _, key := range keys {
			if !yield(key) {
				return
			}
		}
	}
}

func ranged(keys []string) (*ruleAtCall, error) {
	for key := range each(keys) {
		if atCall, err := asks(key); err != nil || atCall != nil {
			return atCall, err
		}
	}
	return nil, nil
}

func plain(key string) (*ruleAtCall, error) {
	if atCall, err := asks(key); err != nil || atCall != nil {
		return atCall, err
	}
	return nil, nil
}

func errorAlone(keys []string) (*ruleAtCall, error) {
	for key := range each(keys) {
		if atCall, err := asks(key); err != nil || atCall != nil {
			return nil, err
		}
	}
	return nil, nil
}
`

// TestAnOrTestOfEachLocalItsReturnAnswersCarriesThem: a check whose condition tests the error and
// then the at-call, and whose return answers both, carries both, in a range over a function's
// sequence as in a plain body; the same check returning the error alone carries the error and
// drops the at-call.
func TestAnOrTestOfEachLocalItsReturnAnswersCarriesThem(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "planted.go", orTestSource, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	config := &types.Config{Importer: importer.ForCompiler(fset, "source", nil)}
	if _, err := config.Check("github.com/sjawhar/envoy/internal/dispatch/api", fset, []*ast.File{file}, info); err != nil {
		t.Fatal(err)
	}
	want := map[string][]bool{"ranged": {true, true}, "plain": {true, true}, "errorAlone": {false, true}}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		carried, judged := want[fn.Name.Name]
		if !judged {
			continue
		}
		sig := info.Defs[fn.Name].(*types.Func).Signature()
		keeping := program.ReadKeeping(info, fn.Body, sig, "api."+fn.Name.Name, fn.Body)
		for call, kept := range keeping.Calls {
			if types.ExprString(call.Fun) != "asks" {
				continue
			}
			var got []bool
			for _, each := range kept {
				got = append(got, each.Carried)
			}
			if !slices.Equal(got, carried) {
				t.Errorf("%s: asks's results are kept as %+v, want carried %v", fn.Name.Name, kept, carried)
			}
			delete(want, fn.Name.Name)
		}
	}
	for name := range want {
		t.Errorf("%s: the rule reads no call of asks", name)
	}
}

// heldSource plants an error a function holds from its call to a check further on that returns
// it, as judgeIssueWrite holds planBoardMove's answer until the write's position: past a failure
// of the call returned at once (split splits it as deferredRefusal does) and an earlier refusal,
// past an earlier refusal alone, and bound in a block whose enclosing block holds the check. And
// the forms that drop it: the held local assigned before its check, held to no check, checked in
// a branch, and held past a return of no error or past a continue.
const heldSource = `package planted

import "errors"

var errBad = errors.New("bad")

func plan(key string) (int, error) {
	if key == "" {
		return 0, errBad
	}
	return len(key), nil
}

func split(err error) (refusal, failure error) {
	if errors.Is(err, errBad) {
		return err, nil
	}
	return nil, err
}

func other(key string) error {
	if key == "other" {
		return errBad
	}
	return nil
}

func heldPastFailure(key string) error {
	_, held := plan(key)
	if _, failure := split(held); failure != nil {
		return failure
	}
	if err := other(key); err != nil {
		return err
	}
	if held != nil {
		return held
	}
	return nil
}

func heldPastRefusal(key string) error {
	_, held := plan(key)
	if err := other(key); err != nil {
		return err
	}
	if held != nil {
		return held
	}
	return nil
}

func heldEnclosing(key string) error {
	var held error
	if key != "" {
		_, held = plan(key)
		if err := other(key); err != nil {
			return err
		}
	}
	if held != nil {
		return held
	}
	return nil
}

func heldReassigned(key string) error {
	_, held := plan(key)
	if key == "again" {
		held = nil
	}
	if held != nil {
		return held
	}
	return nil
}

func heldUnreturned(key string) error {
	_, held := plan(key)
	if _, failure := split(held); failure != nil {
		return failure
	}
	return other(key)
}

func heldInBranch(key string) error {
	_, held := plan(key)
	if key == "branch" {
		if held != nil {
			return held
		}
	}
	return nil
}

func heldPastAllowed(key string) error {
	_, held := plan(key)
	if key == "allowed" {
		return nil
	}
	if held != nil {
		return held
	}
	return nil
}

func heldPastContinue(keys []string) error {
	for _, key := range keys {
		_, held := plan(key)
		if key == "next" {
			continue
		}
		if held != nil {
			return held
		}
	}
	return nil
}
`

// TestAnErrorHeldToItsCheckIsCarried: an error bound from a call and returned by a check further
// on, in its block or one enclosing it, with only a failure returned at once and earlier refusals
// between, is carried and needs no entry of the census table; assigned before its check, held to
// no check, checked in a branch, or held past a return of no error or a continue, it is not
// carried without one.
func TestAnErrorHeldToItsCheckIsCarried(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "planted.go", heldSource, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	if _, err := (&types.Config{Importer: importer.ForCompiler(fset, "source", nil)}).Check("planted", fset, []*ast.File{file}, info); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"heldPastFailure": true, "heldPastRefusal": true, "heldEnclosing": true,
		"heldReassigned": false, "heldUnreturned": false, "heldInBranch": false, "heldPastAllowed": false, "heldPastContinue": false,
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		admitted, judged := want[fn.Name.Name]
		if !judged {
			continue
		}
		sig := info.Defs[fn.Name].(*types.Func).Signature()
		keeping := program.ReadKeeping(info, fn.Body, sig, "planted."+fn.Name.Name, fn.Body)
		for call, kept := range keeping.Calls {
			if types.ExprString(call.Fun) != "plan" {
				continue
			}
			if len(kept) != 1 || (kept[0].Carried && len(kept[0].Needs) == 0) != admitted {
				t.Errorf("%s: plan's error is kept as %+v, want carried with no need %v", fn.Name.Name, kept, admitted)
			}
			delete(want, fn.Name.Name)
		}
	}
	for name := range want {
		t.Errorf("%s: the rule reads no call of plan", name)
	}
}

// heldAtCallSource plants, in package api's path so that its at-call is api's ruleAtCall, an
// at-call a function holds from its call to a check further on that returns it, as
// judgeIssueWrite holds closeMoveAtCall's until the write plans the move: past an earlier refusal,
// with a return of no refusal after the check, which every-later-return holding (held) refuses.
// And the forms that drop it: held past a return of no refusal, and checked in a branch.
const heldAtCallSource = `package api

import "errors"

type ruleAtCall struct{}

func moveAtCall(key string) *ruleAtCall {
	if key == "" {
		return nil
	}
	return &ruleAtCall{}
}

func earlier(key string) error {
	if key == "earlier" {
		return errors.New("refused")
	}
	return nil
}

func heldPastRefusal(key string, closes bool) (*ruleAtCall, error) {
	if closes {
		atCall := moveAtCall(key)
		if err := earlier(key); err != nil {
			return nil, err
		}
		if atCall != nil {
			return atCall, nil
		}
	}
	if key == "kept" {
		return nil, nil
	}
	return nil, earlier(key)
}

func heldPastAllowed(key string) (*ruleAtCall, error) {
	atCall := moveAtCall(key)
	if key == "draft" {
		return nil, nil
	}
	if atCall != nil {
		return atCall, nil
	}
	return nil, earlier(key)
}

func heldInBranch(key string) (*ruleAtCall, error) {
	atCall := moveAtCall(key)
	if key != "" {
		if atCall != nil {
			return atCall, nil
		}
	}
	return nil, nil
}
`

// TestAnAtCallHeldToItsCheckIsCarried: an at-call bound from a call and returned by a check
// further on, with earlier refusals alone between, is carried and needs no entry of the census
// table, whatever the returns after the check answer; held past a return of no refusal, or
// checked in a branch, it is not.
func TestAnAtCallHeldToItsCheckIsCarried(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "planted.go", heldAtCallSource, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	config := &types.Config{Importer: importer.ForCompiler(fset, "source", nil)}
	if _, err := config.Check("github.com/sjawhar/envoy/internal/dispatch/api", fset, []*ast.File{file}, info); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"heldPastRefusal": true, "heldPastAllowed": false, "heldInBranch": false}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		admitted, judged := want[fn.Name.Name]
		if !judged {
			continue
		}
		sig := info.Defs[fn.Name].(*types.Func).Signature()
		keeping := program.ReadKeeping(info, fn.Body, sig, "api."+fn.Name.Name, fn.Body)
		for call, kept := range keeping.Calls {
			if types.ExprString(call.Fun) != "moveAtCall" {
				continue
			}
			if len(kept) != 1 || (kept[0].Carried && len(kept[0].Needs) == 0) != admitted {
				t.Errorf("%s: moveAtCall's at-call is kept as %+v, want carried with no need %v", fn.Name.Name, kept, admitted)
			}
			delete(want, fn.Name.Name)
		}
	}
	for name := range want {
		t.Errorf("%s: the rule reads no call of moveAtCall", name)
	}
}

// rewritingSource plants a deferred call beside a return: one that names the refusal the function
// returns, as it stands or converted, which can change it after the return; one that names a
// local whose method answers the result, which the rule keeps silent (`defer rows.Close()`); and
// two deferred calls of one function given a named result's address, each a rewrite at its own
// defer statement's site.
const rewritingSource = `package planted

import "errors"

type rows struct{ err error }

func (r *rows) Close() {}

func (r *rows) failed() error { return r.err }

func withdraw(error) {}

func closedBeside(r *rows) error {
	defer r.Close()
	return r.failed()
}

func withdrawnReturned() error {
	refusal := errors.New("refused")
	defer withdraw(refusal)
	return refusal
}

func withdrawnConverted() error {
	refusal := errors.New("refused")
	defer withdraw(refusal)
	return error(refusal)
}

func guard(*error) {}

func guarded() (err error) {
	defer guard(&err)
	defer guard(&err)
	return nil
}
`

// TestADeferredCallChangesOnlyALocalTheReturnNames: a deferred call that names the local a return
// statement answers, as it stands or converted, is a rewrite; one that names a local whose method
// the return calls is none; and each rewrite a defer statement holds keeps that statement's site,
// the deferred call's form and its ordinal among the body's defer statements of that form.
func TestADeferredCallChangesOnlyALocalTheReturnNames(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "planted.go", rewritingSource, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	if _, err := (&types.Config{Importer: importer.ForCompiler(fset, "source", nil)}).Check("planted", fset, []*ast.File{file}, info); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"closedBeside":       nil,
		"withdrawnReturned":  {"planted.withdraw #1"},
		"withdrawnConverted": {"planted.withdraw #1"},
		"guarded":            {"planted.guard #1", "planted.guard #2"},
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		sites, judged := want[fn.Name.Name]
		if !judged {
			continue
		}
		sig := info.Defs[fn.Name].(*types.Func).Signature()
		keeping := program.ReadKeeping(info, fn.Body, sig, "planted."+fn.Name.Name, fn.Body)
		var got []string
		for _, each := range keeping.Rewrites {
			if site := fmt.Sprintf("%s #%d", each.Defer, each.Ordinal); !slices.Contains(got, site) {
				got = append(got, site)
			}
		}
		if !slices.Equal(got, sites) {
			t.Errorf("%s: rewrites %+v at defer sites %q, want %q", fn.Name.Name, keeping.Rewrites, got, sites)
		}
	}
}
