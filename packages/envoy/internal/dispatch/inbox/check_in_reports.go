package inbox

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/checkinreport"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// CheckInForm is a candidate for the newest parsed report, from inboxsql.PageCheckIns.
type CheckInForm struct {
	Body     string `json:"body"`
	Recorded bool   `json:"recorded"`
}

func newestReaderItems(forms []CheckInForm, origins text.Origins) checkinreport.ReaderItems {
	for _, form := range forms {
		if form.Recorded {
			if report, err := checkinreport.Parse(form.Body); err == nil {
				return report.ReaderItems(origins)
			}
		}
		if items, ok := checkinreport.CommentFromYou(form.Body); ok {
			return (checkinreport.Report{FromYou: items}).ReaderItems(origins)
		}
	}
	return nil
}

var linkedQuestionStates = `select a.id::text, a.state, a.issue_key
	from ` + askrows.Seen(`$2`, askrows.ID, askrows.State, askrows.IssueKey) + ` a
	where a.id = any($1::uuid[]) and ` + refs.VisibleKind("ask", "a.id::text", "$3") + `
	  and (a.issue_key is null or ` + refs.VisibleKind("issue", "a.issue_key", "$3") + `)`

// CheckInReaderFlags reads the distinct questions linked by visible reports in one statement.
// The caller supplies the viewer of the page and the same snapshot as its candidate forms.
func CheckInReaderFlags(ctx context.Context, q store.Queryer, forms map[string][]CheckInForm, viewer string, who model.Actor, origins text.Origins) (map[string]bool, error) {
	items := make(map[string]checkinreport.ReaderItems, len(forms))
	ids := make(map[string]struct{})
	for thread, candidates := range forms {
		if requests := newestReaderItems(candidates, origins); len(requests) != 0 {
			items[thread] = requests
			for _, linked := range requests {
				for i, id := range linked {
					if canonical, ok := access.CanonicalID(id); ok {
						linked[i] = canonical
						ids[canonical] = struct{}{}
					}
				}
			}
		}
	}
	var states map[string]string
	if len(ids) > 0 {
		rows, err := q.Query(ctx, linkedQuestionStates, slices.Collect(maps.Keys(ids)), viewer, refs.VisibilityArg(who))
		if err != nil {
			return nil, fmt.Errorf("read check-in report questions: %w", err)
		}
		states = make(map[string]string, len(ids))
		var id, state string
		var issueKey *string
		_, err = pgx.ForEachRow(rows, []any{&id, &state, &issueKey}, func() error {
			if !access.HidesID(ctx, id) && (issueKey == nil || !access.HidesIssue(ctx, *issueKey)) {
				states[id] = state
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("read check-in report questions: %w", err)
		}
	}
	flags := make(map[string]bool, len(items))
	for thread, requests := range items {
		flags[thread] = requests.NeedsReader(states)
	}
	return flags, nil
}

func readThreadHalf(ctx context.Context, q store.Queryer, built statement, r Request) (Page, error) {
	page, err := readHalf(ctx, q, built)
	if err != nil {
		return Page{}, err
	}
	forms := make(map[string][]CheckInForm)
	for _, thread := range page.Threads {
		if !thread.CheckIn.Held() {
			continue
		}
		var candidates []CheckInForm
		if err := thread.CheckIn.field(-2, &candidates); err != nil {
			return Page{}, fmt.Errorf("read possible check-in reports: %w", err)
		}
		forms[thread.ThreadID] = candidates
	}
	flags, err := CheckInReaderFlags(ctx, q, forms, string(access.VisibilityArgument(page.Viewer)), r.Who, r.Origins)
	if err != nil {
		return Page{}, err
	}
	for i := range page.Threads {
		page.Threads[i].FromYou = flags[page.Threads[i].ThreadID]
	}
	return page, nil
}
