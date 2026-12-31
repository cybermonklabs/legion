// Package apiform reads and writes the small forms that routes of several subjects share: single
// values of a query or a body, bounds and their refusals, times, and whether a write changes
// anything.
package apiform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"

	"github.com/google/uuid"
)

// QueryInt reads one query parameter as an integer within [min, max]. present is false
// when the caller did not supply the parameter at all; a parameter repeated, not an integer, or
// outside the bound is present with valid false. issue_page.go's parseIssuePage and search.go's
// handler each format their own code and message around a false valid, since the two routes
// disagree on them.
func QueryInt(query url.Values, field string, min, max int) (value int, present, valid bool) {
	values, ok := query[field]
	if !ok {
		return 0, false, false
	}
	parsed, err := strconv.Atoi(values[0])
	if len(values) != 1 || err != nil || parsed < min || parsed > max {
		return 0, true, false
	}
	return parsed, true, true
}

// QueryBool reads one query parameter as true or false, as QueryInt reads one as an
// integer: present is false when the request carried no value the route reads, and a value that
// is neither "true" nor "false" is present with valid false, so each route writes its own code
// and message around it. Four handlers read such a parameter, in three ways: search's
// ?keywords_only= (GET /api/v1/search and GET /api/v1/search/results), the ?keywords_only= of GET
// /api/v1/projects/{key}/related, the ?planned_or_rated= of GET /api/v1/projects/{key}/plans, and
// the /api/v1 document lists' ?include_deleted= (includeDeletedQuery). Every reading is carried
// here rather than one being changed to match another: trim cuts the value's surrounding
// whitespace before it is read, which search does and the related, plans and document-list routes
// do not; readFirst reads the parameter as url.Values.Get does - the first value, however many
// were sent, and a blank one as no value at all - which the related and plans routes do where
// search and the document-list routes refuse a repeated or a blank one.
func QueryBool(query url.Values, field string, trim, readFirst bool) (value, present, valid bool) {
	values, ok := query[field]
	if !ok {
		return false, false, false
	}
	first := values[0]
	if trim {
		first = strings.TrimSpace(first)
	}
	if readFirst {
		if first == "" {
			return false, false, false
		}
	} else if len(values) != 1 {
		return false, true, false
	}
	switch first {
	case "false":
		return false, true, true
	case "true":
		return true, true, true
	}
	return false, true, false
}

// CapExceeded names how far a text field is over its cap so one trim lands:
// "<field> is N characters over the M-character limit (L/M)". Lengths are UTF-16 units
// (text.Units16).
func CapExceeded(field string, length, limit int) *apicode.Refused {
	return apicode.Refuse(apicode.CapExceeded,
		"%s is %d characters over the %d-character limit (%d/%d)", field, length-limit, limit, length, limit)
}

// CountExceeded is CapExceeded for item counts (options, labels), under the code of the
// field it counts.
func CountExceeded(code apicode.Code, field string, count, limit int) *apicode.Refused {
	return apicode.Refuse(code,
		"%s is %d over the %d-item limit (%d/%d)", field, count-limit, limit, count, limit)
}

// IDPathProblem is how a route refuses a path id that names nothing, worded once so every route
// that reads one says the same thing. An ask's, a comment's and a message's id is resolved from
// a prefix before a handler sees it (routeDecl.ID), so their rule is a whole uuid or a prefix of
// one long enough to name a single item. A handoff's and a thread's is not, so theirs is the
// whole uuid it has always been.
func IDPathProblem(kind string) string {
	switch kind {
	case "ask", "comment", "message":
		return kind + " id must be a whole uuid or a unique prefix of 8 characters or more"
	}
	return kind + " id must be a full uuid"
}

func TriState[T any](raw json.RawMessage, null func() *T, parse func(json.RawMessage) (*T, error)) (*T, bool, error) {
	if len(raw) == 0 {
		return nil, false, nil
	}
	if strings.TrimSpace(string(raw)) == "null" {
		if null == nil {
			return nil, true, nil
		}
		return null(), true, nil
	}
	value, err := parse(raw)
	if err != nil {
		return nil, true, err
	}
	return value, true, nil
}

// RefuseAtCut refuses a request at a past time that sends a parameter which the row does not answer
// then, and says why.
func RefuseAtCut(r *http.Request, parameter, reason string) error {
	if _, atCut := asof.CutFrom(r.Context()); !atCut {
		return nil
	}
	return RefuseFormAtCut(r.Context(), r.URL.Query().Has(parameter), parameter, reason)
}

// RefuseFormAtCut refuses a request at a past time that sends a form of a read, a parameter or one
// value of it, which the row does not answer at a past time, and says why.
func RefuseFormAtCut(ctx context.Context, sent bool, form, reason string) error {
	if _, atCut := asof.CutFrom(ctx); !atCut || !sent {
		return nil
	}
	return apicode.Refuse(apicode.AsOfNotServed, "%s: %s; send the request with no %s", form, reason, form)
}

// RefuseThreadPageAtCut is RefuseAtCut for a page of threads.
func RefuseThreadPageAtCut(r *http.Request) error {
	return RefuseAtCut(r, "order", "a page of threads is answered at the present only, so a list at a past time answers no page")
}

// CanonicalUUID says that value is a whole uuid as Dispatch writes one.
func CanonicalUUID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id.String() == value
}
