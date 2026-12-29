// Command y05probe loads the broker's migration directory with pgmigrate.Load and reports what it
// finds. It is a throw-away probe for a merge, and is deleted once the merge is resolved.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func main() {
	dir := os.Args[1]
	want := os.Args[2]
	set, err := pgmigrate.Load(os.DirFS(filepath.Dir(dir)), filepath.Base(dir))
	if err != nil {
		fmt.Println("LOAD REFUSED:")
		fmt.Println(err)
		os.Exit(1)
	}
	named := false
	highest := 0
	for _, m := range set {
		if strings.Contains(m.Name, want) {
			named = true
			fmt.Printf("LOADED AND NAMED: version=%d name=%s\n", m.Version, m.Name)
		}
		if m.Version > highest {
			highest = m.Version
		}
	}
	fmt.Printf("LOAD OK: %d migrations, highest version %d\n", len(set), highest)
	if len(set) == 0 {
		fmt.Println("THE PROBE ENUMERATED NOTHING: UNKNOWN, not a pass")
		os.Exit(2)
	}
	if !named {
		fmt.Printf("BUT %q WAS NOT IN THE SET: UNKNOWN, not a pass\n", want)
		os.Exit(2)
	}
}
