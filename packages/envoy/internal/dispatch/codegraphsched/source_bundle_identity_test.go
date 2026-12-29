package codegraphsched

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestSourceBundleKeysSeparateSameNameRepositoryIDs(t *testing.T) {
	keys := map[string]bool{}
	for _, id := range []int64{123456789, 987654321} {
		var source Source
		if err := json.Unmarshal(fmt.Appendf(nil, `{"repo":"github.com/example/repo","repositoryId":%d}`, id), &source); err != nil {
			t.Fatal(err)
		}
		request := JobRequest{
			RunID: "6bc80ba9-ba74-46c9-b78b-f024a2b37d97", Attempt: 2, Source: source,
			Target: strings.Repeat("a", 40), Engine: Engine{Hash: strings.Repeat("b", 64)},
		}
		key := SourceBundleObjectName(request)
		if keys[key] {
			t.Errorf("repository ID %d reused the other repository's staged key %q", id, key)
		}
		keys[key] = true
		prefix := fmt.Sprintf("codegraph-source/v1/github.com/example/repo/repositories/%d/%s/2/", id, request.RunID)
		if !strings.HasPrefix(key, prefix) {
			t.Errorf("repository ID %d staged key %q, want identity prefix %q", id, key, prefix)
		}
	}
}
