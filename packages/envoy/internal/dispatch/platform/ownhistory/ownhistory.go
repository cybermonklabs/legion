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

type Filters struct {
	projects         []string
	root, token      string
	session, tokenID *string
	since, until     *time.Time
}

// NamesRoot reports whether the filters keep only what stands under one issue.
func (filters Filters) NamesRoot() bool { return filters.root != "" }

// RecordedAct matches only the session and stable token ID recorded on a row, for each supplied filter.
func RecordedAct(session, tokenID *string) Filters {
	return Filters{session: session, tokenID: tokenID}
}

// NamesAct reports whether the filters need the recorded act.
func (filters Filters) NamesAct() bool { return filters.session != nil || filters.tokenID != nil }

func Parse(r *http.Request) (Filters, error) {
	query := r.URL.Query()
	filters := Filters{projects: query["project"], root: query.Get("root"), token: query.Get("through_token")}
	for _, project := range filters.projects {
		if strings.TrimSpace(project) == "" {
			return filters, apicode.Refuse(apicode.InvalidQuery, "project must name a project key")
		}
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
// the issues under the one bound at its parameter.
func (filters Filters) Where(args *[]any, columns Columns, under func(root string) string) string {
	var predicates []string
	bind := func(value any) string { *args = append(*args, value); return fmt.Sprintf("$%d", len(*args)) }
	if len(filters.projects) != 0 {
		predicates = append(predicates, columns.Project+" = any("+bind(filters.projects)+"::text[])")
	}
	if filters.root != "" {
		predicates = append(predicates, columns.Issue+" in "+under(bind(filters.root)))
	}
	switch filters.token {
	case "":
	case "yes":
		predicates = append(predicates, columns.ActRecorded)
	case "no":
		predicates = append(predicates, "not ("+columns.ActRecorded+")")
	default:
		predicates = append(predicates, columns.TokenName+" = "+bind(filters.token))
	}
	if filters.session != nil {
		predicates = append(predicates, columns.Act+"->>'session' = "+bind(*filters.session))
	}
	if filters.tokenID != nil {
		predicates = append(predicates, columns.Act+"->>'token_id' = "+bind(*filters.tokenID))
	}
	if filters.since != nil {
		lower := filters.since.Truncate(time.Microsecond)
		if lower.Before(*filters.since) {
			lower = lower.Add(time.Microsecond)
		}
		predicates = append(predicates, columns.At+" >= "+bind(lower))
	}
	if filters.until != nil {
		predicates = append(predicates, columns.At+" <= "+bind(filters.until.Truncate(time.Microsecond)))
	}
	if len(predicates) == 0 {
		return ""
	}
	return " and " + strings.Join(predicates, " and ")
}
