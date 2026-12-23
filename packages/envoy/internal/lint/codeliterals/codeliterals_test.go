package codeliterals

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

// A wire name apicode declares is reported where a refusal's code is spelled: the value of a const,
// of a var in a function, of a short declaration (one name and several, and a key of its map),
// inside a var's []byte conversion, a key of a var's map, a conversion to string and to a type of
// the package's own, a field of a var's struct, an operand of == and of != (in parentheses), a
// raw-string case of a switch, a name /api/v1 alone answers, a frame's name and a server code's, in
// a test helper package too, and in a file of the allow list beside the word it lists. An entry of
// the list whose file holds no such literal is reported at that file's package clause. A
// comparison with and a case of the declared code's Name, a literal that is no wire name, a wire
// name inside a sentence, a returned wire name, the argument of a call in a var, in a short
// declaration and in a statement, a func literal's return in a var, the words the list allows in
// its files, a test file, package apicode itself and a package outside internal/dispatch are not.
func TestAWireNameSpelledOutsideApicodeIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/...",
		"github.com/sjawhar/envoy/internal/other")
}
