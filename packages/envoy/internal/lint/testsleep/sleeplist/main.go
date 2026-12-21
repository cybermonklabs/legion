// Command sleeplist writes internal/lint/testsleep/sleeps.txt, the list of the sleeps the Dispatch
// server's tests and test helpers hold, from the files on disk. Run it in packages/envoy:
//
//	go run ./internal/lint/testsleep/sleeplist
//
// It counts each file's sleeps with testsleep.Count, the analyzer's own definition of a sleep
// applied to each file's syntax, imports resolved by path, and writes one line "<path> <count>" for
// each file that holds one, its path relative to packages/envoy, sorted by path, under a header
// that says what the list is.
package main

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/testsleep"
)

// listFile is the list's path relative to packages/envoy, the directory the command runs in.
const listFile = "internal/lint/testsleep/sleeps.txt"

// header is the comment the list starts with.
const header = `# The sleeps the Dispatch server's tests and test helpers held when the analyzer testsleep
# (internal/lint/testsleep) began: each file testsleep reads that held one, by its path relative to
# packages/envoy, a space and its count of them. testsleep reports each sleep of a file this list
# does not name, and each sleep of a listed file past its count. Each pull request that removes
# sleeps lowers or deletes its own lines, and none adds a line or raises a count.
# go run ./internal/lint/testsleep/sleeplist, in packages/envoy, wrote it from the files on disk.
`

func main() {
	counts, err := testsleep.Count(".")
	if err != nil {
		fmt.Fprintln(os.Stderr, "sleeplist:", err)
		os.Exit(1)
	}
	var text strings.Builder
	text.WriteString(header)
	for _, file := range slices.Sorted(maps.Keys(counts)) {
		fmt.Fprintf(&text, "%s %d\n", file, counts[file])
	}
	if err := os.WriteFile(listFile, []byte(text.String()), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "sleeplist:", err)
		os.Exit(1)
	}
}
