package search

import (
	"net/http"
	"net/url"
	"regexp"

	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

var (
	searchAuthorPattern = regexp.MustCompile(`^\S+$`)
)

func searchAppliedFilters(parameters searchkit.SearchParameters) model.SearchFilters {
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
			core.WriteError(w, r, refusal.Code, refusal.Message)
			return "", "", nil, false
		}
	}
	if values, present := query["author"]; present {
		author = strings.TrimSpace(values[0])
		if len(values) != 1 || !searchAuthorTaken(author) {
			refusal := searchAuthorRefusal()
			core.WriteError(w, r, refusal.Code, refusal.Message)
			return "", "", nil, false
		}
	}
	if values, present := query["updated_since"]; present {
		parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(values[0]))
		if len(values) != 1 || err != nil {
			core.WriteError(w, r, apicode.InvalidUpdatedSince, "updated_since must be an RFC3339 timestamp")
			return "", "", nil, false
		}
		since = &parsed
	}
	return status, author, since, true
}

func searchStatusRefusal() *apicode.Refused {
	return core.Errorf(apicode.InvalidStatus, "status must be one of %s", strings.Join(model.IssueStatuses, ", "))
}

func searchAuthorTaken(author string) bool {
	return searchAuthorPattern.MatchString(author) && text.Units16(author) <= searchAuthorMax
}

func searchAuthorRefusal() *apicode.Refused {
	return core.Errorf(apicode.InvalidAuthor,
		"author must be one actor id - a person's login or a session id, with no whitespace - of at most %d characters",
		searchAuthorMax)
}

func SearchKeyProjectsSQL(words string) string {
	project, number := `left(`+words+`, cut.at)`, `substr(`+words+`, cut.at + 1)`
	return `(select upper(` + project + `) from generate_series(2, 10) as cut (at)
		where ` + number + ` ~ '^` + text.WrittenKeyGapShape + `*` + text.WrittenNumberShape + `$' and ` + number + ` ~ '[1-9]'
		  and ` + project + ` ~ '^` + text.WrittenProjectShape + `$')`
}
