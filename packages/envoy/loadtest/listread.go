package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const (
	listPageRows         = 200
	renderedListPageRows = 20
)

func listPageLimit(path string) int {
	_, text, _ := strings.Cut(path, "?")
	query, _ := url.ParseQuery(text)
	for _, member := range strings.Split(query.Get("include"), ",") {
		if member == "text" || member == "blocks" || member == "thread" {
			return renderedListPageRows
		}
	}
	return listPageRows
}

type listPage[T any] struct {
	Items []T  `json:"items"`
	Total *int `json:"total"`
}

func decodeList[T any](body []byte) (listPage[T], error) {
	var list listPage[T]
	if err := json.Unmarshal(body, &list); err != nil {
		return list, err
	}
	if list.Items == nil || list.Total == nil {
		return list, errors.New("no items and total in " + trunc(body))
	}
	return list, nil
}

var errListMoved = errors.New("the list's pages do not make its total")

func listPages[T any](read func(held int) (listPage[T], error)) iter.Seq2[[]T, error] {
	return func(yield func([]T, error) bool) {
		held := 0
		for {
			page, err := read(held)
			if err == nil && (page.Items == nil || page.Total == nil) {
				err = errors.New("no items and total in the answer")
			}
			if err != nil {
				yield(nil, err)
				return
			}
			held += len(page.Items)
			if held > *page.Total || len(page.Items) == 0 && held < *page.Total {
				yield(nil, fmt.Errorf("%w: it ends at %d of its %d rows", errListMoved, held, *page.Total))
				return
			}
			if !yield(page.Items, nil) || held == *page.Total {
				return
			}
		}
	}
}

func wholeList[T any](read func(held int) (listPage[T], error)) ([]T, error) {
	rows := []T{}
	for page, err := range listPages(read) {
		if err != nil {
			return nil, err
		}
		rows = append(rows, page...)
	}
	return rows, nil
}

type listRefusal struct{ res callResult }

func (e *listRefusal) Error() string {
	return fmt.Sprintf("%d %s %v, want 200", e.res.status, trunc(e.res.body), e.res.err)
}

func readList[T any](ctx context.Context, a *api, path string, w who) ([]T, error) {
	join := "?"
	if strings.Contains(path, "?") {
		join = "&"
	}
	var page string
	rows, err := wholeList(func(held int) (answer listPage[T], err error) {
		page = path + join + "limit=" + strconv.Itoa(listPageLimit(path)) + "&offset=" + strconv.Itoa(held)
		res := a.callRetry(ctx, http.MethodGet, page, w, nil)
		if res.err != nil || res.status != http.StatusOK {
			return answer, &listRefusal{res}
		}
		return decodeList[T](res.body)
	})
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", page, err)
	}
	return rows, nil
}
