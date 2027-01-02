package githubapp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestCheckRunsDecodeTypedWithInt64IDs(t *testing.T) {
	t.Parallel()
	body := recordedPageBody(t, "link-pages-1.txt")
	c := objectListing(t, map[string][]byte{"check-runs": body})
	var example struct {
		Runs []struct {
			ID int64 `json:"id"`
		} `json:"check_runs"`
	}
	if err := json.Unmarshal(body, &example); err != nil || len(example.Runs) == 0 {
		t.Fatalf("read check runs fixture: %v", err)
	}
	runs, err := scannedRuns(t.Context(), c, "token", "acme", "widgets", "c0ffee")
	if err != nil || len(runs) != len(example.Runs) || runs[0].GetID() != example.Runs[0].ID || runs[0].App.GetID() == 0 {
		t.Fatalf("typed check runs: %d entries, %v; want the %d recorded, the first with ID %d and its App ID", len(runs), err, len(example.Runs), example.Runs[0].ID)
	}
}

func TestStatusesDecodeTypedWithInt64IDs(t *testing.T) {
	t.Parallel()
	const largeID = int64(9007199254740993)
	body := bytes.Replace(githubtest.ReadFixture(t, "statuses-example.json"), []byte(`"id":1,`), []byte(`"id":9007199254740993,`), 1)
	c := objectListing(t, map[string][]byte{"status": body})
	statuses, err := c.CommitStatuses(t.Context(), "token", "acme", "widgets", "c0ffee", 100, nil)
	if err != nil || len(statuses) != 2 || statuses[0].GetID() != largeID || statuses[0].GetContext() != "continuous-integration/jenkins" {
		t.Fatalf("typed statuses: %+v, %v; want ID %d and its context", statuses, err, largeID)
	}
	empty := objectListing(t, map[string][]byte{"status": githubtest.ReadFixture(t, "statuses-recorded.json")})
	statuses, err = empty.CommitStatuses(t.Context(), "token", "acme", "widgets", "c0ffee", 100, nil)
	if err != nil || len(statuses) != 0 {
		t.Fatalf("recorded combined status: %+v, %v; want no commit statuses", statuses, err)
	}
}

func TestAnObjectWithARenamedFieldFailsItsDecode(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		endpoint string
		body     []byte
		members  []string
		read     func(ctx context.Context, c *Client) error
	}{
		{"check-runs", recordedPageBody(t, "link-pages-1.txt"), []string{"id", "name", "status"}, func(ctx context.Context, c *Client) error {
			_, err := scannedRuns(ctx, c, "token", "acme", "widgets", "c0ffee")
			return err
		}},
		{"status", githubtest.ReadFixture(t, "statuses-example.json"), []string{"id", "context", "state"}, func(ctx context.Context, c *Client) error {
			_, err := c.CommitStatuses(ctx, "token", "acme", "widgets", "c0ffee", 100, nil)
			return err
		}},
	} {
		for _, member := range row.members {
			t.Run(row.endpoint+"/"+member, func(t *testing.T) {
				start := bytes.IndexByte(row.body, '[')
				if start < 0 {
					t.Fatal("fixture has no item array")
				}
				body := append(bytes.Clone(row.body[:start]), bytes.Replace(row.body[start:], []byte(`"`+member+`":`), []byte(`"renamed_`+member+`":`), 1)...)
				if err := row.read(t.Context(), objectListing(t, map[string][]byte{row.endpoint: body})); err == nil || !strings.Contains(err.Error(), "missing "+member) {
					t.Fatalf("read with its %s renamed: %v; want an error naming the missing member", member, err)
				}
			})
		}
	}
}

func recordedPageBody(t *testing.T, fixture string) []byte {
	t.Helper()
	_, _, body := githubtest.ReadHTTPFixture(t, fixture)
	return body
}

func objectListing(t *testing.T, bodies map[string][]byte) *Client {
	t.Helper()
	const path = "/repos/acme/widgets/commits/c0ffee/"
	base := githubtest.Server(t, githubtest.Spec{Token: "token", Handle: func(w http.ResponseWriter, r *http.Request) {
		endpoint, ok := strings.CutPrefix(r.URL.Path, path)
		if !ok || bodies[endpoint] == nil {
			githubtest.Unexpected(t, w, r)
			return
		}
		_, _ = w.Write(bodies[endpoint])
	}})
	return pageTestClient(t, base)
}
