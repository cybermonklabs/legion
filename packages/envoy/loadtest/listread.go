package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/dispatchwire"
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

// linkedList reads the list at address through read: next of a page is the address of the page after it.
func linkedList[T any](address string, read func(address string) ([]byte, error)) ([]T, error) {
	rows := []T{}
	for {
		body, err := read(address)
		if err != nil {
			return nil, err
		}
		var page dispatchwire.List[T]
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, err
		}
		if page.Items == nil {
			return nil, errors.New("no items in " + trunc(body))
		}
		rows = append(rows, page.Items...)
		if page.Next == nil {
			return rows, nil
		}
		address = *page.Next
	}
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

type laterPage struct {
	issue  seedIssue
	offset int
}

const laterPageReaders = 8

func (m routeMix) readLaterPages(ctx context.Context, a *api, issues []seedIssue) error {
	for i := range m.Routes {
		rt := &m.Routes[i]
		if !rt.readsLaterPages() {
			continue
		}
		rt.laterPages = nil
		pages := make([][]laterPage, len(issues))
		g, gctx := errgroup.WithContext(ctx)
		g.SetLimit(laterPageReaders)
		for n, is := range issues {
			g.Go(func() error {
				path := rt.render(is, is.Project, nil, "")
				res := a.callRetry(gctx, http.MethodGet, path, who{}, nil)
				if res.err != nil || res.status != http.StatusOK {
					return fmt.Errorf("GET %s: %w", path, &listRefusal{res})
				}
				page, err := decodeList[json.RawMessage](res.body)
				if err != nil {
					return fmt.Errorf("GET %s: %w", path, err)
				}
				for offset := listPageRows; offset < *page.Total; offset += listPageRows {
					pages[n] = append(pages[n], laterPage{is, offset})
				}
				return nil
			})
		}
		if err := g.Wait(); err != nil {
			return fmt.Errorf("route mix %s: count the pages of %s: %w", m.Source, rt.Name, err)
		}
		rt.laterPages = slices.Concat(pages...)
	}
	return nil
}

func (st *step) readLaterPages(ctx context.Context, a *api) error {
	for _, p := range st.pops {
		if p.requests <= 0 {
			continue
		}
		if p.loop == nil {
			if err := p.routes.readLaterPages(ctx, a, p.sf.Issues[:p.active]); err != nil {
				return err
			}
		}
		for _, rt := range p.routes.Routes {
			if rt.readsLaterPages() {
				st.lg.Printf("population %s: %s has %d later pages to draw from; with none, it reads the first page", p.name, rt.Name, len(rt.laterPages))
			}
		}
	}
	return nil
}

func (s requestsSummary) countLaterPages(populations ...*population) {
	for _, p := range populations {
		for _, rt := range p.routes.Routes {
			rs, sent := s.Routes[rt.Name]
			if !sent || !rt.readsLaterPages() {
				continue
			}
			pages := len(rt.laterPages)
			if rs.LaterPages != nil {
				pages += *rs.LaterPages
			}
			rs.LaterPages = &pages
			s.Routes[rt.Name] = rs
		}
	}
}

type documentText struct {
	Markdown string `json:"markdown"`
	Token    string `json:"token"`
}

func documentTextPath(id string) string {
	return "/api/v2/artifacts/" + url.PathEscape(id) + "?include=text"
}

func readDocumentText(res callResult) (documentText, error) {
	var doc documentText
	if res.err != nil || res.status != http.StatusOK {
		return doc, fmt.Errorf("%d %s %v, want 200", res.status, trunc(res.body), res.err)
	}
	if err := json.Unmarshal(res.body, &doc); err != nil {
		return doc, err
	}
	if doc.Token == "" {
		return doc, errors.New("no document token in " + trunc(res.body))
	}
	return doc, nil
}
