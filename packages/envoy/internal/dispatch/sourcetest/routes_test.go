package sourcetest

import (
	"go/parser"
	"go/token"
	"testing"
)

func TestRequestFunctionsKeepsFieldsOutOfTheCallGraph(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"internal/dispatch/api/routes.go": `package api
import "github.com/sjawhar/envoy/internal/dispatch/binder"
type routeDecl struct { Handler func(*server) }
var route = routeDecl{Handler: (*server).handle}
type server struct{}
func (*server) handle() { binder.Bind() }
`,
		"internal/dispatch/binder/bind.go": `package binder
type statementHead struct { main int }
func Bind() {
	head := statementHead{}
	consume(head.main)
}
func consume(value int) {}
`,
		"cmd/dispatch/main.go": `package main
func main() { writeMembers() }
func writeMembers() {}
`,
	})
	reached := RequestFunctions(sources)
	for key, want := range map[string]bool{
		"internal/dispatch/api/routes.go handle":   true,
		"internal/dispatch/binder/bind.go Bind":    true,
		"internal/dispatch/binder/bind.go consume": true,
		"cmd/dispatch/main.go main":                false,
		"cmd/dispatch/main.go writeMembers":        false,
	} {
		if got := reached[key]; got != want {
			t.Errorf("request reachability of %s = %v, want %v", key, got, want)
		}
	}
}

func TestRequestFunctionsFollowsFunctionValuesAndReceiverMethods(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"internal/dispatch/api/routes.go": `package api
import worker "github.com/sjawhar/envoy/internal/dispatch/worker"
type routeDecl struct { Handler func(*server) }
var route = routeDecl{Handler: (*server).handle}
type server struct{}
func (*server) handle() {
	direct()
	callback := assigned
	callback()
	worker.Invoke(passed)
	_ = struct { callback func() }{callback: fieldValue}
	_ = []func(){elementValue}
	_ = returned()
	var receiver interface { Touch() }
	receiver.Touch()
	worker.QueueAsOwner(conditionalOwner)
	worker.AsOwnerIn(conditionalTransaction)
	worker.WithSystemWork(systemMarked)
	worker.QueueSwitchedToOwner(ownerOnly)
	handlerWritesMembers()
	{
		var worker interface { Shadowed() }
		worker.Shadowed()
	}
}
func direct() {}
func assigned() {}
func passed() {}
func fieldValue() {}
func elementValue() {}
func returned() func() { return returnValue }
func returnValue() {}
func conditionalOwner() {}
func conditionalTransaction() {}
func systemMarked() {}
func ownerOnly() {}
func handlerWritesMembers() { _ = "insert into priority_members select * from priority_members" }
`,
		"internal/dispatch/api/methods.go": `package api
func (*server) direct() { wrongBareTarget() }
func wrongBareTarget() {}
`,
		"internal/dispatch/worker/functions.go": `package worker
func Invoke(callback func()) { callback() }
func Touch() { wrongSelectorTarget() }
func wrongSelectorTarget() {}
func QueueAsOwner(callback func()) { callback() }
func AsOwnerIn(callback func()) { callback() }
func WithSystemWork(callback func()) { callback() }
func QueueSwitchedToOwner(callback func()) { callback() }
`,
		"internal/dispatch/worker/methods.go": `package worker
type Worker struct{}
func (Worker) Invoke() { wrongPackageTarget() }
func wrongPackageTarget() {}
func (Worker) Touch() { methodWriter() }
func methodWriter() {}
func (Worker) Shadowed() { shadowedImportWriter() }
func shadowedImportWriter() {}
`,
		"internal/dispatch/other/methods.go": `package other
type Other struct{}
func (Other) Touch() { unresolvedMethodWriter() }
func unresolvedMethodWriter() {}
`,
	})
	reached := RequestFunctions(sources)
	for _, name := range []string{
		"handle", "direct", "assigned", "passed", "fieldValue", "elementValue", "returned", "returnValue",
		"conditionalOwner", "conditionalTransaction", "systemMarked", "handlerWritesMembers",
	} {
		key := "internal/dispatch/api/routes.go " + name
		if !reached[key] {
			t.Errorf("request does not reach %s", key)
		}
	}
	for _, key := range []string{
		"internal/dispatch/worker/functions.go Invoke",
		"internal/dispatch/worker/methods.go methodWriter",
		"internal/dispatch/worker/methods.go shadowedImportWriter",
		"internal/dispatch/other/methods.go unresolvedMethodWriter",
	} {
		if !reached[key] {
			t.Errorf("request does not reach %s", key)
		}
	}
	for _, key := range []string{
		"internal/dispatch/api/routes.go ownerOnly",
		"internal/dispatch/api/methods.go wrongBareTarget",
		"internal/dispatch/worker/functions.go wrongSelectorTarget",
		"internal/dispatch/worker/methods.go wrongPackageTarget",
	} {
		if reached[key] {
			t.Errorf("request falsely reaches %s", key)
		}
	}
}

func TestRequestFunctionsUsesStatementKeysForMountedMethods(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"internal/dispatch/api/routes.go": `package api
type server struct{}
type routeDecl struct { Handler func(*server) }
type routeRow struct { Handler func() }
var route = routeDecl{Handler: (*server).writeMembers}
func (*server) writeMembers() { _ = "insert into priority_members select * from priority_members" }
func (s *server) rows() routeRow { return routeRow{Handler: s.writeOtherMembers} }
func (*server) writeOtherMembers() { _ = "delete from priority_members" }
`,
	})
	reached := RequestFunctions(sources)
	statements := GoStatements(sources, nil)
	if len(statements) != 2 {
		t.Fatalf("member statements = %d, want 2", len(statements))
	}
	for _, statement := range statements {
		if key := statement.Path + " " + statement.Function; !reached[key] {
			t.Errorf("mounted method's member write is not request-reachable: %s", key)
		}
	}
}

func requestFixtureSources(t *testing.T, files map[string]string) []Source {
	t.Helper()
	positions := token.NewFileSet()
	var sources []Source
	for path, text := range files {
		file, err := parser.ParseFile(positions, path, text, 0)
		if err != nil {
			t.Fatal(err)
		}
		sources = append(sources, Source{Path: path, File: file, Positions: positions})
	}
	return sources
}
