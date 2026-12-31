package delivery

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

type doubtedLists struct {
	*partsRig
	base    int
	asked   int
	proved  []string
	refused bool
}

func newDoubtedLists(t *testing.T) *doubtedLists {
	t.Helper()
	d := &doubtedLists{partsRig: newPartsRig(t, 1, 2, 3, 4, 5, 6)}
	d.ownCode(t, func() bool { return false })
	d.moveBase()
	d.r.fileBaseProof = func(_ context.Context, req conflicts.FileListBaseRequest) ([]conflicts.FileListBaseStatus, error) {
		answers := make([]conflicts.FileListBaseStatus, len(req.Pulls))
		for i, pull := range req.Pulls {
			answers[i] = conflicts.FileListBaseSame
			d.proved = append(d.proved, pull.Head)
		}
		return answers, nil
	}
	d.round(t, 3)
	if read := d.count(t, `select count(*) from pull_request_window_files where unread = ''`); read != 6 || d.pending(t) != "" {
		t.Fatalf("control: the first round read %d file lists, and those of %q are in doubt", read, d.pending(t))
	}
	lists := d.fake.asked
	d.fake.asked = func(query string, variables map[string]any) {
		lists(query, variables)
		if strings.Contains(query, "files(first:25)") {
			d.asked++
		}
	}
	owners := d.fake.reply
	d.fake.reply = func(w http.ResponseWriter, path, query string) bool {
		if strings.Contains(query, "files(first:100") || d.refused && strings.Contains(query, "files(first:25)") {
			mustEncode(t, w, map[string]any{"data": nil, "errors": []any{map[string]any{"type": "FORBIDDEN", "message": "Resource not accessible by integration"}}})
			return true
		}
		return owners(w, path, query)
	}
	for _, pull := range d.fake.direct {
		d.fake.listFiles(pull, "MODIFIED", "b.go")
	}
	return d
}

func (d *doubtedLists) commit() string { return fmt.Sprintf("%040d", d.base) }

func (d *doubtedLists) moveBase() {
	d.base++
	d.pushLost(d.commit())
	d.fake.mu.Lock()
	defer d.fake.mu.Unlock()
	for _, pull := range d.fake.direct {
		pull["baseRefOid"] = d.commit()
	}
}

func (d *doubtedLists) forcePush(t *testing.T) {
	t.Helper()
	before := d.commit()
	d.moveBase()
	body := windowPushBody(before, d.commit(), "c.go")
	body["forced"] = true
	d.route(t, windowBodyEnvelope(t, "force-push", "push.branch.main", "push", body))
	if got := d.pending(t); got != "1 2 3 4 5 6" {
		t.Fatalf("control: the force push puts the lists of %q in doubt", got)
	}
}

func (d *doubtedLists) pending(t *testing.T) string {
	t.Helper()
	var numbers string
	if err := d.r.pool.QueryRow(t.Context(), `select coalesce(string_agg(f.number::text, ' ' order by f.number), '') from `+windowInvalidatedFileLists,
		callsRepo, "main").Scan(&numbers); err != nil {
		t.Fatal(err)
	}
	return numbers
}

func (d *doubtedLists) requirePending(t *testing.T, what, want string) {
	t.Helper()
	if got := d.pending(t); got != want {
		t.Errorf("after %s the lists of %q are in doubt, want %q", what, got, want)
	}
}

// TestAPartRecoversTheFileListsOfItsPages: after a force push each part of a round proves and stores the
// file lists that its own pages brought. Lists that no part could store are asked for again in the next
// round, until a round that began after the push has asked for all of them.
func TestAPartRecoversTheFileListsOfItsPages(t *testing.T) {
	t.Parallel()
	t.Run("one part after the other", func(t *testing.T) {
		t.Parallel()
		d := newDoubtedLists(t)
		d.fake.listFiles(d.fake.direct[6], "RENAMED", "b.go")
		d.forcePush(t)
		for i, want := range []struct{ pending, proved string }{
			{"3 4 5 6", "head-1 head-2"}, {"5 6", "head-3 head-4"}, {"6", "head-5"},
		} {
			d.proved = nil
			d.pass(t)
			d.requirePending(t, fmt.Sprintf("part %d", i+1), want.pending)
			if got := strings.Join(d.proved, " "); got != want.proved {
				t.Errorf("part %d proved the lists of %q, want %q", i+1, got, want.proved)
			}
		}
		if state := d.state(t); state.cursor != "" || d.asked != 6 {
			t.Fatalf("the round asked for files on %d of its 6 pages and left %+v", d.asked, state)
		}
		var files []string
		if err := d.r.pool.QueryRow(t.Context(), `select files from pull_request_window_files where number = 3`).Scan(&files); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(files, []string{"b.go"}) {
			t.Errorf("the stored files of #3 are %q, want b.go", files)
		}
		d.asked = 0
		d.moveBase()
		d.round(t, 3)
		if d.asked != 0 {
			t.Errorf("the next round asked %d times for files, although the one before it asked for all", d.asked)
		}
	})
	t.Run("the base moves while a part reads", func(t *testing.T) {
		t.Parallel()
		d := newDoubtedLists(t)
		d.forcePush(t)
		d.pass(t)
		pages := 0
		d.fake.beforeList = func() {
			if pages++; pages == 2 {
				d.moveBase()
			}
		}
		d.pass(t)
		d.fake.beforeList = nil
		d.requirePending(t, "the part during which the base moved", "3 4 5 6")
		d.pass(t)
		d.requirePending(t, "the last part", "3 4")
		d.pass(t)
		d.pass(t)
		d.requirePending(t, "the second part of the next round", "")
	})
	t.Run("the push comes between two parts", func(t *testing.T) {
		t.Parallel()
		d := newDoubtedLists(t)
		d.moveBase()
		d.pass(t)
		d.forcePush(t)
		d.pass(t)
		d.requirePending(t, "the second part", "1 2 5 6")
		d.pass(t)
		d.requirePending(t, "the last part", "1 2")
		d.pass(t)
		d.requirePending(t, "the first part of the next round", "")
	})
	t.Run("a query with the files fails", func(t *testing.T) {
		t.Parallel()
		d := newDoubtedLists(t)
		d.forcePush(t)
		d.refused = true
		d.pass(t)
		d.requireLists(t, "the pass", "", "", "1")
		d.requirePending(t, "the part whose query failed", "1 2 3 4 5 6")
		d.refused = false
		d.pass(t)
		d.pass(t)
		d.requirePending(t, "the round", "1 2")
		d.moveBase()
		d.pass(t)
		d.requirePending(t, "the first part of the next round", "")
	})
}
