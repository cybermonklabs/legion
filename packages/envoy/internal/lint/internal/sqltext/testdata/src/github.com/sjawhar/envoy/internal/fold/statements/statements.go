// Package statements holds a statement of each shape the fold reads, and of each it does not.
package statements

import (
	"strings" // want `^-: strings$`

	"example.com/other"                            // want `^-: example\.com/other$`
	"github.com/sjawhar/envoy/internal/fold/facts" // want `^-: github\.com/sjawhar/envoy/internal/fold/facts$`
)

func exec(query string) {}

func probe(expression string) {}

// head is a variable of this package, which another of its variables is written from: the name
// is a statement of its own, as its value is.
var head = "SELECT 1" // want `^value head: select 1$` `^value head: select 1$`

var locked = head + " for share" // want `^value locked: select 1 for share$` `^value locked: select 1 for share$`

const table = "artifacts" // want `^value table: artifacts$` `^value table: artifacts$`

var one, two = "a", "b" // want `^value one: a$` `^value two: b$` `^value one: a$` `^value two: b$`

var three, four, found = strings.Cut("c,d", ",") // want `^value three, four, found: c,d$` `^value three, four, found: ,$`

var typed string = "e" // want `^value typed: e$` `^value typed: e$`

var _ = "blank" // want `^value _: blank$`

type row struct {
	Key string `db:"key"` // want `^-: db:"key"$`
}

func literals(key string) {
	exec("SELECT  key\n\tFROM issues")                                             // want `^func literals: select key from issues$`
	exec("select key from " + facts.Table)                                         // want `^func literals: select key from issues$`
	exec(facts.Chained + " where true")                                            // want `^func literals: select key, title from issues where true$`
	exec(facts.Gap)                                                                // want `^func literals: where key = \$1 $`
	exec("select key from issues where key = " + key)                              // want `^func literals: select key from issues where key = $`
	exec("select key from issues " + strings.Join([]string{"for", "update"}, " ")) // want `^func literals: select key from issues for update $`
	exec("for upd" + "ate")                                                        // want `^func literals: for update$`
	exec(strings.Repeat("x", 1) + key)                                             // want `^func literals: x$`
	exec(facts.Table)                                                              // want `^func literals: issues$`
	exec(facts.Repeated)                                                           // allowed: a variable whose value has no text has none
	exec(other.Table)                                                              // allowed: a constant of another module has no text
	exec(other.Columns)                                                            // allowed: a variable of another module has no text
	const local = "select 2"                                                       // want `^func literals: select 2$`
	exec(local)                                                                    // allowed: a constant declared in a function is not read by its name
	func() { exec("select 3") }()                                                  // want `^func literals: select 3$`
}

func shadowed(table string) {
	exec(table) // allowed: the parameter, not the package's constant of that name
}

type server struct{}

func (s *server) load() {
	exec("select 4") // want `^func server\.load: select 4$`
}

type list[T any] struct{}

func (l list[T]) first() {
	exec("select 5") // want `^func list\.first: select 5$`
}

func probes(key string) {
	probe("Select\n 1")           // want `^func probes: select 1$` `^probe: text "Select\\n 1" ok true, 1 in it$`
	probe(key)                    // want `^probe: text "" ok false, 0 in it$`
	probe(strings.TrimSpace("y")) // want `^func probes: y$` `^probe: text "" ok false, 1 in it$`
}
