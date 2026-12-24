package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)



var (
	searchIssueKeyPattern        = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9]{1,9})[-\s]+([0-9]{1,9})$`)
	searchCompactIssueKeyPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{2,18}$`)
	searchIssueNumberPattern     = regexp.MustCompile(`^([0-9]{1,9})$`)
	searchAuthorPattern          = regexp.MustCompile(`^\S+$`)
)

func searchKeyForms(q string) (keys []string, number int) {
	text := strings.TrimSpace(q)
	if match := searchIssueKeyPattern.FindStringSubmatch(text); match != nil {
		parsed, _ := strconv.Atoi(match[2])
		return []string{fmt.Sprintf("%s-%d", strings.ToUpper(match[1]), parsed)}, 0
	}
	if match := searchIssueNumberPattern.FindStringSubmatch(text); match != nil {
		parsed, _ := strconv.Atoi(match[1])
		return nil, parsed
	}
	if searchCompactIssueKeyPattern.MatchString(text) {
		for split := len(text) - 1; split >= 2 && len(text)-split <= 9; split-- {
			if text[split] < '0' || text[split] > '9' {
				break
			}
			if split <= 10 {
				parsed, _ := strconv.Atoi(text[split:])
				keys = append(keys, fmt.Sprintf("%s-%d", strings.ToUpper(text[:split]), parsed))
			}
		}
	}
	return keys, 0
}

func (s *server) searchOwnIssueKeys(ctx context.Context, q, scope string) ([]string, error) {
	keys, number := searchKeyForms(q)
	if len(keys) != 0 {
		return keys, nil
	}
	if number == 0 {
		return []string{}, nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx,
		`select key from issues where number = $1 and ($2 = '' or project_key = $2) order by project_key`, number, scope)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func searchAppliedFilters(parameters searchroutes.SearchParameters) model.SearchFilters {
	filters := model.SearchFilters{Project: parameters.Project, Status: parameters.Status, Author: parameters.Author}
	if parameters.Since != nil {
		filters.UpdatedSince = parameters.Since.Format(time.RFC3339Nano)
	}
	return filters
}

func parseSearchFilters(w http.ResponseWriter, r *http.Request, query url.Values) (status, author string, since *time.Time, ok bool) {
	if values, present := query["status"]; present {
		status = strings.TrimSpace(values[0])
		if len(values) != 1 || !model.IsIssueStatus(status) {
			refusal := searchStatusRefusal()
			writeError(w, r, refusal.code, refusal.message)
			return "", "", nil, false
		}
	}
	if values, present := query["author"]; present {
		author = strings.TrimSpace(values[0])
		if len(values) != 1 || !searchAuthorTaken(author) {
			refusal := searchAuthorRefusal()
			writeError(w, r, refusal.code, refusal.message)
			return "", "", nil, false
		}
	}
	if values, present := query["updated_since"]; present {
		parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(values[0]))
		if len(values) != 1 || err != nil {
			writeError(w, r, apicode.InvalidUpdatedSince, "updated_since must be an RFC3339 timestamp")
			return "", "", nil, false
		}
		since = &parsed
	}
	return status, author, since, true
}

func searchStatusRefusal() *apiError {
	return errorf(apicode.InvalidStatus, "status must be one of %s", strings.Join(model.IssueStatuses, ", "))
}

func searchAuthorTaken(author string) bool {
	return searchAuthorPattern.MatchString(author) && text.Units16(author) <= searchroutes.SearchAuthorMax
}

func searchAuthorRefusal() *apiError {
	return errorf(apicode.InvalidAuthor,
		"author must be one actor id - a person's login or a session id, with no whitespace - of at most %d characters",
		searchroutes.SearchAuthorMax)
}
