// Package vacuumreport reads what a VACUUM (VERBOSE) report says of a table's heap. It imports the
// standard library alone; the freeze (hnswfreeze) reads its VACUUM's report through it.
package vacuumreport

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
)

var (
	// summaryPattern finds where each relation's summary starts: PostgreSQL 18 sends one
	// NoticeResponse a relation, the heap's and then its TOAST table's, each starting so. The name
	// is matched to the last `": index scans` of its line, since PostgreSQL prints a quoted
	// identifier's own double quotes inside the name unescaped.
	summaryPattern = regexp.MustCompile(`(?m)^finished vacuuming "(.*)": index scans: [0-9]+`)
	cutoffPattern  = regexp.MustCompile(`(?m)^removable cutoff: ([0-9]+), which was ([0-9]+) XIDs old`)
)

// errNoHeapCutoff is RemovableCutoff's answer for a report that holds no heap summary with a
// removable cutoff line.
var errNoHeapCutoff = errors.New("the VACUUM VERBOSE report holds no heap summary with a removable cutoff")

// RemovableCutoff reads the heap summary's "removable cutoff: N, which was M XIDs old" line of a
// VACUUM VERBOSE report, the heap's own and never its TOAST table's, whose summary names a relation
// of the pg_toast schema and whose cutoff can differ. report is one summary, or several joined, in
// any order.
func RemovableCutoff(report string) (cutoff uint32, age int64, err error) {
	starts := summaryPattern.FindAllStringSubmatchIndex(report, -1)
	for i, start := range starts {
		relation := report[start[2]:start[3]]
		if _, rest, found := strings.Cut(relation, "."); !found || strings.HasPrefix(rest, "pg_toast.") {
			continue
		}
		end := len(report)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		line := cutoffPattern.FindStringSubmatch(report[start[0]:end])
		if line == nil {
			continue
		}
		value, err := strconv.ParseUint(line[1], 10, 32)
		if err != nil {
			return 0, 0, err
		}
		age, err := strconv.ParseInt(line[2], 10, 64)
		if err != nil {
			return 0, 0, err
		}
		return uint32(value), age, nil
	}
	return 0, 0, errNoHeapCutoff
}
