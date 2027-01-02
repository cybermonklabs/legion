package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"golang.org/x/sync/errgroup"
)

const firstPageOffset = "0"

func (r route) readsLaterPages() bool { return slices.Contains(r.holes, laterPageHole) }

func (r route) laterPage(is seedIssue, rng *rand.Rand) (seedIssue, string) {
	if len(r.laterPages) == 0 {
		return is, firstPageOffset
	}
	page := r.laterPages[0]
	if rng != nil {
		page = r.laterPages[rng.IntN(len(r.laterPages))]
	}
	return page.issue, strconv.Itoa(page.offset)
}

type laterPage struct {
	issue  seedIssue
	offset int
}

const laterPageReaders = 8

func (m routeMix) readLaterPages(ctx context.Context, a *api, issues []seedIssue, readers []string, rng *rand.Rand) error {
	for i := range m.Routes {
		rt := &m.Routes[i]
		if !rt.readsLaterPages() {
			continue
		}
		rt.laterPages = nil
		id := rt.reader(readers, rng)
		pages := make([][]laterPage, len(issues))
		g, gctx := errgroup.WithContext(ctx)
		g.SetLimit(laterPageReaders)
		for n, is := range issues {
			g.Go(func() error {
				path := rt.render(is, is.Project, nil, "")
				res := a.callRetry(gctx, http.MethodGet, path, id, nil)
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
			if err := p.routes.readLaterPages(ctx, a, p.sf.Issues[:p.active], st.cfg.readers, rand.New(rand.NewPCG(st.cfg.rngSeed, 0))); err != nil {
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

func (s requestsSummary) countLaterPages(populations []*population) {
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
