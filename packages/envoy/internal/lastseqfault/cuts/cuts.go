// Package cuts reads the record the repository keeps of each cut of nats-server's release line that
// a go.mod replace names or natsversion's hub rule lists: one file per cut, named for the cut's
// commit in its seven-character form, in packages/envoy/internal/testnats/testdata/hooked/cuts,
// which the pull request that first makes the replace name the cut or lists it writes and no later
// pull request removes. A record states, one statement a line, in either order, whether the cut
// carries the member of the fix of nats-server's LoadLastSeq fault (nats-io/nats-server#9072) and
// whether its base release carries the fix:
//
//	member: yes
//	base: no
//
// It makes each statement once, answered yes or no, and holds no other line, so a record cannot
// pass by saying nothing. It does not state the base release: that is VERSION in nats-server's
// server/const.go at the cut's commit, in the linked module's copy.
package cuts

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// A Record is what a cut's record states: Member, whether the cut carries the fix's member, and
// Base, whether its base release carries the fix.
type Record struct {
	Member, Base bool
}

// Read reads, in dir, the record of the cut whose seven-character commit is commit. It refuses a
// commit of another form, a missing record, with an error that wraps fs.ErrNotExist, and a record
// that lacks a statement, makes one more than once or holds any other line.
func Read(dir, commit string) (Record, error) {
	if len(commit) != 7 || strings.ContainsFunc(commit, func(r rune) bool { return (r < '0' || r > '9') && (r < 'a' || r > 'f') }) {
		return Record{}, fmt.Errorf("the cut commit %q is not the seven lowercase hex digits that name a cut record", commit)
	}
	path := filepath.Join(dir, commit)
	data, err := os.ReadFile(path)
	if err != nil {
		return Record{}, fmt.Errorf("no record of the cut %s: %w", commit, err)
	}
	var record Record
	stated := map[string]bool{}
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSuffix(line, "\n")
		name, answer, _ := strings.Cut(line, ": ")
		if name != "member" && name != "base" || answer != "yes" && answer != "no" {
			return Record{}, fmt.Errorf("the cut record %s holds the line %q, which is neither \"member: yes\" or \"member: no\" nor \"base: yes\" or \"base: no\"", path, line)
		}
		if stated[name] {
			return Record{}, fmt.Errorf("the cut record %s states %s more than once", path, name)
		}
		stated[name] = true
		if name == "member" {
			record.Member = answer == "yes"
		} else {
			record.Base = answer == "yes"
		}
	}
	if !stated["member"] {
		return Record{}, fmt.Errorf("the cut record %s does not say whether the cut carries the fix's member (member: yes or member: no)", path)
	}
	if !stated["base"] {
		return Record{}, fmt.Errorf("the cut record %s does not say whether its base carries the fix (base: yes or base: no)", path)
	}
	return record, nil
}
