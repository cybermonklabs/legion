//go:build testhooks

package routes_test

import (
	"maps"
	"strings"
	"testing"
)

func TestADocumentsFinalAddressAnswersEveryCallerAsTheAddressItReplaces(t *testing.T) {
	t.Parallel()
	table := readCallerAnswers(t)
	answersOf := func(route string) map[string]map[string]string {
		method, pattern, _ := strings.Cut(route, " ")
		byServer := map[string]map[string]string{}
		for _, mount := range table.Mounts {
			if mount.Method == method && mount.Pattern == pattern {
				byServer["hooks "+mount.Hooks+", projects "+mount.Projects] = mount.Answers
			}
		}
		return byServer
	}
	for final, replaced := range map[string]string{
		"PATCH /api/v2/documents/{id}":  "PATCH /api/v2/artifacts/{id}",
		"DELETE /api/v2/documents/{id}": "DELETE /api/v2/artifacts/{id}",
	} {
		t.Run(final, func(t *testing.T) {
			t.Parallel()
			was, is := answersOf(replaced), answersOf(final)
			if len(was) == 0 {
				t.Fatalf("the table holds no answer of %s", replaced)
			}
			if !maps.EqualFunc(was, is, maps.Equal[map[string]string, map[string]string]) {
				t.Errorf("%s answers its callers %v, want the answers of %s: %v", final, is, replaced, was)
			}
		})
	}
}
