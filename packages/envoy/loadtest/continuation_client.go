package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// continuationList is one list the cost run times: GET /api/v2/issues, whose name is "issues", or
// GET /api/v2/projects/{key}/issues of one project, whose name is continuationProjectName.
type continuationList struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Project string `json:"project,omitempty"`
}

// continuationIssues is the largest list, every issue the caller sees.
var continuationIssues = continuationList{Name: "issues", Path: "/api/v2/issues"}

// newContinuationProjectList is the list of project key.
func newContinuationProjectList(key string) continuationList {
	return continuationList{Name: continuationProjectName, Path: "/api/v2/projects/" + url.PathEscape(key) + "/issues", Project: key}
}

// firstTarget is the target of the list's first page that keeps the list.
func (l continuationList) firstTarget() string {
	return l.Path + "?limit=" + strconv.Itoa(continuationLimit) + "&continuation=true"
}

// rankFirstTarget is firstTarget in the one board order, sort=rank.
func (l continuationList) rankFirstTarget() string {
	return l.firstTarget() + "&sort=rank"
}

// continuationClient sends the cost run's requests, one at a time, as one caller: each with that
// caller's bearer (none where token is empty) and with its form as its User-Agent. afterEach,
// where set, runs after each answered request with the count sent so far.
type continuationClient struct {
	base      string
	token     string
	http      *http.Client
	sent      int
	afterEach func(ctx context.Context, sent int) error
}

// continuationClientTimeout is the most a request of the cost run waits for its answer.
const continuationClientTimeout = 2 * time.Minute

// newContinuationClient is a client of the Dispatch at base, whose pages share connections.
func newContinuationClient(base, token string) *continuationClient {
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &continuationClient{
		base: strings.TrimRight(base, "/"), token: token,
		http: &http.Client{Timeout: continuationClientTimeout, CheckRedirect: noRedirect},
	}
}

// continuationPage is one answer of a list's route: its status; a 200's total, keys and rel="next"
// target; a refusal's code.
type continuationPage struct {
	Status int
	Total  int
	Keys   []string
	Next   string
	Code   string
}

// answer is the page's status as a report names it: the status, and a refusal's code.
func (p continuationPage) answer() string {
	if p.Code == "" {
		return strconv.Itoa(p.Status)
	}
	return strconv.Itoa(p.Status) + " " + p.Code
}

// get sends one GET of target, a path-absolute reference sent as it is, so a link's target reaches
// the server unchanged, as form. No error it answers names target, whose page_token is the
// caller's to keep: it names the form.
func (c *continuationClient) get(ctx context.Context, target, form string) (continuationPage, error) {
	var page continuationPage
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+target, nil)
	if err != nil {
		return page, fmt.Errorf("a request of the form %s forms no URL", form)
	}
	request.Header.Set("User-Agent", continuationAgent+form)
	request.Header.Set("Accept", "application/json")
	if c.token != "" {
		request.Header.Set("Authorization", "Bearer "+c.token)
	}
	response, err := c.http.Do(request)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return page, fmt.Errorf("a request of the form %s: %w", form, err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		return page, fmt.Errorf("the answer to a request of the form %s: %w", form, err)
	}
	page.Status, page.Next = response.StatusCode, nextLink(response.Header)
	if page.Status == http.StatusOK {
		var list struct {
			Items []struct {
				Key string `json:"key"`
			} `json:"items"`
			Total *int `json:"total"`
		}
		if err := json.Unmarshal(body, &list); err != nil || list.Total == nil {
			return page, fmt.Errorf("the 200 answer to a request of the form %s holds no list with a total", form)
		}
		page.Total, page.Keys = *list.Total, make([]string, len(list.Items))
		for i, item := range list.Items {
			page.Keys[i] = item.Key
		}
	} else {
		var refusal struct {
			Code string `json:"code"`
		}
		// A body that is no refusal leaves the code empty, and the status says what there is.
		_ = json.Unmarshal(body, &refusal)
		page.Code = refusal.Code
	}
	c.sent++
	if c.afterEach != nil {
		if err := c.afterEach(ctx, c.sent); err != nil {
			return page, err
		}
	}
	return page, nil
}

// nextLink is the target of the rel="next" link among h's Link values, "" where none names it.
// Each value is a comma-separated list of `<target>; param; ...` (RFC 8288), and a value another
// layer added beside the list's own is passed over.
func nextLink(h http.Header) string {
	for _, value := range h.Values("Link") {
		rest := strings.TrimSpace(value)
		for strings.HasPrefix(rest, "<") {
			end := strings.IndexByte(rest, '>')
			if end < 0 {
				break
			}
			target, params := rest[1:end], rest[end+1:]
			rest = ""
			if comma := strings.IndexByte(params, ','); comma >= 0 {
				params, rest = params[:comma], strings.TrimSpace(params[comma+1:])
			}
			for param := range strings.SplitSeq(params, ";") {
				name, rel, ok := strings.Cut(strings.TrimSpace(param), "=")
				if !ok || !strings.EqualFold(strings.TrimSpace(name), "rel") {
					continue
				}
				for _, word := range strings.Fields(strings.Trim(strings.TrimSpace(rel), `"`)) {
					if strings.EqualFold(word, "next") {
						return target
					}
				}
			}
		}
	}
	return ""
}

// continuationWalk is a walk of one continued list to its end: the first page's total, every key
// in the order the pages answered them, the pages read, and the targets of the second page and of
// the last ("" where the first page is the last).
type continuationWalk struct {
	Total  int
	Keys   []string
	Pages  int
	Second string
	Last   string
}

// Counter measurements need a complete fresh walk so an early end cannot stand in for the last page.
func (w continuationWalk) complete(expected int) error {
	if w.Total != expected {
		return fmt.Errorf("the walk read a total of %d, expected %d", w.Total, expected)
	}
	if len(w.Keys) != expected {
		return fmt.Errorf("the walk read %d keys of the expected %d", len(w.Keys), expected)
	}
	pages := max(1, 1+(expected-1)/continuationLimit)
	if w.Pages != pages {
		return fmt.Errorf("the walk read %d pages of the expected %d", w.Pages, pages)
	}
	if pages > 1 && (w.Second == "" || w.Last == "") {
		return errors.New("the walk has no second or last page target")
	}
	if pages > 2 && w.Second == w.Last {
		return errors.New("the walk has the same target for its second and last pages")
	}
	return nil
}

// walk reads a list from first, the target of its first page, by each page's rel="next" link to
// the page that carries none, every page sent as form. A page other than 200 ends the walk with an
// error naming its place and answer, and so does a walk of more pages than its total has keys.
func (c *continuationClient) walk(ctx context.Context, first, form string) (continuationWalk, error) {
	var w continuationWalk
	for target := first; ; {
		page, err := c.get(ctx, target, form)
		if err != nil {
			return w, err
		}
		w.Pages++
		if page.Status != http.StatusOK {
			return w, fmt.Errorf("page %d of the walk (%s) answered %s", w.Pages, form, page.answer())
		}
		if w.Pages == 1 {
			w.Total = page.Total
		}
		if w.Pages == 2 {
			w.Second = target
		}
		if w.Pages > 1 {
			w.Last = target
		}
		w.Keys = append(w.Keys, page.Keys...)
		if page.Next == "" {
			return w, nil
		}
		if w.Pages > w.Total {
			return w, fmt.Errorf("the walk (%s) read %d pages of a list of %d and was still linked on", form, w.Pages, w.Total)
		}
		target = page.Next
	}
}

// continuationMade is one continuation a first page made: when its request was sent, and the
// target of its second page.
type continuationMade struct {
	at     time.Time
	second string
}

// firstPages sends continuationRequests first pages of list with continuation=true, each to target
// (firstTarget, or rankFirstTarget), as form, and answers the continuations they made; a run of
// them that made none is an error.
func (c *continuationClient) firstPages(ctx context.Context, list continuationList, target, form string) ([]continuationMade, error) {
	var made []continuationMade
	for range continuationRequests {
		at := time.Now()
		page, err := c.get(ctx, target, form)
		if err != nil {
			return nil, err
		}
		if page.Status == http.StatusOK && page.Next != "" {
			made = append(made, continuationMade{at: at, second: page.Next})
		}
	}
	if len(made) == 0 {
		return nil, fmt.Errorf("no first page of %s (%s) answered 200 with a rel=\"next\" link", list.Path, form)
	}
	return made, nil
}
