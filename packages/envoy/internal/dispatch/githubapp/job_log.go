package githubapp

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

// JobLogTimeout bounds one read of a job's log from storage, which can be tens of megabytes.
const JobLogTimeout = 2 * time.Minute

const jobLogStorageEndpoint = "GET <job log storage>"

// JobLog reads the log of job jobID of owner/repo (`GET /repos/{owner}/{repo}/actions/jobs/{job_id}/logs`):
// GitHub answers a redirect to the log's storage, which is asked with no credential, and visit reads
// the log's text, at most limit bytes, within JobLogTimeout. It answers 200 once visit has read the
// whole log. An answer GitHub gives other than the redirect is returned as GitHub gave it, with
// visit not called, for the caller to judge (CheckResponse). A log past limit is a
// ResponseTooLargeError, after visit has read its first limit bytes where storage did not state its
// length.
func (c *Client) JobLog(ctx context.Context, token, owner, repo string, jobID, limit int64, visit func(io.Reader) error) ([]byte, int, http.Header, error) {
	what := fmt.Sprintf("the log of job %d of %s/%s", jobID, owner, repo)
	location, body, status, header, err := c.storageRedirect(ctx, token, RepoPath(owner, repo)+"/actions/jobs/"+strconv.FormatInt(jobID, 10)+"/logs", "log", what)
	if location == "" {
		return body, status, header, err
	}
	header, err = c.visitStorage(ctx, what, location, jobLogStorageEndpoint, limit, JobLogTimeout, func(_ *http.Response, read io.Reader) error {
		return visit(read)
	})
	if err != nil {
		return nil, 0, nil, err
	}
	return nil, http.StatusOK, header, nil
}
