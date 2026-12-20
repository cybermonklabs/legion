package eventtypes

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// testWriters are writers of the tree at testdata the rule must find, through a parameter of a
// method, through an interface call of a promoted method, and through another package's sink.
var testWriters = []Writer{
	{"planted.param", "internal/dispatch/api/shapes.go", "internal/dispatch/api/shapes.go"},
	{"planted.promoted", "internal/dispatch/api/shapes.go", "internal/dispatch/api/shapes.go"},
	{"planted.handed", "internal/dispatch/api/shapes.go", "internal/dispatch/api/shapes.go"},
}

// Each type the list lacks is reported where it becomes an event's type, in each shape the rule
// follows (shapes.go): a string literal, a constant of another package, a struct literal by
// position, its type written or elided, an assignment of the field, a local variable through each
// of its stores, a parameter of a method through each call of it (the empty string and a listed
// type passed to it are not reported), a struct field through two parameters, a field set in an
// assignment of several values, a concatenation, a conversion, a range over a literal, a
// function's result and a named result, a package-level variable, a promoted method reached
// through an interface call alone,
// and the parameter and the field of another package's sinks, which the pass of the package that
// calls or stores there follows, cmd/dispatch's own among them (its // want row); the type of
// another event adds none. Each value the rule cannot follow is reported at its place (faults.go):
// a call of another package's function, a function literal's parameter, whose store is not
// followed, a parameter of a function used as a value, of an exported method and of a function no
// call reaches, a field and a variable of another package, one of several values, a compound
// assignment, an interface method's result, a read of a map, another package's sink used as a
// value, a call that passes another call's several results, a range over a slice an element write
// changes, a range over an exported package-level variable, a receiver the body assigns, and a
// range over such a receiver, and a concatenation onto another event's type or onto its own value
// through a cycle; and (other.go) an exported field and an exported variable no package stores a
// value in, where an exported field api stores in is not reported, and an exported function's
// parameter and an exported field a concatenation joins into a type.
func TestATypeTheListLacksIsReportedInEachShape(t *testing.T) {
	t.Parallel()
	faults := "cmd/dispatch: internal/dispatch/api/faults.go:"
	shapes := "cmd/dispatch: internal/dispatch/api/shapes.go:"
	cannot := "eventtypes: the rule cannot follow "
	wrote := "eventtypes: Dispatch writes "
	at := ": an event's type is set from it at internal/dispatch/api/faults.go:"
	linttest.Expect(t, linttest.Reported(t, analysistest.TestData(), newAnalyzer(testWriters), linttest.Elsewhere, rootPackage),
		faults+"101: "+cannot+"an element of DefaultKinds"+at+"102:",
		faults+"114: "+cannot+"a receiver, whose value the rule does not follow"+at+"114:",
		faults+"129: "+cannot+"an element of k"+at+"130:",
		faults+"12: "+cannot+"a call of fmt.Sprintf, a function of another package, whose result the rule cannot see"+at+"12:",
		faults+"143: "+cannot+"a concatenation onto suffixed, which holds no string the rule finds (another event's type, or its own value through a cycle)"+at+"145:",
		faults+"145: "+cannot+"a concatenation onto event.Type, which holds no string the rule finds (another event's type, or its own value through a cycle)"+at+"145:",
		faults+"19: "+cannot+"a parameter of a function literal, whose calls the rule does not follow"+at+"19:",
		faults+"26: "+cannot+"a parameter of api.valued, which the package also uses as a value, whose calls the rule does not follow"+at+"26:",
		faults+"35: "+wrote+`"planted.method" (from internal/dispatch/api/faults.go:39:`,
		faults+"35: "+cannot+"a parameter of the exported method api.Service.Append, which a call through an interface in another package may reach"+at+"35:",
		faults+"44: "+cannot+"the field Type of package github.com/sjawhar/envoy/internal/dispatch/model, whose stores in that package the rule cannot see"+at+"44:",
		faults+"49: "+cannot+"a parameter of api.orphan, which no call of the package reaches"+at+"49:",
		faults+"58: "+cannot+"one of several values of split(), or a value built from the one before"+at+"61:",
		faults+"60: "+cannot+`one of several values of "compound", or a value built from the one before`+at+"61:",
		faults+"61: "+wrote+`"planted." (from internal/dispatch/api/faults.go:59:`,
		faults+"70: "+cannot+"a call of the interface method api.namer.Kind, whose result the rule cannot see"+at+"70:",
		faults+"70: "+cannot+`kinds["x"]`+at+"70:",
		faults+"70: "+cannot+"the variable Default of package github.com/sjawhar/envoy/internal/dispatch/other, whose stores in that package the rule cannot see"+at+"70:",
		faults+"74: "+cannot+"other.Emit, used as a value, whose calls the rule does not follow: an event's type is set from it at internal/dispatch/other/other.go:8:",
		faults+"82: "+cannot+"a call that passes another call's several results to api.owner.pairEvent"+at+"78:",
		faults+"90: "+cannot+"an element of kinds"+at+"91:",
		shapes+"109: "+wrote+`"planted.named" (from internal/dispatch/api/shapes.go:104:`,
		shapes+"109: "+wrote+`"planted.result" (from internal/dispatch/api/shapes.go:100:`,
		shapes+"116: "+wrote+`"planted.var" (from internal/dispatch/api/shapes.go:113:`,
		shapes+"123: "+wrote+`"planted.promoted" (from internal/dispatch/api/shapes.go:137:`,
		shapes+"144: "+wrote+`"planted.handed" (from internal/dispatch/api/shapes.go:144:`,
		shapes+"145: "+wrote+`"planted.stored" (from internal/dispatch/api/shapes.go:145:`,
		shapes+"156: "+wrote+`"planted.elided" (from internal/dispatch/api/shapes.go:156:`,
		shapes+"22: "+wrote+`"planted.literal" (from internal/dispatch/api/shapes.go:22:`,
		shapes+"23: "+wrote+`"model.unlisted" (from internal/dispatch/api/shapes.go:23:`,
		shapes+"24: "+wrote+`"planted.positional" (from internal/dispatch/api/shapes.go:24:`,
		shapes+"31: "+wrote+`"planted.assigned" (from internal/dispatch/api/shapes.go:31:`,
		shapes+"41: "+wrote+`"planted.local.closed" (from internal/dispatch/api/shapes.go:39:`,
		shapes+"41: "+wrote+`"planted.local.open" (from internal/dispatch/api/shapes.go:37:`,
		shapes+"48: "+wrote+`"planted.field" (from internal/dispatch/api/shapes.go:67:`,
		shapes+"48: "+wrote+`"planted.param" (from internal/dispatch/api/shapes.go:53:`,
		shapes+"77: "+wrote+`"planted.multi" (from internal/dispatch/api/shapes.go:82:`,
		shapes+"91: "+wrote+`"planted.concat" (from internal/dispatch/api/shapes.go:91:`,
		shapes+"91: "+wrote+`"planted.conversion" (from internal/dispatch/api/shapes.go:90:`,
		shapes+"93: "+wrote+`"planted.range" (from internal/dispatch/api/shapes.go:92:`,
		"cmd/dispatch: internal/dispatch/other/other.go:41: "+cannot+"the field Kind, which no package the Dispatch server reaches stores a value in: an event's type is set from it at internal/dispatch/other/other.go:41:",
		"cmd/dispatch: internal/dispatch/other/other.go:49: "+cannot+"the variable Fallback, which no package the Dispatch server reaches stores a value in: an event's type is set from it at internal/dispatch/other/other.go:49:",
		"cmd/dispatch: internal/dispatch/other/other.go:55: "+cannot+"a parameter of the exported other.Prefixed, which a concatenation joins into an event's type: a package that calls it would be checked against the value unjoined: an event's type is set from it at internal/dispatch/other/other.go:55:",
		"cmd/dispatch: internal/dispatch/other/other.go:69: "+cannot+"the field Tag, which a concatenation joins into an event's type: a package that stores in it would be checked against the value unjoined: an event's type is set from it at internal/dispatch/other/other.go:69:",
	)
}

// The rule is judged over the packages cmd/dispatch's non-test files reach: a fixture that only
// its test file imports writes a type the list lacks, and neither pass of cmd/dispatch reports it,
// while each reports api's.
func TestAPackageOnlyTheServersTestsImportIsNotJudged(t *testing.T) {
	t.Parallel()
	planted := `internal/dispatch/api/api.go:7: eventtypes: Dispatch writes "planted.api"`
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "testimports"), newAnalyzer(nil), linttest.Elsewhere, rootPackage),
		"cmd/dispatch [cmd/dispatch.test]: "+planted,
		"cmd/dispatch: "+planted,
	)
}

// A rule that reads nothing it could fail on is reported at cmd/dispatch's package clause (each
// tree's // want row): a server that reaches no list, and one whose packages give no event a type;
// so is an entry of the writers census the rule no longer finds. A list with an element that is no
// string constant is reported at the list, and the types it would hold are judged no further.
func TestARuleThatCannotJudgeIsReported(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"nolist", "empty"} {
		linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), tree), newAnalyzer(nil), linttest.Elsewhere, rootPackage))
	}
	gone := []Writer{{"planted.gone", "internal/dispatch/api/api.go", "internal/dispatch/api/api.go"}}
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "stale"), newAnalyzer(gone), linttest.Elsewhere, rootPackage))
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "unread"), newAnalyzer(nil), linttest.Elsewhere, rootPackage),
		`cmd/dispatch: internal/contracts/generated.go:6: eventtypes: contracts.DispatchEventTypes holds strings.ToUpper("planted.unread"), which is no string constant`,
	)
}

// Each file eventtypes.Writers names is a file of the module, packages/envoy, so an entry whose
// file was moved or deleted fails here rather than as a writer the rule no longer finds.
func TestEveryWriterNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	for _, writer := range Writers {
		linttest.RequireFiles(t, "eventtypes.Writers "+writer.Type, writer.Into, writer.From)
	}
}
