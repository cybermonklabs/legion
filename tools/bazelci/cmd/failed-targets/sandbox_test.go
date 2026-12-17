package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// The bot lets a group land on a failure no member reaches only where the failed test's result
// depends on its declared inputs alone. A test that ran outside Bazel's sandbox (no-sandbox or
// local tags, or the rule's local = True), could reach the network (requires-network) or used a
// server the job's tests share (job-service=<service>) can fail from a state no input shows: the
// file keeps the target, so a member whose change reaches it still leaves, but it is not complete.
// The file is version 2, whose complete holds these limits.
func TestFailedInputsKeepsTestsThatCanReadUndeclaredStateIncomplete(t *testing.T) {
	for _, tc := range []struct {
		tags     []string
		local    bool
		complete bool
	}{
		{[]string{}, false, true},
		{[]string{"block-network", "external-x"}, false, true},
		{[]string{"no-sandbox", "external"}, false, false},
		{[]string{"local"}, false, false},
		{[]string{}, true, false},
		{[]string{"requires-network"}, false, false},
		{[]string{"external", "requires-network", "job-service=postgres_pg_stat"}, false, false},
		{[]string{"job-service=postgres"}, false, false},
	} {
		t.Run(fmt.Sprintf("%s local=%t", strings.Join(tc.tags, ","), tc.local), func(t *testing.T) {
			f := newWriterFixture(t, "failure", "//:fail_test\n")
			tags, err := json.Marshal(tc.tags)
			if err != nil {
				t.Fatal(err)
			}
			writerGraph(t, f,
				`{"type":"RULE","rule":{"name":"//:fail_test","ruleClass":"sh_test","location":"/ws/BUILD.bazel:1:1","ruleInput":["//:fail_test.sh"],"attribute":[{"name":"tags","stringListValue":`+string(tags)+`},{"name":"local","type":"BOOLEAN","intValue":`+map[bool]string{false: "0", true: "1"}[tc.local]+`,"booleanValue":`+fmt.Sprint(tc.local)+`}]}}`,
				`{"type":"SOURCE_FILE","sourceFile":{"name":"//:fail_test.sh"}}`)
			got := f.requireRun(t)
			target := requireFailure(t, got, "//:fail_test", "FAILED")
			if got.Version != 2 || got.Complete != tc.complete || len(target.Inputs) == 0 {
				t.Fatalf("tags %v local=%t: version %d complete=%t inputs %v (%s); want version 2 complete=%t with the target's inputs", tc.tags, tc.local, got.Version, got.Complete, target.Inputs, got.Reason, tc.complete)
			}
			if !tc.complete && !strings.Contains(got.Reason, "//:fail_test") {
				t.Fatalf("reason %q names no target", got.Reason)
			}
		})
	}
}
