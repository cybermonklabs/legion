package joblogrefusals

import (
	"bufio"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The logs under testdata/agent-infra-paths/ are what theorem-labs/agent-infra's producers printed
// when GitHub refused, or answered with no refusal, each call they make: every producer path that
// pull request 20942 routes through its one classifier (.github/scripts/ratemark.py), run with
// stub gh, curl and git, then framed as Actions frames a job's log with that job's count step. The
// generator is that pull request's .github/scripts/e2e-gen.sh. manifest.tsv names, for each log, the
// records this reader must give, the classes the rule allows each in order ("|" between a record's
// alternatives), the receipt the count step must give, and the review finding whose red the case
// is. A change on either side that breaks the contract between them fails here.
func TestAgentInfrasProducerPathsAreOneRecordPerRefusedAnswer(t *testing.T) {
	dir := filepath.Join("testdata", "agent-infra-paths")
	manifest, err := os.Open(filepath.Join(dir, "manifest.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	defer manifest.Close()
	rows := 0
	lines := bufio.NewScanner(manifest)
	for n := 1; lines.Scan(); n++ {
		line := lines.Text()
		if n == 1 || line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 7 {
			t.Fatalf("manifest.tsv line %d has %d columns, want 7: %q", n, len(cols), line)
		}
		name, path, kase, classes, receipt, finding := cols[0], cols[1], cols[2], cols[4], cols[5], cols[6]
		want, err := strconv.Atoi(cols[3])
		if err != nil {
			t.Fatalf("manifest.tsv line %d: records %q: %v", n, cols[3], err)
		}
		rows++
		t.Run("finding-"+finding+"/"+path+"/"+kase, func(t *testing.T) {
			log, err := os.Open(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			defer log.Close()
			records, scanErr := Scan(log)
			lost := strings.HasSuffix(receipt, " lost")
			switch {
			case lost && !errors.Is(scanErr, ErrMarksLost):
				t.Errorf("Scan of %s answered %v, want ErrMarksLost", name, scanErr)
			case !lost && scanErr != nil:
				t.Errorf("Scan of %s answered %v, want nil", name, scanErr)
			}
			if len(records) != want {
				t.Fatalf("Scan of %s answered %d records %+v, want %d", name, len(records), records, want)
			}
			allowed := []string{}
			if classes != "-" {
				allowed = strings.Split(classes, ",")
			}
			if len(allowed) != want {
				t.Fatalf("manifest.tsv names %d records' classes %q for %s, want %d", len(allowed), classes, name, want)
			}
			for i, r := range records {
				if !slices.Contains(strings.Split(allowed[i], "|"), r.Class) {
					t.Errorf("record %d of %s is of class %q, want one of %q", i, name, r.Class, allowed[i])
				}
			}
			if receipt == "-" {
				// A job with no count step: known by its log alone.
				if gap := receiptGap(nil, len(records)); gap != nil {
					t.Errorf("receiptGap(nil, %d) answered %v, want nil", len(records), gap)
				}
				return
			}
			kept, err := os.ReadFile(filepath.Join(dir, strings.TrimSuffix(name, ".txt")+".receipt"))
			if err != nil {
				t.Fatal(err)
			}
			if r := strings.TrimSpace(string(kept)); r != receipt {
				t.Errorf("%s's receipt is %q, want %q", name, r, receipt)
			}
			gap := receiptGap(&receipt, len(records))
			if lost && gap == nil {
				t.Errorf("receiptGap(%q, %d) answered nil, want the lost receipt's gap", receipt, len(records))
			}
			if !lost && gap != nil {
				t.Errorf("receiptGap(%q, %d) answered %v, want nil", receipt, len(records), gap)
			}
		})
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	if rows == 0 {
		t.Fatal("manifest.tsv names no log: the test read nothing")
	}
}
