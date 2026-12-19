//go:build !race

package api

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"testing"
)

// The guard is static, as the copy-lock and keyed-write guards whose graph it reads are: the race
// detector adds nothing to it.

// uploadFormReaders are the functions that read a multipart artifact upload's form by name at
// /api/v1 and /api/v2: the upload itself and the JSON field reader it calls.
var uploadFormReaders = []string{"api.server.multipartArtifactUpload", "api.multipartJSONField"}

// formValuesRead is every form value the functions names read by a constant name: through
// Request.FormValue, Request.PostFormValue or Request.FormFile, as the name multipartJSONField is
// handed, or as a key of Request.MultipartForm.Value. A name read through a variable (the
// parameter of multipartJSONField) is read where its caller names it.
func formValuesRead(t *testing.T, graph *lockGraph, names []string) []string {
	t.Helper()
	read := map[string]bool{}
	note := func(expr ast.Expr) {
		if name, ok := stringConstantOf(graph, expr); ok {
			read[name] = true
		}
	}
	for _, function := range names {
		fn := graph.named[function]
		if fn == nil {
			t.Fatalf("%s is no function of the server: name the function that reads the upload's form", function)
		}
		ast.Inspect(fn.body, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.CallExpr:
				switch calledFunctionName(graph, node) {
				case "http.Request.FormValue", "http.Request.PostFormValue", "http.Request.FormFile":
					note(node.Args[0])
				case "api.multipartJSONField":
					note(node.Args[len(node.Args)-1])
				}
			case *ast.IndexExpr:
				if values, ok := ast.Unparen(node.X).(*ast.SelectorExpr); ok && values.Sel.Name == "Value" {
					if form, ok := ast.Unparen(values.X).(*ast.SelectorExpr); ok && form.Sel.Name == "MultipartForm" {
						note(node.Index)
					}
				}
			}
			return true
		})
	}
	return slices.Sorted(maps.Keys(read))
}

// stringConstantOf is the value of expr, a string literal or a named string constant.
func stringConstantOf(graph *lockGraph, expr ast.Expr) (string, bool) {
	var object types.Object
	switch expr := ast.Unparen(expr).(type) {
	case *ast.BasicLit:
		if expr.Kind != token.STRING {
			return "", false
		}
		value, err := strconv.Unquote(expr.Value)
		return value, err == nil
	case *ast.Ident:
		object = graph.info.Uses[expr]
	case *ast.SelectorExpr:
		object = graph.info.Uses[expr.Sel]
	}
	named, ok := object.(*types.Const)
	if !ok || named.Val().Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(named.Val()), true
}

// uploadRowFields is every top-level member of each /api/v2 row whose body is an upload
// (bodyUpload): the form values a multipart body carries beside its file, by route.
func uploadRowFields() map[string][]string {
	fields := map[string][]string{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		if route.Body.Kind != bodyUpload || route.Body.Type == nil {
			continue
		}
		var members []string
		var walk func(reflect.Type)
		walk = func(t reflect.Type) {
			t = derefType(t)
			for index := range t.NumField() {
				name, ok := jsonMemberName(t.Field(index))
				switch {
				case !ok:
				case name == "":
					walk(t.Field(index).Type)
				default:
					members = append(members, name)
				}
			}
		}
		walk(reflect.TypeOf(route.Body.Type))
		fields[route.Method+" "+route.Pattern] = members
	}
	return fields
}

// unmarkedUploadValues is every name of values that artifactUploadFormValues marks neither prose
// nor not prose with a reason.
func unmarkedUploadValues(values []string) []string {
	var unmarked []string
	for _, value := range values {
		if mark, named := artifactUploadFormValues[value]; !named || (!mark.prose && mark.why == "") {
			unmarked = append(unmarked, value)
		}
	}
	return unmarked
}

// TestEveryFormValueTheUploadReadsIsMarked holds artifactUploadFormValues to the form values a
// multipart upload reads at /api/v1 (its source, read by name) and to the fields each /api/v2
// upload row declares: each is marked prose or not prose with a reason, a field the JSON upload
// also carries has the JSON member's mark, and the map marks no value nothing reads. The check
// reads the summary of every upload and the content of a Markdown one.
func TestEveryFormValueTheUploadReadsIsMarked(t *testing.T) {
	t.Parallel()
	graph := copyLockGraph(t)
	read := formValuesRead(t, graph, uploadFormReaders)
	if !slices.Contains(read, "summary") || !slices.Contains(read, "file") {
		t.Fatalf("the upload's form values read = %q: the guard no longer finds the summary and the file", read)
	}
	for _, value := range unmarkedUploadValues(read) {
		t.Errorf("the multipart upload reads the form value %q, which artifactUploadFormValues does not mark", value)
	}
	declared := map[string]bool{}
	rows := uploadRowFields()
	if len(rows) == 0 {
		t.Fatal("no /api/v2 row takes an upload body: the guard reads no row")
	}
	for _, route := range slices.Sorted(maps.Keys(rows)) {
		for _, value := range unmarkedUploadValues(rows[route]) {
			t.Errorf("%s declares the upload field %q, which artifactUploadFormValues does not mark", route, value)
		}
		for _, value := range rows[route] {
			declared[value] = true
		}
	}
	for member, mark := range proseRegistry[reflect.TypeFor[jsonArtifactUpload]()] {
		if form := artifactUploadFormValues[member]; form.prose != mark.prose {
			t.Errorf("the upload's form value %q is marked %+v, its JSON member %+v", member, form, mark)
		}
	}
	for _, value := range slices.Sorted(maps.Keys(artifactUploadFormValues)) {
		if !slices.Contains(read, value) && !declared[value] {
			t.Errorf("artifactUploadFormValues marks %q, which no upload reads or declares: delete the line", value)
		}
	}
	for _, value := range []string{"content", "summary"} {
		if !artifactUploadFormValues[value].prose {
			t.Errorf("the upload's %s form value is not prose", value)
		}
	}
}

// TestTheUploadFormGuardFindsAnUnmarkedValue is the guard's negative control: a form value the
// map does not mark is found, and the marked ones are not.
func TestTheUploadFormGuardFindsAnUnmarkedValue(t *testing.T) {
	t.Parallel()
	if got := unmarkedUploadValues([]string{"summary", "name", "made_up"}); !slices.Equal(got, []string{"made_up"}) {
		t.Errorf("unmarked values = %q, want the made-up one alone", got)
	}
}
