package cireconcile

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/google/go-github/v93/github"

	"github.com/sjawhar/envoy/internal/contracts"
)

// A check run or check suite GitHub's REST listing answers, decoded as go-github's typed value,
// maps to the observation the same object maps to as a webhook carries it
// (contracts.GithubCIObservation): both end in contracts.NormalizeCIObservation. The rows cover
// each field either mapping reads: a run's suite, its name past the CI store's cap, an unfinished
// run timed by its start and a run naming no suite or App, and a suite listing no pull request,
// listing one, and carrying no list.
func TestAListedCheckAndItsWebhookObjectMapToOneObservation(t *testing.T) {
	t.Parallel()
	const sha = "89abcdef0123456789abcdef0123456789abcdef"
	long := strings.Repeat("n", 3000) + "/unit"
	runs := map[string]string{
		"a finished run of a suite with a long name": fmt.Sprintf(`{"id": 129499110301, "name": %q, "head_sha": %q,
			"status": "completed", "conclusion": "failure", "html_url": "https://github.com/acme/widgets/runs/129499110301",
			"started_at": "2026-11-17T04:59:00Z", "completed_at": "2026-11-17T05:00:00Z",
			"app": {"id": 15368, "slug": "github-actions"}, "check_suite": {"id": 900}}`, long, sha),
		"an unfinished run": fmt.Sprintf(`{"id": 129499110302, "name": "lint", "head_sha": %q, "status": "in_progress",
			"conclusion": null, "started_at": "2026-11-17T04:59:30Z", "completed_at": null,
			"app": {"id": 900}, "check_suite": {"id": 901}}`, sha),
		"a run naming no suite and no App": fmt.Sprintf(`{"id": 7, "name": "merge-window", "head_sha": %q, "status": "queued"}`, sha),
	}
	for name, encoded := range runs {
		var typed github.CheckRun
		var object map[string]any
		if err := json.Unmarshal([]byte(encoded), &typed); err != nil {
			t.Fatalf("%s: decode the typed run: %v", name, err)
		}
		if err := json.Unmarshal([]byte(encoded), &object); err != nil {
			t.Fatalf("%s: decode the webhook's run: %v", name, err)
		}
		listed, listedOK := githubCheckRunObservation(&typed, "acme", "widgets", "7")
		carried, carriedOK := contracts.GithubCIObservation("check_run", object, "acme", "widgets", "7")
		if !listedOK || !carriedOK || listed != carried {
			t.Errorf("%s: the listed run maps to %+v (%v), the webhook's to %+v (%v); want one observation", name, listed, listedOK, carried, carriedOK)
		}
	}
	suites := map[string]string{
		"a fork's suite, listing no pull request": fmt.Sprintf(`{"id": 125398687191, "head_sha": %q, "status": "completed",
			"conclusion": "action_required", "updated_at": "2026-11-30T05:32:05Z", "app": {"id": 15368}, "pull_requests": []}`, sha),
		"a suite listing its pull request": fmt.Sprintf(`{"id": 125398687192, "head_sha": %q, "status": "in_progress",
			"conclusion": null, "updated_at": "2026-11-30T05:32:06Z", "app": {"id": 15368}, "pull_requests": [{"number": 7}]}`, sha),
		"a suite with no pull request list": fmt.Sprintf(`{"id": 125398687193, "head_sha": %q, "status": "queued", "updated_at": "2026-11-30T05:32:07Z"}`, sha),
	}
	for name, encoded := range suites {
		var typed github.CheckSuite
		var object map[string]any
		if err := json.Unmarshal([]byte(encoded), &typed); err != nil {
			t.Fatalf("%s: decode the typed suite: %v", name, err)
		}
		if err := json.Unmarshal([]byte(encoded), &object); err != nil {
			t.Fatalf("%s: decode the webhook's suite: %v", name, err)
		}
		listed, listedOK := githubCheckSuiteObservation(&typed, "acme", "widgets", "7")
		carried, carriedOK := contracts.GithubCIObservation("check_suite", object, "acme", "widgets", "7")
		if !listedOK || !carriedOK || listed != carried {
			t.Errorf("%s: the listed suite maps to %+v (%v), the webhook's to %+v (%v); want one observation", name, listed, listedOK, carried, carriedOK)
		}
	}
}
