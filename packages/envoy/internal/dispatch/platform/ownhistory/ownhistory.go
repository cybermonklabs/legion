// Package ownhistory narrows the lists of what one person did, such as their answers and their
// reviews: by project, by the issue above, by the token that they acted through and by time.
package ownhistory

import (
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	DefaultLimit = 50
	MaxLimit     = 200
)

// Page reads the page that a request names.
func Page(r *http.Request) (limit, offset int, err error) {
	query := r.URL.Query()
	limit = DefaultLimit
	if value, present, valid := apiform.QueryInt(query, "limit", 1, MaxLimit); present {
		if !valid {
			return 0, 0, apicode.Refuse(apicode.InvalidQuery, "limit must be one integer from 1 to %d", MaxLimit)
		}
		limit = value
	}
	if value, present, valid := apiform.QueryInt(query, "offset", 0, math.MaxInt); present {
		if !valid {
			return 0, 0, apicode.Refuse(apicode.InvalidQuery, "offset must be one non-negative integer")
		}
		offset = value
	}
	return limit, offset, nil
}

// Filters narrow a history. The zero value keeps every row.
type Filters struct {
	projects         []string
	root             string
	throughToken     *bool
	tokenName        string
	session, tokenID *string

	since, until, before *time.Time
}

// NamesRoot reports whether the filters keep only what stands under one issue.
func (filters Filters) NamesRoot() bool { return filters.root != "" }

// WithRecordedAct matches only the session and stable token ID recorded on a row, for each supplied filter.
func (filters Filters) WithRecordedAct(session, tokenID *string) Filters {
	filters.session, filters.tokenID = session, tokenID
	return filters
}

// NamesAct reports whether the filters need the recorded act.
func (filters Filters) NamesAct() bool { return filters.NamesSession() || filters.tokenID != nil }

// NamesSession reports whether the caller filters by a recorded session.
func (filters Filters) NamesSession() bool { return filters.session != nil }

// V2Query names a page of a person's own history on /api/v2, and the filters that narrow it.
type V2Query struct {
	routing.PageQuery
	Project      []string   `query:"project"`
	Root         *string    `query:"root"`
	ThroughToken *bool      `query:"through_token"`
	TokenName    *string    `query:"token_name"`
	From         *time.Time `query:"from"`
	To           *time.Time `query:"to"`
}

// V2QueryDescription says what the filters of V2Query keep and what they refuse.
const V2QueryDescription = "project is repeatable and matches any named project, standalone project documents " +
	"included. root names an issue and matches it and every issue below it, their documents included; a standalone " +
	"project document has no issue tree. through_token is true for a recorded agent act and false for the person " +
	"directly, and token_name matches exactly the token name recorded at the act. from and to are RFC3339 bounds on " +
	"the recorded write's time: from is inclusive and to is exclusive, so from equal to to matches nothing. The " +
	"filters combine before total and the page are read, and an unknown project, root or token name matches nothing. " +
	"A blank project, root or token_name, a through_token that is neither true nor false, a malformed or repeated " +
	"bound, and from after to are 400 INVALID_QUERY."

// V2FiltersRefusal is what V2Query.Filters refuses. A route that reads a V2Query declares it.
var V2FiltersRefusal = apicode.Refusal{Condition: apicode.OwnHistoryFiltersInvalid, Code: apicode.InvalidQuery}

// Filters are the filters that the query names.
func (query V2Query) Filters() (Filters, error) {
	if err := requireProjectKeys(query.Project); err != nil {
		return Filters{}, err
	}
	if query.From != nil && query.To != nil && query.From.After(*query.To) {
		return Filters{}, apicode.Refuse(apicode.InvalidQuery, "from must not be after to")
	}
	filters := Filters{projects: query.Project, throughToken: query.ThroughToken, since: query.From, before: query.To}
	if query.Root != nil {
		if filters.root = *query.Root; strings.TrimSpace(filters.root) == "" {
			return Filters{}, apicode.Refuse(apicode.InvalidQuery, "root must name an issue key")
		}
	}
	if query.TokenName != nil {
		if filters.tokenName = *query.TokenName; strings.TrimSpace(filters.tokenName) == "" {
			return Filters{}, apicode.Refuse(apicode.InvalidQuery, "token_name must name a token")
		}
	}
	return filters, nil
}

func requireProjectKeys(projects []string) error {
	for _, project := range projects {
		if strings.TrimSpace(project) == "" {
			return apicode.Refuse(apicode.InvalidQuery, "project must name a project key")
		}
	}
	return nil
}

// Parse reads the filters that a request names on /api/v1.
func Parse(r *http.Request) (Filters, error) {
	query := r.URL.Query()
	filters := Filters{projects: query["project"], root: query.Get("root")}
	switch token := query.Get("through_token"); token {
	case "yes", "no":
		filters.throughToken = new(token == "yes")
	default:
		filters.tokenName = token
	}
	if err := requireProjectKeys(filters.projects); err != nil {
		return filters, err
	}
	for _, bound := range []struct {
		name   string
		target **time.Time
	}{{"since", &filters.since}, {"until", &filters.until}} {
		if value, present := query[bound.name]; present {
			if len(value) != 1 {
				return filters, apicode.Refuse(apicode.InvalidQuery, "%s must be one RFC 3339 timestamp", bound.name)
			}
			at, err := time.Parse(time.RFC3339Nano, value[0])
			if err != nil {
				return filters, apicode.Refuse(apicode.InvalidQuery, "%s must be an RFC 3339 timestamp", bound.name)
			}
			*bound.target = &at
		}
	}
	if filters.since != nil && filters.until != nil && filters.since.After(*filters.until) {
		return filters, apicode.Refuse(apicode.InvalidQuery, "since must not be after until")
	}
	return filters, nil
}

// ByPlace says whether the filters compare the project or the issue of a row.
func (filters Filters) ByPlace() bool { return len(filters.projects) != 0 || filters.root != "" }

// Columns are the expressions that name, in a row of a history, what the filters compare.
// ActRecorded is true where the person acted through a token.
type Columns struct {
	Project, Issue, ActRecorded, TokenName, At string
	Act                                        string
}

// Where is the condition that the filters make over a row of a history. under selects the keys of
// the issues under the one bound at its parameter. The lower bound and the exclusive upper bound are
// rounded up to a microsecond: PostgreSQL holds no finer time, and pgx cuts one, which would take in a
// row before the lower bound and leave out the last row before the upper one.
func (filters Filters) Where(args *[]any, columns Columns, under func(root string) string) string {
	var predicates []string
	bind := func(value any) string { *args = append(*args, value); return fmt.Sprintf("$%d", len(*args)) }
	if len(filters.projects) != 0 {
		predicates = append(predicates, columns.Project+" = any("+bind(filters.projects)+"::text[])")
	}
	if filters.root != "" {
		predicates = append(predicates, columns.Issue+" in "+under(bind(filters.root)))
	}
	if filters.throughToken != nil {
		acted := columns.ActRecorded
		if !*filters.throughToken {
			acted = "not (" + acted + ")"
		}
		predicates = append(predicates, acted)
	}
	if filters.tokenName != "" {
		predicates = append(predicates, columns.TokenName+" = "+bind(filters.tokenName))
	}
	if filters.session != nil {
		predicates = append(predicates, columns.Act+"->>'session' = "+bind(*filters.session))
	}
	if filters.tokenID != nil {
		predicates = append(predicates, columns.Act+"->>'token_id' = "+bind(*filters.tokenID))
	}
	if filters.since != nil {
		predicates = append(predicates, columns.At+" >= "+bind(store.MicrosecondCeiling(filters.since)))
	}
	if filters.until != nil {
		predicates = append(predicates, columns.At+" <= "+bind(filters.until.Truncate(time.Microsecond)))
	}
	if filters.before != nil {
		predicates = append(predicates, columns.At+" < "+bind(store.MicrosecondCeiling(filters.before)))
	}
	if len(predicates) == 0 {
		return ""
	}
	return " and " + strings.Join(predicates, " and ")
}
