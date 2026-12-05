package api

// route_sweep_hidden_rows_test.go is the sweep's comparison of hidden rows: for every
// GET mount of both versions, the whole answer to each of the five readers is the same on
// sweep-stripped (sweep-full with TGT's rows and the items no reader may read deleted as the owner)
// and on sweep-full, with the clock, upstream fakes and every other value held fixed; for alice,
// who may read the hidden rows, each named family's counted or ordered field differs between the
// two worlds; and each GET whose answer reads no row of the fixture is listed in
// hiddenRowsIndependent and answers success and the same bytes in both worlds.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// hiddenRowsIndependent is each GET mount of a deployment whose answer reads no row of the hidden
// fixture, with the code that shows why: it answers success and the same bytes in sweep-stripped and
// sweep-full for alice. Every other GET of the fixture has the sweep's positive control
// (sweepJudge.control) or one of the named-family difference checks below.
var hiddenRowsIndependent = func() map[string]string {
	const (
		index     = "routeIndex (routes_index.go) builds the route index in memory from the route table and reads no row"
		blocks    = "getBlockSchema returns the document package's constant block schema and reads no row"
		limits    = "getLimits / getLimitsV2 (limits.go) return compile-time limit constants and read no row"
		textModel = "getGoingCapability checks Deps.Answerer in memory and reads no row"
		catalogue = "buildGoingCatalogue (going_catalogue.go) builds the action catalogue in memory from the route table and reads no row"
		newIssue  = "getNewIssueSettings returns the deployment's in-memory new-issue settings and reads no row"
		caller    = "whoami (issue_assignee.go) answers the caller resolved from the request credential and reads no row"
		broker    = "agentSecretsRelay relays to Deps.AgentSecretsURL; Dispatch stores no row of its answer"
		people    = "listUsers / listUsersV2 (issue_assignee.go, v2_misc.go) read people (store.RowSecurityNone), identity seeded in sweep-visible and unchanged by the hidden rows"
		groups    = "access.ListGroups reads deployment groups and members, not the projects that list them"
		members   = "access.ListMembers reads deployment identities, not their project grants"
		builds    = "getDashboardBuilds reads dashboard_builds (store.RowSecurityNone), server machinery holding no fixture row"
		reconcile = "listCIReconcilePasses reads ci_reconcile_passes (store.RowSecurityNone), server machinery holding no fixture row"
		delivery  = "getDeliverySettings (delivery.GetSettings) reads the single delivery_settings row (store.RowSecurityNone), a deployment setting unchanged by the hidden rows"
	)
	return map[string]string{
		"GET /api/v1":                            index,
		"GET /api/v2":                            index,
		"GET /api/v1/schema/blocks":              blocks,
		"GET /api/v2/block-schema":               blocks,
		"GET /api/v1/limits":                     limits,
		"GET /api/v2/limit-set":                  limits,
		"GET /api/v1/going/capability":           textModel,
		"GET /api/v2/settings/text-model":        textModel,
		"GET /api/v1/going/catalogue":            catalogue,
		"GET /api/v2/going-actions":              catalogue,
		"GET /api/v1/settings/new-issue":         newIssue,
		"GET /api/v2/settings/new-issue":         newIssue,
		"GET /api/v1/whoami":                     caller,
		"GET /api/v2/me":                         caller,
		"GET /api/v1/credential-grants":          broker,
		"GET /api/v2/credential-grants":          broker,
		"GET /api/v1/credential-requests":        broker,
		"GET /api/v2/credential-requests":        broker,
		"GET /api/v1/credentials/capabilities":   broker,
		"GET /api/v2/settings/credential-broker": broker,
		"GET /api/v1/machine-logins":             broker,
		"GET /api/v2/machine-logins":             broker,
		"GET /api/v1/signins":                    broker,
		"GET /api/v2/me/signins":                 broker,
		"GET /api/v1/users":                      people,
		"GET /api/v2/users":                      people,
		"GET /api/v1/access-groups":              groups,
		"GET /api/v2/access-groups":              groups,
		"GET /api/v1/members":                    members,
		"GET /api/v2/members":                    members,
		"GET /api/v1/dashboard/builds":           builds,
		"GET /api/v2/dashboard-builds":           builds,
		"GET /api/v1/ci-reconcile/passes":        reconcile,
		"GET /api/v2/ci-reconcile-passes":        reconcile,
		"GET /api/v1/settings/delivery":          delivery,
		"GET /api/v2/settings/delivery":          delivery,
	}
}()

// sweepUncomparedHeaders is each canonical header name sweepUncompared leaves out of answer
// comparisons ("header <Name>"): Date and the named validators.
var sweepUncomparedHeaders = func() map[string]bool {
	headers := map[string]bool{}
	for _, field := range sweepUncompared {
		if name, ok := strings.CutPrefix(field.path, "header "); ok {
			headers[http.CanonicalHeaderKey(name)] = true
		}
	}
	return headers
}()

// sweepComparableWith returns body with each member sweepUncompared leaves out and each extra
// member in extraBlanked blanked, re-encoded, or body itself where it is no JSON.
func sweepComparableWith(body []byte, extraBlanked map[string]bool) []byte {
	if len(extraBlanked) == 0 {
		return sweepComparable(body)
	}
	var decoded any
	if err := json.Unmarshal(body, &decoded); err != nil {
		return body
	}
	var blank func(value any) any
	blank = func(value any) any {
		switch typed := value.(type) {
		case map[string]any:
			for member, inner := range typed {
				if sweepUncomparedMembers[member] || extraBlanked[member] {
					typed[member] = "<uncompared>"
					continue
				}
				typed[member] = blank(inner)
			}
		case []any:
			for at, inner := range typed {
				typed[at] = blank(inner)
			}
		}
		return value
	}
	encoded, err := json.Marshal(blank(decoded))
	if err != nil {
		return body
	}
	return encoded
}

// compareHiddenRowAnswers answers "" when stripped and full have the same status, the same headers
// (all but Date and the validators sweepUncompared names) and the same body with array order kept
// and only sweepUncompared's paths (plus any mount-scoped residual in extraBlanked) blanked; else a
// description of what differs.
func compareHiddenRowAnswers(stripped, full *httptest.ResponseRecorder, extraBlanked map[string]bool) string {
	if stripped.Code != full.Code {
		return fmt.Sprintf("status differs: stripped=%d (%s) full=%d (%s)",
			stripped.Code, cutBody(stripped.Body.String()), full.Code, cutBody(full.Body.String()))
	}
	stripHeaders := comparableHeaders(stripped.Header())
	fullHeaders := comparableHeaders(full.Header())
	if !maps.EqualFunc(stripHeaders, fullHeaders, slices.Equal) {
		return fmt.Sprintf("headers differ: stripped=%v full=%v", stripHeaders, fullHeaders)
	}
	stripBody := sweepComparableWith(stripped.Body.Bytes(), extraBlanked)
	fullBody := sweepComparableWith(full.Body.Bytes(), extraBlanked)
	if !bytes.Equal(stripBody, fullBody) {
		if path := firstJSONDiff(stripBody, fullBody); path != "" {
			return fmt.Sprintf("body differs at %s", path)
		}
		return fmt.Sprintf("body differs:\n  stripped: %s\n  full:     %s", cutBody(string(stripBody)), cutBody(string(fullBody)))
	}
	return ""
}

func firstJSONDiff(a, b []byte) string {
	var va, vb any
	if json.Unmarshal(a, &va) != nil || json.Unmarshal(b, &vb) != nil {
		return ""
	}
	var diffs []string
	collectJSONDiffs("$", va, vb, &diffs, 5)
	return strings.Join(diffs, "; ")
}

func collectJSONDiffs(path string, a, b any, diffs *[]string, limit int) {
	if len(*diffs) >= limit {
		return
	}
	switch ta := a.(type) {
	case map[string]any:
		tb, ok := b.(map[string]any)
		if !ok {
			*diffs = append(*diffs, fmt.Sprintf("%s: visible=%T(%v) full=%T(%v)", path, a, a, b, b))
			return
		}
		keys := map[string]bool{}
		for k := range ta {
			keys[k] = true
		}
		for k := range tb {
			keys[k] = true
		}
		for _, k := range slices.Sorted(maps.Keys(keys)) {
			if len(*diffs) >= limit {
				return
			}
			va, oka := ta[k]
			vb, okb := tb[k]
			if oka != okb {
				*diffs = append(*diffs, fmt.Sprintf("%s.%s: visible_present=%v(%v) full_present=%v(%v)", path, k, oka, va, okb, vb))
				continue
			}
			collectJSONDiffs(path+"."+k, va, vb, diffs, limit)
		}
	case []any:
		tb, ok := b.([]any)
		if !ok {
			*diffs = append(*diffs, fmt.Sprintf("%s: visible=%T full=%T", path, a, b))
			return
		}
		if len(ta) != len(tb) {
			*diffs = append(*diffs, fmt.Sprintf("%s: len visible=%d full=%d", path, len(ta), len(tb)))
			return
		}
		for i := range ta {
			if len(*diffs) >= limit {
				return
			}
			collectJSONDiffs(fmt.Sprintf("%s[%d]", path, i), ta[i], tb[i], diffs, limit)
		}
	default:
		if fmt.Sprintf("%#v", a) != fmt.Sprintf("%#v", b) {
			*diffs = append(*diffs, fmt.Sprintf("%s: visible=%v full=%v", path, a, b))
		}
	}
}

// comparableHeaders is header cloned without any header sweepUncompared leaves out.
func comparableHeaders(header http.Header) http.Header {
	cloned := header.Clone()
	for name := range sweepUncomparedHeaders {
		cloned.Del(name)
	}
	return cloned
}

// hiddenRowNamedQuery is one additional GET request exercising a named family (priorities
// with counts and fault lists, Inbox counts, search totals and order, backlink counts, project and
// issue lists with totals, order and a page past the first at page size 2, and the near-copy
// records of LIST, one of which names a TGT parent). Each query is checked for full equality
// across all five readers and for the named field's difference for alice.
type hiddenRowNamedQuery struct {
	name   string
	target string
	diff   func(t *testing.T, visible, full *httptest.ResponseRecorder) string
}

// hiddenRowNamedQueries is the requests covering every named family on visible and full.
func hiddenRowNamedQueries(w *sweepWorld) []hiddenRowNamedQuery {
	listed := w.visible.listIssues[0]
	listedRef := url.QueryEscape("dispatch://" + listed)
	commonQ := url.QueryEscape(rlsCommonWord)
	priorityID := w.visible.priority
	// The near-copy record of LIST-8's create under TGT-3 is a row of LIST's, which sweep-stripped
	// keeps with its parent set to null, so its id is sweep-full's seed's.
	nearCopy := sweepSeeded.hidden.listedNearCopy

	return []hiddenRowNamedQuery{
		{
			name:   "priorities v1 (counts and fault lists)",
			target: "/api/v1/priorities",
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				v := decodeBody[model.Priorities](t, visible)
				f := decodeBody[model.Priorities](t, full)
				return diffPriorities(priorityID,
					v.Priorities, f.Priorities,
					v.WorkUnderNoPriority.Count, f.WorkUnderNoPriority.Count,
					priorityIssueKeys(v.WorkUnderNoPriority.Issues), priorityIssueKeys(f.WorkUnderNoPriority.Issues),
					v.PriorityWorkParked.Count, f.PriorityWorkParked.Count,
					priorityIssueKeys(v.PriorityWorkParked.Issues), priorityIssueKeys(f.PriorityWorkParked.Issues),
				)
			},
		},
		{
			name:   "priorities v2 (counts and fault lists)",
			target: "/api/v2/priorities?include=fault_issues",
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				v := decodeBody[prioritiesV2](t, visible)
				f := decodeBody[prioritiesV2](t, full)
				var vUn, fUn, vPark, fPark []model.PriorityIssue
				if v.WorkUnderNoPriority.Issues != nil {
					vUn = *v.WorkUnderNoPriority.Issues
				}
				if f.WorkUnderNoPriority.Issues != nil {
					fUn = *f.WorkUnderNoPriority.Issues
				}
				if v.PriorityWorkParked.Issues != nil {
					vPark = *v.PriorityWorkParked.Issues
				}
				if f.PriorityWorkParked.Issues != nil {
					fPark = *f.PriorityWorkParked.Issues
				}
				return diffPriorities(priorityID,
					v.Items, f.Items,
					v.WorkUnderNoPriority.Count, f.WorkUnderNoPriority.Count,
					priorityIssueKeys(vUn), priorityIssueKeys(fUn),
					v.PriorityWorkParked.Count, f.PriorityWorkParked.Count,
					priorityIssueKeys(vPark), priorityIssueKeys(fPark),
				)
			},
		},
		{
			name:   "inbox replies v1 (total)",
			target: "/api/v1/me/replies?state=inbox",
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				v := decodeBody[model.MyRepliesResponse](t, visible)
				f := decodeBody[model.MyRepliesResponse](t, full)
				if v.Total == f.Total {
					return fmt.Sprintf("total equal (%d) in visible and full", v.Total)
				}
				return ""
			},
		},
		{
			name:   "inbox threads v2 (total)",
			target: "/api/v2/me/threads?state=inbox",
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				v := decodeBody[myThreadsV2](t, visible)
				f := decodeBody[myThreadsV2](t, full)
				if v.Total == nil || f.Total == nil {
					return fmt.Sprintf("total missing: visible=%v full=%v", v.Total, f.Total)
				}
				if *v.Total == *f.Total {
					return fmt.Sprintf("total equal (%d) in visible and full", *v.Total)
				}
				return ""
			},
		},
		{
			name:   "inbox asks v1 (count)",
			target: "/api/v1/inbox",
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				v := decodeBody[[]inboxAsk](t, visible)
				f := decodeBody[[]inboxAsk](t, full)
				if len(v) == len(f) {
					return fmt.Sprintf("inbox ask count equal (%d) in visible and full", len(v))
				}
				return ""
			},
		},
		{
			name:   "search v1 (totals and order)",
			target: "/api/v1/search?q=" + commonQ,
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				v := decodeBody[model.SearchResponse](t, visible)
				f := decodeBody[model.SearchResponse](t, full)
				return diffSearch(v.Total, f.Total, hiddenRowSearchOrder(v.Results), hiddenRowSearchOrder(f.Results))
			},
		},
		{
			name:   "search results v1 (totals and order)",
			target: "/api/v1/search/results?q=" + commonQ,
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				v := decodeBody[model.SearchResponse](t, visible)
				f := decodeBody[model.SearchResponse](t, full)
				return diffSearch(v.Total, f.Total, hiddenRowSearchOrder(v.Results), hiddenRowSearchOrder(f.Results))
			},
		},
		{
			name:   "search results v2 (totals and order)",
			target: "/api/v2/search-results?q=" + commonQ,
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				v := decodeBody[searchResultsV2](t, visible)
				f := decodeBody[searchResultsV2](t, full)
				return diffSearch(v.Total, f.Total, hiddenRowSearchOrder(v.Items), hiddenRowSearchOrder(f.Items))
			},
		},
		{
			name:   "backlinks references v1 (count)",
			target: "/api/v1/references?to=" + listedRef,
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				v := decodeBody[graphReferencesRead](t, visible)
				f := decodeBody[graphReferencesRead](t, full)
				if len(v.Edges) == len(f.Edges) {
					return fmt.Sprintf("edge count equal (%d) in visible and full", len(v.Edges))
				}
				return ""
			},
		},
		{
			name:   "backlinks references v2 (count)",
			target: "/api/v2/references?to=" + listedRef,
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				v := decodeBody[referencesV2](t, visible)
				f := decodeBody[referencesV2](t, full)
				if v.Total == f.Total {
					return fmt.Sprintf("reference total equal (%d) in visible and full", v.Total)
				}
				return ""
			},
		},
		{
			name:   "backlinks issue v1 (referenced_by_count)",
			target: "/api/v1/issues/" + listed,
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				return diffIssueBacklinkCount(t, visible, full)
			},
		},
		{
			name:   "backlinks issue v2 (referenced_by_count)",
			target: "/api/v2/issues/" + listed + "?include=referenced_by_count",
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				return diffIssueBacklinkCount(t, visible, full)
			},
		},
		{
			name:   "backlinks issue references v1 (linked_from count)",
			target: "/api/v1/issues/" + listed + "/references",
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				type refRead struct {
					LinkedFrom []json.RawMessage `json:"linked_from"`
				}
				v := decodeBody[refRead](t, visible)
				f := decodeBody[refRead](t, full)
				if len(v.LinkedFrom) == len(f.LinkedFrom) {
					return fmt.Sprintf("linked_from count equal (%d) in visible and full", len(v.LinkedFrom))
				}
				return ""
			},
		},
		{
			name:   "projects v1 (count and order)",
			target: "/api/v1/projects",
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				v := decodeBody[[]model.Project](t, visible)
				f := decodeBody[[]model.Project](t, full)
				vk, fk := make([]string, len(v)), make([]string, len(f))
				for i, p := range v {
					vk[i] = p.Key
				}
				for i, p := range f {
					fk[i] = p.Key
				}
				if len(vk) == len(fk) {
					return fmt.Sprintf("projects counted alike: visible=%v full=%v", vk, fk)
				}
				return ""
			},
		},
		{
			name:   "projects v2 page 1 (total)",
			target: "/api/v2/projects?limit=2&offset=0",
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				v := decodeBody[page[projectV2]](t, visible)
				f := decodeBody[page[projectV2]](t, full)
				if v.Total == f.Total {
					return fmt.Sprintf("project total equal (%d) in visible and full", v.Total)
				}
				return ""
			},
		},
		{
			name:   "projects v2 page 2 (total and order)",
			target: "/api/v2/projects?limit=2&offset=2",
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				v := decodeBody[page[projectV2]](t, visible)
				f := decodeBody[page[projectV2]](t, full)
				vk, fk := make([]string, len(v.Items)), make([]string, len(f.Items))
				for i, p := range v.Items {
					vk[i] = p.Key
				}
				for i, p := range f.Items {
					fk[i] = p.Key
				}
				if v.Total == f.Total {
					return fmt.Sprintf("project page 2 total equal (%d)", v.Total)
				}
				if slices.Equal(vk, fk) {
					return fmt.Sprintf("project page 2 items equal (%v)", vk)
				}
				return ""
			},
		},
		{
			name:   "issues v1 (count and order)",
			target: "/api/v1/issues",
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				v := decodeBody[[]model.IssueSummary](t, visible)
				f := decodeBody[[]model.IssueSummary](t, full)
				return diffIssuePage("issues v1", len(v), len(f), issueSummaryKeys(v), issueSummaryKeys(f))
			},
		},
		{
			name:   "issues v1 page 1 (total)",
			target: "/api/v1/issues?limit=2&offset=0",
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				v := decodeBody[model.IssueSummaryPage](t, visible)
				f := decodeBody[model.IssueSummaryPage](t, full)
				if v.Total == f.Total {
					return fmt.Sprintf("page 1 total equal (%d)", v.Total)
				}
				return ""
			},
		},
		{
			name:   "issues v1 page 2 (total and order)",
			target: "/api/v1/issues?limit=2&offset=2",
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				v := decodeBody[model.IssueSummaryPage](t, visible)
				f := decodeBody[model.IssueSummaryPage](t, full)
				return diffIssuePage("page 2", v.Total, f.Total, issueSummaryKeys(v.Issues), issueSummaryKeys(f.Issues))
			},
		},
		{
			name:   "issues v2 (total and order)",
			target: "/api/v2/issues",
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				v := decodeBody[page[model.IssueSummary]](t, visible)
				f := decodeBody[page[model.IssueSummary]](t, full)
				return diffIssuePage("issues v2", v.Total, f.Total, issueSummaryKeys(v.Items), issueSummaryKeys(f.Items))
			},
		},
		{
			name:   "issues v2 page 1 (total)",
			target: "/api/v2/issues?limit=2&offset=0",
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				v := decodeBody[page[model.IssueSummary]](t, visible)
				f := decodeBody[page[model.IssueSummary]](t, full)
				if v.Total == f.Total {
					return fmt.Sprintf("page 1 total equal (%d)", v.Total)
				}
				return ""
			},
		},
		{
			name:   "issues v2 page 2 (total and order)",
			target: "/api/v2/issues?limit=2&offset=2",
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				v := decodeBody[page[model.IssueSummary]](t, visible)
				f := decodeBody[page[model.IssueSummary]](t, full)
				return diffIssuePage("page 2", v.Total, f.Total, issueSummaryKeys(v.Items), issueSummaryKeys(f.Items))
			},
		},
		{
			name:   "near-copy checks v1 (a LIST record's TGT parent)",
			target: "/api/v1/near-copy-checks?project=" + sweepListed,
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				return diffNearCopyParent(nearCopy,
					decodeBody[model.NearCopyChecksPage](t, visible).Checks, decodeBody[model.NearCopyChecksPage](t, full).Checks)
			},
		},
		{
			name:   "near-copy checks v2 (a LIST record's TGT parent)",
			target: "/api/v2/projects/" + sweepListed + "/near-copy-checks",
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				return diffNearCopyParent(nearCopy,
					decodeBody[page[model.NearCopyCheck]](t, visible).Items, decodeBody[page[model.NearCopyCheck]](t, full).Items)
			},
		},
		{
			name:   "near-copy check v1 (a LIST record's TGT parent)",
			target: "/api/v1/near-copy-checks/" + nearCopy,
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				return diffNearCopyParent(nearCopy,
					[]model.NearCopyCheck{decodeBody[model.NearCopyCheck](t, visible)}, []model.NearCopyCheck{decodeBody[model.NearCopyCheck](t, full)})
			},
		},
		{
			name:   "near-copy check v2 (a LIST record's TGT parent)",
			target: "/api/v2/near-copy-checks/" + nearCopy,
			diff: func(t *testing.T, visible, full *httptest.ResponseRecorder) string {
				return diffNearCopyParent(nearCopy,
					[]model.NearCopyCheck{decodeBody[model.NearCopyCheck](t, visible)}, []model.NearCopyCheck{decodeBody[model.NearCopyCheck](t, full)})
			},
		},
	}
}

// diffNearCopyParent answers "" when the near-copy record id names no parent in visible and one in
// full, as alice reads it: the TGT issue its create named, which sweep-stripped sets to null. Else
// it says what it read.
func diffNearCopyParent(id string, visible, full []model.NearCopyCheck) string {
	parentOf := func(checks []model.NearCopyCheck) (parent string, found bool) {
		for _, check := range checks {
			if check.ID == id {
				return deref(check.Parent), true
			}
		}
		return "", false
	}
	v, inVisible := parentOf(visible)
	f, inFull := parentOf(full)
	if !inVisible || !inFull || v != "" || f == "" {
		return fmt.Sprintf("near-copy record %s: in visible %v with parent %q, in full %v with parent %q; want it in both, "+
			"with no parent in visible and its TGT parent in full", id, inVisible, v, inFull, f)
	}
	return ""
}

func priorityIssueKeys(issues []model.PriorityIssue) []string {
	keys := make([]string, len(issues))
	for i, issue := range issues {
		keys[i] = issue.Key
	}
	return keys
}

func priorityRowByID(rows []model.PriorityRow, id string) (model.PriorityRow, bool) {
	for _, row := range rows {
		if row.ID == id {
			return row, true
		}
	}
	return model.PriorityRow{}, false
}

func diffPriorities(
	priorityID string,
	vRows, fRows []model.PriorityRow,
	vUnCount, fUnCount int,
	vUnKeys, fUnKeys []string,
	vParkCount, fParkCount int,
	vParkKeys, fParkKeys []string,
) string {
	vr, vok := priorityRowByID(vRows, priorityID)
	fr, fok := priorityRowByID(fRows, priorityID)
	if !vok || !fok {
		return fmt.Sprintf("priority %s missing: visible=%v full=%v", priorityID, vok, fok)
	}
	var same []string
	if maps.Equal(vr.Work.ByStatus, fr.Work.ByStatus) {
		same = append(same, fmt.Sprintf("work.by_status equal (%v)", vr.Work.ByStatus))
	}
	if vr.Work.OpenAsks == fr.Work.OpenAsks {
		same = append(same, fmt.Sprintf("work.open_asks equal (%d)", vr.Work.OpenAsks))
	}
	if vUnCount == fUnCount {
		same = append(same, fmt.Sprintf("work_under_no_priority.count equal (%d)", vUnCount))
	}
	if slices.Equal(vUnKeys, fUnKeys) {
		same = append(same, fmt.Sprintf("work_under_no_priority.issues equal (%v)", vUnKeys))
	}
	if vParkCount == fParkCount {
		same = append(same, fmt.Sprintf("priority_work_parked.count equal (%d)", vParkCount))
	}
	if slices.Equal(vParkKeys, fParkKeys) {
		same = append(same, fmt.Sprintf("priority_work_parked.issues equal (%v)", vParkKeys))
	}
	return strings.Join(same, "; ")
}

func hiddenRowSearchOrder(results []model.SearchResult) []string {
	keys := make([]string, len(results))
	for i, r := range results {
		keys[i] = r.Kind + ":" + r.ID
	}
	return keys
}

func diffSearch(vTotal, fTotal int, vOrder, fOrder []string) string {
	var same []string
	if vTotal == fTotal {
		same = append(same, fmt.Sprintf("total equal (%d)", vTotal))
	}
	if slices.Equal(vOrder, fOrder) {
		same = append(same, fmt.Sprintf("order equal (%v)", vOrder))
	}
	return strings.Join(same, "; ")
}

func diffIssueBacklinkCount(t *testing.T, visible, full *httptest.ResponseRecorder) string {
	t.Helper()
	type counted struct {
		ReferencedByCount *int `json:"referenced_by_count"`
	}
	v := decodeBody[counted](t, visible)
	f := decodeBody[counted](t, full)
	if v.ReferencedByCount == nil || f.ReferencedByCount == nil {
		return fmt.Sprintf("referenced_by_count missing: visible=%v full=%v", v.ReferencedByCount, f.ReferencedByCount)
	}
	if *v.ReferencedByCount == *f.ReferencedByCount {
		return fmt.Sprintf("referenced_by_count equal (%d)", *v.ReferencedByCount)
	}
	return ""
}

func issueSummaryKeys(issues []model.IssueSummary) []string {
	keys := make([]string, len(issues))
	for i, issue := range issues {
		keys[i] = issue.Key
	}
	return keys
}

func diffIssuePage(label string, vTotal, fTotal int, vKeys, fKeys []string) string {
	var same []string
	if vTotal == fTotal {
		same = append(same, fmt.Sprintf("%s total equal (%d)", label, vTotal))
	}
	if slices.Equal(vKeys, fKeys) {
		same = append(same, fmt.Sprintf("%s order equal (%v)", label, vKeys))
	}
	return strings.Join(same, "; ")
}

// hiddenRowsPerPair is how many GET mounts one pair of worlds, a clone of sweep-stripped and one of
// sweep-full, compares for the five readers; the pairs run at once (sweepSlots).
const hiddenRowsPerPair = 72

// compareHiddenRowWorlds is the subtest "hidden rows change no answer" of
// TestNoRouteGivesAReaderAPrivateProjectItMayNotSee:
//   - Every GET mount of both versions (and every named-family query) is answered for each of the
//     five readers on sweep-stripped and sweep-full, with the same clock, upstream fakes and kept
//     rows; status, headers (all but Date and the validators sweepUncompared names) and body must be
//     equal, array order kept, with only sweepUncompared and the per-mount residual
//     (sweepHiddenRowUncomparedByMount, logged in sweepHiddenRowResiduals) blanked. For any mount
//     with a per-mount residual, neither answer may carry a marker of TGT or any hidden item.
//   - For alice, who may read the hidden rows, each named family's counted or ordered field differs
//     between sweep-stripped and sweep-full.
//   - Each GET listed in hiddenRowsIndependent answers success and the same raw bytes in both
//     worlds for alice.
//
// The mounts are dealt to pairs of worlds, hiddenRowsPerPair to a pair, and the five readers share
// each pair: each mount is sent by one reader after another, each reader's request to the
// sweep-stripped world and then to the sweep-full one, so both worlds are sent the same requests in
// the same order, and whatever one reader's request left in a world, the later requests read in
// both. The pairs and alice's own pair run at once, as many as slots holds. Each world's access
// service account is service.
func compareHiddenRowWorlds(t *testing.T, slots sweepSlots, service *sweepAccessService) {
	began := time.Now()
	table := sweepMounts(t)
	requests := sweepRequests()
	routes := map[string]apiRoute{}
	for _, route := range readOnlyTable() {
		routes[route.Method+" "+route.Pattern] = route
	}
	var mounts []string
	mountSet := map[string]bool{}
	for _, mount := range table.routes {
		if routes[mount].Method == http.MethodGet {
			mounts = append(mounts, mount)
			mountSet[mount] = true
		}
	}
	for _, mount := range slices.Sorted(maps.Keys(hiddenRowsIndependent)) {
		if !mountSet[mount] {
			t.Errorf("hiddenRowsIndependent names %s, which is no GET mount of the table", mount)
		}
	}
	for _, mount := range slices.Sorted(maps.Keys(sweepHiddenRowUncomparedByMount)) {
		if !mountSet[mount] {
			t.Errorf("sweepHiddenRowUncomparedByMount names %s, which is no GET mount of the table", mount)
		}
	}

	t.Cleanup(func() {
		t.Logf("hidden rows change no answer: %d GET mounts for each of %d readers, %d to a pair of worlds, %d hiddenRowsIndependent mounts, in %s",
			len(mounts), len(sweepReaderRoles), hiddenRowsPerPair, len(hiddenRowsIndependent), time.Since(began).Round(time.Millisecond))
	})

	var parts sync.WaitGroup
	parts.Go(func() {
		t.Run("readers", func(t *testing.T) {
			var pairs sync.WaitGroup
			for first := 0; first < len(mounts); first += hiddenRowsPerPair {
				last := min(first+hiddenRowsPerPair, len(mounts))
				pairs.Go(func() {
					slots.run(t, fmt.Sprintf("worlds of mounts %d to %d", first+1, last), func(t *testing.T) {
						compareHiddenRowPair(t, mounts[first:last], requests, first == 0, service)
					})
				})
			}
			pairs.Wait()
		})
	})

	parts.Go(func() {
		slots.run(t, "alice differences", func(t *testing.T) {
			stripped := newSweepWorldOn(t, sweepWorldOptions{stripped: true, service: service})
			full := newSweepWorld(t, true, service)
			named := hiddenRowNamedQueries(stripped)
			for _, query := range named {
				t.Run(query.name, func(t *testing.T) {
					send := sweepSend{method: http.MethodGet, target: query.target}
					stripAns := stripped.serve(t, stripped.alice.present(t, send))
					fullAns := full.serve(t, full.alice.present(t, send))
					if stripAns.Code != http.StatusOK || fullAns.Code != http.StatusOK {
						t.Fatalf("%s (%s) as %s: stripped=%d (%s) full=%d (%s), want 200 in both",
							query.name, query.target, stripped.alice.who,
							stripAns.Code, cutBody(stripAns.Body.String()), fullAns.Code, cutBody(fullAns.Body.String()))
					}
					if same := query.diff(t, stripAns, fullAns); same != "" {
						t.Errorf("%s (%s) as %s did not differ between sweep-stripped and sweep-full: %s",
							query.name, query.target, stripped.alice.who, same)
					}
				})
			}

			t.Run("hidden rows independent", func(t *testing.T) {
				for _, mount := range slices.Sorted(maps.Keys(hiddenRowsIndependent)) {
					t.Run(mount, func(t *testing.T) {
						send := sweepBuilder(t, requests, mount)(t, full).hidden(t)
						stripAns := stripped.serve(t, stripped.alice.present(t, send))
						fullAns := full.serve(t, full.alice.present(t, send))
						if stripAns.Code != http.StatusOK || fullAns.Code != http.StatusOK {
							t.Fatalf("%s as %s: stripped=%d (%s) full=%d (%s), want 200 in both (%s)",
								mount, stripped.alice.who,
								stripAns.Code, cutBody(stripAns.Body.String()), fullAns.Code, cutBody(fullAns.Body.String()),
								hiddenRowsIndependent[mount])
						}
						if !bytes.Equal(stripAns.Body.Bytes(), fullAns.Body.Bytes()) {
							t.Errorf("%s as %s answered different bytes in sweep-stripped and sweep-full (%s):\n  stripped: %s\n  full:     %s",
								mount, stripped.alice.who, hiddenRowsIndependent[mount],
								cutBody(stripAns.Body.String()), cutBody(fullAns.Body.String()))
						}
					})
				}
			})
		})
	})
	parts.Wait()
}

// compareHiddenRowPair compares mounts, and where named is set every named-family query, for each
// of the five readers on one clone of sweep-stripped and one of sweep-full (compareHiddenRowWorlds),
// each world's access service account service.
func compareHiddenRowPair(t *testing.T, mounts []string, requests map[string]sweepRequest, named bool, service *sweepAccessService) {
	stripped := newSweepWorldOn(t, sweepWorldOptions{stripped: true, service: service})
	full := newSweepWorld(t, true, service)
	markers := full.sweepMarkers()
	publicValues := sweepPublicValues()
	for _, mount := range mounts {
		t.Run(mount, func(t *testing.T) {
			build := sweepBuilder(t, requests, mount)
			extraBlanked := sweepHiddenRowUncomparedByMount[mount]
			for _, role := range sweepReaderRoles {
				stripReader, fullReader := stripped.readers[role], full.readers[role]
				send := build(t, full).hidden(t)
				stripAns := stripped.serve(t, stripReader.present(t, send))
				fullAns := full.serve(t, fullReader.present(t, send))
				if diff := compareHiddenRowAnswers(stripAns, fullAns, extraBlanked); diff != "" {
					t.Errorf("%s as %s (%s) differed between sweep-stripped and sweep-full: %s",
						mount, stripReader.who, send.target, diff)
				}
				if len(extraBlanked) > 0 {
					for label, ans := range map[string]*httptest.ResponseRecorder{"stripped": stripAns, "full": fullAns} {
						masked := sweepMask(ans.Body.String(), append([]string{send.target, send.id}, publicValues...))
						if found := markers.FindString(masked); found != "" {
							t.Errorf("%s as %s (%s) %s answer named hidden marker %q: %s",
								mount, stripReader.who, send.target, label, found, cutBody(ans.Body.String()))
						}
					}
				}
			}
		})
	}
	if !named {
		return
	}
	for _, query := range hiddenRowNamedQueries(stripped) {
		t.Run("named/"+query.name, func(t *testing.T) {
			send := sweepSend{method: http.MethodGet, target: query.target}
			for _, role := range sweepReaderRoles {
				stripReader, fullReader := stripped.readers[role], full.readers[role]
				stripAns := stripped.serve(t, stripReader.present(t, send))
				fullAns := full.serve(t, fullReader.present(t, send))
				if diff := compareHiddenRowAnswers(stripAns, fullAns, nil); diff != "" {
					t.Errorf("%s (%s) as %s differed between sweep-stripped and sweep-full: %s",
						query.name, query.target, stripReader.who, diff)
				}
			}
		})
	}
}

// sweepBuilder is mount's request builder in requests, failing t by the mount's name when it has
// none: the inventory names each mount sweepRequests has no builder for, and a lookup that found
// none would otherwise call a nil function and end the whole test binary.
func sweepBuilder(t *testing.T, requests map[string]sweepRequest, mount string) sweepRequest {
	t.Helper()
	build, ok := requests[mount]
	if !ok || build == nil {
		t.Fatalf("%s has no request builder in sweepRequests, so the comparison sends it no request (the inventory names it)", mount)
	}
	return build
}
