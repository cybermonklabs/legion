package textcheck

import (
	"fmt"
	"go/ast"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// streamAnswerReaders are the functions of the writer hold and of the buckets commands that may see
// a server's own `stream not found`, each with the reason that it cannot take it for an absent
// stream.
var streamAnswerReaders = map[string]string{
	"writerhold absentStreams":        "it is the rule: the hub's names decide first",
	"writerhold absentOnEveryMember":  "it asks only about a stream that a listing left out, and every reply decides",
	"writerhold listedInfo":           "it reads again, and its end is UNKNOWN",
	"writerhold awaitStreamLed":       "it reads again, and its end is UNKNOWN",
	"writerhold streamLeader":         "a stream that is not found ends the barrier as UNKNOWN",
	"writerhold ReadProtectedStreams": "the prepare grant holds no STREAM.NAMES, and confirmAbsent asks the names under the held grant",
	"writerhold StreamInfo":           "it hands the answer to its caller, which this list holds",
	"writerhold streamInfoReplies":    "it hands every reply to its caller, which this list holds",
	"buckets recreate":                "the answer is a delete's, which the meta leader alone gives",
	"buckets deleteNow":               "the answer is a delete's, which the meta leader alone gives",
	"buckets judgeBucket":             "`buckets create` runs outside a hold, and makes the bucket that it finds missing",
}

// A `stream not found` can come from a member without a copy of a stream that is there, so only
// writerhold.AbsentStreams decides that a stream is absent. A function that reads such an answer
// and is not in the list fails here: have it ask AbsentStreams, or list it with its reason.
func TestOnlyTheListedFunctionsReadAServersStreamNotFound(t *testing.T) {
	calls := []string{"StreamInfo", "DecodeStreamInfo", "streamInfoReplies"}
	codes := []string{"ErrStreamNotFound", "JSErrCodeStreamNotFound"}
	read := map[string]bool{}
	for _, directory := range []string{"writerhold", "buckets"} {
		files, err := goFiles([]string{filepath.Join("..", "..", "infra", directory)}, true, func(at string, file *ast.File, fileSet *token.FileSet) {
			for _, declaration := range file.Decls {
				where := "a package variable"
				if function, ok := declaration.(*ast.FuncDecl); ok {
					where = function.Name.Name
				}
				ast.Inspect(declaration, func(node ast.Node) bool {
					var found string
					switch node := node.(type) {
					case *ast.CallExpr:
						if name := calledName(node.Fun); slices.Contains(calls, name) {
							found = "calls " + name
						}
					case *ast.Ident:
						if slices.Contains(codes, node.Name) {
							found = "reads " + node.Name
						}
					}
					if found == "" {
						return true
					}
					key := directory + " " + where
					read[key] = true
					if streamAnswerReaders[key] == "" {
						t.Errorf("%s: %s %s, and one server's `stream not found` does not show that a stream is absent: ask writerhold.AbsentStreams",
							fmt.Sprintf("%s:%d", at, fileSet.Position(node.Pos()).Line), where, found)
					}
					return true
				})
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if files == 0 {
			t.Fatalf("no Go file of %s: under Bazel its sources belong in the data of textcheck_test", directory)
		}
	}
	for key := range streamAnswerReaders {
		if !read[key] {
			t.Errorf("%s reads no `stream not found` any more: take it off the list", strings.Replace(key, " ", ".", 1))
		}
	}
}

func calledName(function ast.Expr) string {
	switch function := function.(type) {
	case *ast.Ident:
		return function.Name
	case *ast.SelectorExpr:
		return function.Sel.Name
	}
	return ""
}
