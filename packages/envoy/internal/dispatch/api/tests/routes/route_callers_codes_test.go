//go:build testhooks

package routes_test

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type callerCodeChange struct{ was, is string }

var callerCodeChanges = map[callerCodeChange]bool{}

func (was callerReply) movesTo(is callerReply, named map[callerCodeChange]bool) bool {
	if was == is {
		return true
	}
	if was.status < http.StatusBadRequest || is.status < http.StatusBadRequest || !named[callerCodeChange{was.code, is.code}] {
		return false
	}
	is.status, is.code = was.status, was.code
	return was == is
}

func changedCaseAnswers(want map[callerRow]callerAnswer, mounts []callerMount, named map[callerCodeChange]bool) []string {
	var changed []string
	for _, mount := range mounts {
		if mount.at == nil {
			continue
		}
		entry := mount
		entry.at = nil
		for _, server := range callerServers {
			for _, kind := range capturedCallers() {
				was, stood := want[entry.answer(server, kind.id).row()]
				is, stands := want[mount.answer(server, kind.id).row()]
				if was.CacheControl == "" {
					was.CacheControl = is.CacheControl
				}
				if stood && stands && !was.Reply().movesTo(is.Reply(), named) {
					changed = append(changed, fmt.Sprintf("%s is answered %s, and at its entry's own address, %s, %s: "+
						"a case answers as its entry does, but for a code that callerCodeChanges renames", is.where(), is.Reply(), entry.Name(), was.Reply()))
				}
			}
		}
	}
	return changed
}

// A caller whom an address refused is refused by its case too, with the same answer but for a code
// that the list renames, and nobody else is. The older rows name no Cache-Control, and callerRun.Take
// judges that header for both.
func TestACaseAnswersAsItsEntryButForTheNamedCodes(t *testing.T) {
	t.Parallel()
	mounts := callerHoldMounts(t, &core.Server{})
	at := slices.IndexFunc(mounts, func(mount callerMount) bool { return mount.at.entry.Name == "claim" })
	entry := mounts[at]
	entry.at = nil
	named := map[callerCodeChange]bool{{"INVALID_QUERY", "INVALID_INPUT"}: true, {"CLOSE_REVISION_STALE", "PRECONDITION_FAILED"}: true}
	for _, row := range []struct {
		name    string
		was, is callerReply
		moves   bool
	}{
		{"the same answer", callerReply{status: 200, namesKey: true}, callerReply{status: 200, namesKey: true}, true},
		{"a named pair", callerReply{status: 400, code: "INVALID_QUERY"}, callerReply{status: 400, code: "INVALID_INPUT"}, true},
		{"a named pair with a status of its own", callerReply{status: 409, code: "CLOSE_REVISION_STALE"}, callerReply{status: 412, code: "PRECONDITION_FAILED"}, true},
		{"an unnamed pair", callerReply{status: 403, code: "ACCEPT_FORBIDDEN"}, callerReply{status: 403, code: "ACTOR_SESSION_MISMATCH"}, false},
		{"a named pair the other way round", callerReply{status: 400, code: "INVALID_INPUT"}, callerReply{status: 400, code: "INVALID_QUERY"}, false},
		{"a named pair and one thing more", callerReply{status: 400, code: "INVALID_QUERY", namesKey: true}, callerReply{status: 400, code: "INVALID_INPUT"}, false},
		{"the code of a pair and another status alone", callerReply{status: 400, code: "INVALID_QUERY"}, callerReply{status: 422, code: "INVALID_QUERY"}, false},
		{"an older row that names no Cache-Control", callerReply{status: 200}, callerReply{status: 200, cacheControl: "private, no-cache"}, true},
		{"a case that names no Cache-Control", callerReply{status: 200, cacheControl: "private, no-cache"}, callerReply{status: 200}, false},
		{"another Cache-Control", callerReply{status: 200, cacheControl: "private, no-store"}, callerReply{status: 200, cacheControl: "private, no-cache"}, false},
		{"a caller who was refused and is let in", callerReply{status: 403, code: "RESTRICTED_MEMBER"}, callerReply{status: 200}, false},
		{"a caller who was let in and is refused", callerReply{status: 200}, callerReply{status: 403, code: "RESTRICTED_MEMBER"}, false},
	} {
		want := map[callerRow]callerAnswer{}
		for _, held := range []struct {
			mount callerMount
			reply callerReply
		}{{entry, row.was}, {mounts[at], row.is}} {
			answer := held.mount.answer(callerServers[0], "restricted")
			answer.Status, answer.Code, answer.NamesKey, answer.CacheControl = held.reply.status, held.reply.code, held.reply.namesKey, held.reply.cacheControl
			want[answer.row()] = answer
		}
		changed := changedCaseAnswers(want, mounts, named)
		if row.moves && len(changed) > 0 {
			t.Errorf("%s is refused: %q", row.name, changed)
		}
		if !row.moves && (len(changed) != 1 || !strings.HasPrefix(changed[0], "DELETE /api/v2/made-up-holds (claim) as restricted, ")) {
			t.Errorf("%s is refused with %q, want the case and the caller named", row.name, changed)
		}
		if unnamed := changedCaseAnswers(want, mounts, nil); (row.was.code != row.is.code || !row.moves) && len(unnamed) != 1 {
			t.Errorf("%s passes with no pair named: %q", row.name, unnamed)
		}
		maps.DeleteFunc(want, func(held callerRow, _ callerAnswer) bool { return held.caseName == "" })
		if alone := changedCaseAnswers(want, mounts, nil); len(alone) > 0 {
			t.Errorf("%s is refused with no answer at the entry's own address to compare it with: %q", row.name, alone)
		}
	}
}
