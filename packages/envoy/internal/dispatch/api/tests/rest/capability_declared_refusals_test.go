//go:build testhooks

package rest_test

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func TestEachRefusalAJudgedRouteDeclaresIsListed(t *testing.T) {
	t.Parallel()
	const path = "packages/envoy/internal/dispatch/api/testdata/judged-refusals.txt"
	data, err := os.ReadFile("../../testdata/judged-refusals.txt")
	if err != nil {
		t.Fatal(err)
	}
	const (
		separator = " | "
		noReason  = "<why the check cannot know it>"
		// The lines of the first record have no mark. This number only falls, so that no new line joins them.
		unmarkedLines = 586
	)
	unmarked := 0
	listed := map[string]bool{}
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSuffix(line, "\n")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.SplitN(line, separator, 4)
		if len(fields) == 4 {
			reason, atCall := strings.CutPrefix(fields[3], "at-call: ")
			reason = strings.TrimSpace(reason)
			if fields[3] != "judged" && (!atCall || reason == "" || reason == noReason) {
				t.Errorf("%s marks a line %q; want judged, or at-call: with the reason: %s", path, fields[3], line)
			}
			fields = fields[:3]
		} else {
			unmarked++
		}
		listed[strings.Join(fields, separator)] = true
	}
	if unmarked != unmarkedLines {
		t.Errorf("%s holds %d lines without a mark, want %d. Give each new line a mark. Where such a line got a mark or went, lower unmarkedLines.", path, unmarked, unmarkedLines)
	}
	missing := maps.Clone(core.JudgedRoutesForTest)
	if len(missing) == 0 {
		t.Fatal("no route has a capability judge")
	}
	for _, route := range apptest.Table(false) {
		name := route.Method + " " + route.Pattern
		if _, judged := core.JudgedRoutesForTest[name]; !judged {
			continue
		}
		delete(missing, name)
		for _, refusal := range route.Refusals {
			line := strings.Join([]string{name, refusal.Condition.String(), refusal.Code.Name()}, separator)
			if listed[line] {
				continue
			}
			t.Errorf(`%[1]s declares the refusal %[2]q with the code %[3]s, and %[4]s does not list it.
A capability check answers for this route before the call, so it can now say "allowed" where the call refuses. Do one of these:
- Make the route's judge (core.DeclareCapabilityJudge) apply the rule through the function that the call uses, and add this line:
%[5]s | judged
- Where the check cannot know the refusal before the call, add this line with the reason:
%[5]s | at-call: %[6]s`, name, refusal.Condition, refusal.Code.Name(), path, line, noReason)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(missing)) {
		t.Errorf("%s has a capability judge, and the route table does not hold it, so its refusals were not read", name)
	}
}
