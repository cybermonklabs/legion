package dispatchstack

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// stackBucket is the file-store bucket stack index of a run of stacks stacks uses, "" for a run
// with no file store. A bucket is mutable state every stack would otherwise share, so in a run of
// more than one stack each stack's is a bucket of its own, <bucket>-worker-<index>, made here with
// one PUT to the store the caller started (e2e/harness-pool.ts's stackBucket); a run of one stack
// keeps the caller's own bucket, which it made itself (.github/workflows/dispatch-browser.yaml's
// shard job).
func stackBucket(ctx context.Context, s Settings, index, stacks int) (string, error) {
	if s.FileStoreEndpoint == "" {
		return "", nil
	}
	if stacks == 1 {
		return s.FileStoreBucket, nil
	}
	own := fmt.Sprintf("%s-worker-%d", s.FileStoreBucket, index)
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, s.FileStoreEndpoint+"/"+own, nil)
	if err != nil {
		return "", fmt.Errorf("stack %d's bucket %s: %w", index, own, err)
	}
	response, err := fixtureClient.Do(request)
	if err != nil {
		return "", fmt.Errorf("the file store at %s did not make stack %d's bucket %s: %w", s.FileStoreEndpoint, index, own, err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return "", fmt.Errorf("the file store at %s refused stack %d's bucket %s: %s %s", s.FileStoreEndpoint, index, own, response.Status, strings.TrimSpace(string(body)))
	}
	return own, nil
}
