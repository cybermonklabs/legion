// Package wholelist reads every row of a Dispatch list that pages by limit and offset, as today's
// dispatch does. It asks for pages of PageSize rows, each starting at the last row of the page
// before, so that a row added or removed while the list is read shows as a change. A reading that
// sees the total, the overlap row or the count of distinct keys change starts again from the first
// page, and Read gives up after three readings. Each leaf still sends every page through its own
// step: Read only chooses the offsets and checks the pages.
package wholelist

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire"
)

// PageSize is the limit of each page that Read asks for.
const PageSize = 200

const readings = 3

// KeptChanging is the detail of the failure of a whole list whose every reading saw it change.
const KeptChanging = "The list kept changing while it was read. Run the command again."

// Moved is the detail of that failure for a list that names its route, as the lists of an issue
// do: path is the route as sent, such as /api/v2/issues/DSP-1/step-tasks.
func Moved(path string) string {
	return fmt.Sprintf("The list %s changed during each of %d readings, so this command did not read all of it. Run the command again.", path, readings)
}

const invalid = "Dispatch returned an invalid list."

// Page is one page of a list as Dispatch answers it, the wire type dispatchwire.CountedPage, so a
// leaf decodes each page into a type of dispatchwire.
type Page[T any] = dispatchwire.CountedPage[T]

// ReadPage reads the page of at most limit rows that starts at offset.
type ReadPage[T any] func(ctx context.Context, limit, offset int) (Page[T], error)

// Read returns every row of the list in its order. key names a row; two rows of one list never
// share a key. changed is the detail of the failure after three readings that each saw the list
// change: KeptChanging, or Moved of the list's route. A page with no total fails at once with
// "Dispatch returned an invalid list.", and an error of read is returned as it is.
func Read[T any](ctx context.Context, read ReadPage[T], key func(T) string, changed string) ([]T, error) {
	for range readings {
		rows, done, err := readOnce(ctx, read, key)
		if err != nil {
			return nil, err
		}
		if done {
			return rows, nil
		}
	}
	return nil, clikit.Failure(clikit.Problem{Code: "LIST_KEPT_CHANGING", Detail: changed, Applied: clikit.AppliedNo})
}

func readOnce[T any](ctx context.Context, read ReadPage[T], key func(T) string) ([]T, bool, error) {
	rows := []T{}
	listed := -1
	for {
		offset := 0
		if len(rows) > 0 {
			offset = len(rows) - 1
		}
		page, err := read(ctx, PageSize, offset)
		if err != nil {
			return nil, false, err
		}
		if page.Total == nil {
			return nil, false, clikit.Failure(clikit.Problem{Code: "INVALID_LIST", Detail: invalid, Applied: clikit.AppliedNo})
		}
		total := *page.Total
		if listed == -1 {
			listed = total
		}
		if total != listed {
			return nil, false, nil
		}
		added := page.Items
		if len(rows) > 0 {
			if len(page.Items) == 0 || key(page.Items[0]) != key(rows[len(rows)-1]) {
				return nil, false, nil
			}
			added = page.Items[1:]
		}
		rows = append(rows, added...)
		if len(rows) == total && len(page.Items) < PageSize {
			return rows, distinct(rows, key) == total, nil
		}
		if len(added) == 0 || len(rows) > total {
			return nil, false, nil
		}
	}
}

func distinct[T any](rows []T, key func(T) string) int {
	seen := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		seen[key(row)] = struct{}{}
	}
	return len(seen)
}
