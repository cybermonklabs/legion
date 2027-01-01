package cievents

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

// The body of a status repair answer keeps these bytes: the five members in name order, the state
// lower-cased, a text GitHub gives as null or leaves out as null, and no status as an empty list.
func TestAStatusRepairAnswerKeepsItsBytes(t *testing.T) {
	t.Parallel()
	context := func(members string) string {
		return `{"data":{"repository":{"object":{"status":{"context":{` + members + `}}}}}}`
	}
	for _, row := range []struct{ name, answer, want string }{
		{"every member", statusContextAnswer("ci/marked"), `{"statuses":[{"context":"ci/marked","created_at":"2026-12-19T10:00:00Z",` +
			`"description":"2 failed","state":"failure","target_url":"https://ci.example/1"}]}`},
		{"null texts", context(`"context":"ci/a","state":"PENDING","createdAt":"2026-12-20T00:00:00Z","description":null,"targetUrl":null`),
			`{"statuses":[{"context":"ci/a","created_at":"2026-12-20T00:00:00Z","description":null,"state":"pending","target_url":null}]}`},
		{"empty and escaped texts", context(`"context":"ci/<a>","state":"SUCCESS","createdAt":"2026-12-20T00:00:00Z","description":"","targetUrl":"https://ci.example/?a=1&b=2"`),
			`{"statuses":[{"context":"ci/\u003ca\u003e","created_at":"2026-12-20T00:00:00Z","description":"","state":"success",` +
				`"target_url":"https://ci.example/?a=1\u0026b=2"}]}`},
		{"no members", context(``), `{"statuses":[{"context":"","created_at":"","description":null,"state":"","target_url":null}]}`},
		{"no such context", statusContextAnswer(""), `{"statuses":[]}`},
		{"no data", `{}`, `{"statuses":[]}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			statuses, err := statusContextAsList([]byte(row.answer))
			if err != nil {
				t.Fatal(err)
			}
			if got := string(contracts.StatusListAnswerBody(statuses)); got != row.want {
				t.Errorf("the answer's body = %s\nwant %s", got, row.want)
			}
		})
	}
}

// A status delivery's payload is read as it was: each number is the float64 it decodes to, so a
// repository id is cut to its whole part and may be negative, a string is no repository id, a
// body_omitted of any value is a marker, and a payload with a number past float64 anywhere is an
// error, a marker's among them.
func TestAStatusPayloadIsReadAsItsJSONValues(t *testing.T) {
	t.Parallel()
	const (
		delivery = `"sha":"abcdef","context":"ci/a","state":"PENDING","created_at":"2026-12-20T00:00:00Z"`
		marker   = `"repository":"acme/widgets","object_name":"ci/a","head_sha":"abcdef"`
	)
	for _, row := range []struct {
		name, payload, repo, statusID, problem string
		repoID                                 int64
		marker                                 bool
	}{
		{name: "rounded ids", payload: `{` + delivery + `,"id":9007199254740993,"repository":{"full_name":"acme/widgets","id":9007199254740993}}`,
			repo: "acme/widgets", statusID: "9007199254740992", repoID: 9007199254740992},
		{name: "a fractional repository id", payload: `{` + delivery + `,"repository":{"full_name":"acme/widgets","id":17.75}}`, repo: "acme/widgets", repoID: 17},
		{name: "a negative repository id", payload: `{` + delivery + `,"repository":{"full_name":"acme/widgets","id":-17}}`, repo: "acme/widgets", repoID: -17},
		{name: "a textual repository id", payload: `{` + delivery + `,"repository":{"full_name":"acme/widgets","id":"17"}}`, repo: "acme/widgets"},
		{name: "a null repository", payload: `{` + delivery + `,"repository":null}`, repo: "unknown/unknown"},
		{name: "a repository key in another case", payload: `{` + delivery + `,"Repository":{"full_name":"acme/widgets","id":17}}`, repo: "unknown/unknown"},
		{name: "a repeated repository", payload: `{` + delivery + `,"repository":{"full_name":"acme/widgets","id":17},"repository":{"full_name":"acme/widgets"}}`,
			repo: "acme/widgets"},
		{name: "texts of another type", payload: `{` + delivery + `,"target_url":17,"description":false}`, repo: "unknown/unknown"},
		{name: "a fractional status id", payload: `{` + delivery + `,"id":1.5}`, problem: `the status id "1.5": `},
		{name: "no context", payload: `{"sha":"abcdef","context":17}`, problem: "the delivery names no context or no commit"},
		{name: "null", payload: `null`, problem: "the delivery names no context or no commit"},
		{name: "an array", payload: `[]`, problem: "decode the payload: json: cannot unmarshal array into Go value of type map[string]interface {}"},
		{name: "cut short", payload: `{`, problem: "decode the payload: unexpected end of JSON input"},
		{name: "a number past float64", payload: `{` + delivery + `,"unread":1e400}`, problem: "decode the payload: json: cannot unmarshal number 1e400 into Go struct field .unread of type float64"},
		{name: "a marker", payload: `{"body_omitted":"too large",` + marker + `}`, repo: "acme/widgets", marker: true},
		{name: "a null marker", payload: `{"body_omitted":null,` + marker + `}`, repo: "acme/widgets", marker: true},
		{name: "a false marker", payload: `{"body_omitted":false,` + marker + `}`, repo: "acme/widgets", marker: true},
		{name: "a marker key in another case", payload: `{"Body_Omitted":true,` + marker + `}`, problem: "the delivery names no context or no commit"},
		{name: "a marker with a delivery's members", payload: `{"body_omitted":true,` + marker + `,"sha":"other","context":"ci/b"}`, repo: "acme/widgets", marker: true},
		{name: "a marker with a number past float64", payload: `{"body_omitted":true,` + marker + `,"unread":1e400}`,
			problem: "decode the payload: json: cannot unmarshal number 1e400 into Go struct field .unread of type float64"},
		{name: "a marker of an object repository", payload: `{"body_omitted":true,"repository":{},"object_name":"ci/a","head_sha":"abcdef"}`,
			problem: "decode the marker: json: cannot unmarshal object into Go struct field .repository of type string"},
		{name: "a marker with no commit", payload: `{"body_omitted":true,"repository":"acme/widgets","object_name":"ci/a"}`,
			problem: `the marker names context "ci/a" at "" of "acme/widgets"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := incomingStatusOf(Message{Envelope: contracts.Envelope{Payload: row.payload}})
			if row.problem != "" {
				if err == nil || !strings.HasPrefix(err.Error(), row.problem) {
					t.Fatalf("error = %v, want one that starts %q", err, row.problem)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.repo != row.repo || got.repoID != row.repoID || got.sha != "abcdef" || got.context != "ci/a" || got.marker != row.marker {
				t.Errorf("read %+v, want context ci/a at abcdef of %s, repository id %d, marker %t", got, row.repo, row.repoID, row.marker)
			}
			state, held := got.newest()
			if held == row.marker {
				t.Fatalf("read a status: %t, want one only of a delivery", held)
			}
			if row.marker {
				return
			}
			statusID := ""
			if state.StatusID != nil {
				statusID = strconv.FormatInt(*state.StatusID, 10)
			}
			if *state.State != "pending" || !state.CreatedAt.Equal(time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)) || statusID != row.statusID ||
				state.TargetURL != "" || state.Description != "" {
				t.Errorf("status = %s %s, id %q, url %q, description %q; want pending 2026-12-20, id %q and no texts",
					*state.State, state.CreatedAt, statusID, state.TargetURL, state.Description, row.statusID)
			}
		})
	}
}
