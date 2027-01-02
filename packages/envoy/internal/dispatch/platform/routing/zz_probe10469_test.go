//go:build testhooks

package routing

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

type ProbeFilters struct {
	Ask          Optional[string]    `query:"ask"`
	Artifact     Optional[string]    `query:"artifact"`
	Issue        Optional[string]    `query:"issue"`
	Type         []string                    `query:"type,explode" enum:"answer,decline,review"`
	Project      []string                    `query:"project,explode"`
	ThroughToken Optional[bool]      `query:"through_token"`
	TokenName    Optional[string]    `query:"token_name"`
	From         Optional[time.Time] `query:"from"`
}

type probeInput struct {
	Chain
	ProbeFilters
	Sort  string `query:"sort" enum:"created_at,-created_at,event_seq,-event_seq" default:"-created_at"`
	Limit int    `query:"limit" minimum:"0" maximum:"200" default:"50"`
}

type ProbeOneArtifact struct {
	Artifact string `query:"artifact" required:"true"`
}

type probeRequired struct {
	Chain
	ProbeOneArtifact
	Limit int `query:"limit" minimum:"0" maximum:"200" default:"50"`
}

type probeOutput struct {
	Body struct {
		Read string `json:"read"`
	}
}

func probeRead(text string) *probeOutput {
	output := &probeOutput{}
	output.Body.Read = strings.TrimSpace(text)
	return output
}

func probeTold(in *probeInput) string {
	text := ""
	for _, filter := range []struct {
		key   string
		value Optional[string]
	}{{"ask", in.Ask}, {"artifact", in.Artifact}, {"issue", in.Issue}, {"token_name", in.TokenName}} {
		if filter.value.Set {
			text += fmt.Sprintf(" %s=%s", filter.key, filter.value.Value)
		}
	}
	if in.Type != nil {
		text += fmt.Sprintf(" type=%q", in.Type)
	}
	if in.Project != nil {
		text += fmt.Sprintf(" project=%q", in.Project)
	}
	if in.ThroughToken.Set {
		text += fmt.Sprintf(" through_token=%t", in.ThroughToken.Value)
	}
	if in.From.Set {
		text += " from=" + in.From.Value.UTC().Format(time.RFC3339Nano)
	}
	if in.Sort != "-created_at" {
		text += " sort=" + in.Sort
	}
	if in.Limit != 50 {
		text += fmt.Sprintf(" limit=%d", in.Limit)
	}
	return text
}

var probePlace = regexp.MustCompile(`(?:^|\W)query\.([A-Za-z_]+)`)

// probeKey is the key that a refusal names: its member input, or the place that Huma gives.
func probeKey(t *testing.T, body []byte) string {
	t.Helper()
	var refusal struct{ Input, Error, Code string }
	if err := json.Unmarshal(body, &refusal); err != nil {
		t.Fatalf("the refusal is %s: %v", body, err)
	}
	t.Logf("%s | %s | %s", refusal.Code, refusal.Input, refusal.Error)
	if refusal.Input != "" {
		return refusal.Input
	}
	if place := probePlace.FindStringSubmatch(refusal.Error); place != nil {
		return place[1]
	}
	return strings.Fields(refusal.Error + " -")[0]
}

func TestABadQueryIsRefusedByItsKey(t *testing.T) {
	policy := Policy{Versions: OnlyV2, List: ListBounds{Default: 50, Max: 200, Counts: true}}
	mux := serveRead(t, false,
		Bind(Operation[probeInput, probeOutput]{Huma: huma.Operation{Method: http.MethodGet, Path: "/list"}, Policy: policy},
			func(_ context.Context, in *probeInput) (*probeOutput, error) { return probeRead(probeTold(in)), nil }, Hooks{}),
		Bind(Operation[probeRequired, probeOutput]{Huma: huma.Operation{Method: http.MethodGet, Path: "/required"}, Policy: policy},
			func(_ context.Context, in *probeRequired) (*probeOutput, error) { return probeRead("artifact=" + in.Artifact), nil }, Hooks{}))
	const anyKey = "any"
	for _, test := range []struct{ query, reads, refuses string }{
		{query: "list?artifact=a&nope=1", refuses: "nope"},
		{query: "list?artifact=a&Limit=3", refuses: "Limit"},
		{query: "list?limit=abc&nope=1", refuses: "nope"},

		{query: "list?artifact=a&artifact=b", refuses: "artifact"},
		{query: "list?artifact=a&artifact=a", refuses: "artifact"},
		{query: "list?limit=3&limit=4", refuses: "limit"},
		{query: "list?sort=created_at&sort=event_seq", refuses: "sort"},
		{query: "list?through_token=true&through_token=false", refuses: "through_token"},
		{query: "list?from=2026-12-31T10:00:00Z&from=2026-12-30T10:00:00Z", refuses: "from"},
		{query: "list?type=answer&type=review", reads: `type=["answer" "review"]`},
		{query: "list?project=A&project=B", reads: `project=["A" "B"]`},

		{query: "list?artifact=", refuses: "artifact"},
		{query: "list?issue=", refuses: "issue"},
		{query: "list?token_name=", refuses: "token_name"},
		{query: "list?limit=", refuses: "limit"},
		{query: "list?sort=", refuses: "sort"},
		{query: "list?from=", refuses: "from"},
		{query: "list?through_token=", refuses: "through_token"},
		{query: "list?type=", refuses: "type"},
		{query: "list?project=", refuses: "project"},
		{query: "list?project=A&project=", refuses: "project"},
		{query: "list?artifact", refuses: "artifact"},
		{query: "list?limit", refuses: "limit"},

		{query: "list?from=yesterday", refuses: "from"},
		{query: "list?from=2026-12-31", refuses: "from"},
		{query: "list?from=2026-12-31T10:00:00", refuses: "from"},
		{query: "list?from=2026-02-30T10:00:00Z", refuses: "from"},
		{query: "list?from=2026-12-31T10:00:00+01:00", refuses: "from"},
		{query: "list?from=2026-12-31T10:00:00%2B01:00", reads: "from=2026-12-31T09:00:00Z"},
		{query: "list?from=2026-12-31T10:00:00.123456Z", reads: "from=2026-12-31T10:00:00.123456Z"},
		{query: "list?from=0001-01-01T00:00:00Z", reads: "from=0001-01-01T00:00:00Z"},

		{query: "list?limit=0", reads: "limit=0"},
		{query: "list?limit=200", reads: "limit=200"},
		{query: "list?limit=-1", refuses: "limit"},
		{query: "list?limit=201", refuses: "limit"},
		{query: "list?limit=abc", refuses: "limit"},
		{query: "list?limit=1.5", refuses: "limit"},
		{query: "list?limit=99999999999999999999", refuses: "limit"},

		{query: "list?through_token=true", reads: "through_token=true"},
		{query: "list?through_token=false", reads: "through_token=false"},
		{query: "list?through_token=1", refuses: "through_token"},
		{query: "list?through_token=TRUE", refuses: "through_token"},
		{query: "list?through_token=perhaps", refuses: "through_token"},

		{query: "list?sort=-event_seq", reads: "sort=-event_seq"},
		{query: "list?sort=name", refuses: "sort"},
		{query: "list?sort=Created_at", refuses: "sort"},
		{query: "list?type=other", refuses: "type"},
		{query: "list?type=answer&type=other", refuses: "type"},
		{query: "list?type=answer,review", refuses: "type"},

		{query: "list?artifact=not-an-id", reads: "artifact=not-an-id"},
		{query: "list?artifact=%00", refuses: "artifact"},
		{query: "list?artifact=%ff", refuses: "artifact"},
		{query: "list?artifact=%zz", refuses: anyKey},
		{query: "list?artifact=a&limit=%zz", refuses: anyKey},
		{query: "list?artifact=a;limit=3", refuses: anyKey},

		{query: "list?", reads: ""},
		{query: "required?artifact=a", reads: "artifact=a"},
		{query: "required?", refuses: "artifact"},
		{query: "required?limit=3", refuses: "artifact"},
		{query: "required?artifact=", refuses: "artifact"},
		{query: "required?artifact", refuses: "artifact"},
	} {
		path, query, _ := strings.Cut(test.query, "?")
		request := httptest.NewRequest(http.MethodGet, "/api/v2/"+path, nil)
		request.URL.RawQuery = query
		answer := httptest.NewRecorder()
		mux.ServeHTTP(answer, request)
		if answer.Code == http.StatusOK {
			var body struct{ Read string }
			if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if test.refuses != "" {
				t.Errorf("%s is read as %q, want a refusal that names %s", test.query, body.Read, test.refuses)
			} else if body.Read != test.reads {
				t.Errorf("%s is read as %q, want %q", test.query, body.Read, test.reads)
			}
			continue
		}
		named := probeKey(t, answer.Body.Bytes())
		if test.refuses == "" {
			t.Errorf("%s is refused: %d %s, want it read as %q", test.query, answer.Code, answer.Body, test.reads)
		} else if test.refuses != anyKey && named != test.refuses {
			t.Errorf("%s is refused by the key %q, want %s: %s", test.query, named, test.refuses, answer.Body)
		}
	}
}
