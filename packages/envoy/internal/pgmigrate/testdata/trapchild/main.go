// Command trapchild makes go-pgquery's parser trap in a process of its own, for
// TestTheTypedReaderRefusesEveryTextAfterATrap (internal/pgmigrate/parse_tree_test.go). It loads
// three sets with pgmigrate.Load, each of one non-transactional migration: a concurrent index
// build; a SELECT nested 2,500 levels deep, on which the parser traps; and the index build again.
// It prints one line to stdout for each load, "ok" and the count of migrations, or the error's
// text, and exits 0: the test judges the lines, and the program decides nothing.
package main

import (
	"fmt"
	"strings"
	"testing/fstest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

func main() {
	const marker = "-- pgmigrate:non-transactional\n"
	index := fstest.MapFS{"1_index.up.sql": {Data: []byte(marker + "create index concurrently if not exists t_a on t (a)")}}
	deep := fstest.MapFS{"1_deep.up.sql": {Data: []byte(marker + strings.Repeat("SELECT (", 2500) + "1" + strings.Repeat(")", 2500))}}
	for _, set := range []fstest.MapFS{index, deep, index} {
		migrations, err := pgmigrate.Load(set, ".")
		if err != nil {
			fmt.Println(err)
			continue
		}
		fmt.Println("ok", len(migrations))
	}
}
