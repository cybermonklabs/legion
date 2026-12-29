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

type continuationList struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	Project    string `json:"project,omitempty"`
	FirstTotal int    `json:"first_page_total"`
}

var continuationIssues = continuationList{Name: "issues", Path: "/api/v2/issues"}

func newContinuationProjectList(key string) continuationList {
	return continuationList{Name: continuationProjectName, Path: "/api/v2/projects/" + url.PathEscape(key) + "/issues", Project: key}
}

func (l continuationList) firstTarget() string {
	return l.Path + "?limit=" + strconv.Itoa(continuationLimit) + "&continuation=true"
}

func (l continuationList) rankFirstTarget() string {
	return l.firstTarget() + "&sort=rank"
}

func (l continuationList) checkPages(form string, place int) continuationPageCheck {
	return newContinuationPageCheck(form, place, continuationLimit, l.FirstTotal)
}

type continuationClient struct {
	base      string
	token     string
	http      *http.Client
	sent      int
	afterEach func(ctx context.Context) error
}

const continuationClientTimeout = 2 * time.Minute

func newContinuationClient(base, token string) *continuationClient {
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &continuationClient{
		base: strings.TrimRight(base, "/"), token: token,
		http: &http.Client{Timeout: continuationClientTimeout, CheckRedirect: noRedirect},
	}
}

type continuationPage struct {
	Status int
	Total  int
	Keys   []string
	Next   string
	Code   string
}

func (p continuationPage) answer() string {
	if p.Code == "" {
		return strconv.Itoa(p.Status)
	}
	return strconv.Itoa(p.Status) + " " + p.Code
}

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
			Items *[]struct {
				Key string `json:"key"`
			} `json:"items"`
			Total *int `json:"total"`
		}
		if err := json.Unmarshal(body, &list); err != nil || list.Items == nil || list.Total == nil {
			return page, &wrongListError{fmt.Sprintf("the 200 answer to a request of the form %s holds no items with a total", form)}
		}
		page.Total, page.Keys = *list.Total, make([]string, len(*list.Items))
		for i, item := range *list.Items {
			if item.Key == "" {
				return page, &wrongListError{fmt.Sprintf("the 200 answer to a request of the form %s holds no key for issue %d of its %d", form, i+1, len(*list.Items))}
			}
			page.Keys[i] = item.Key
		}
	} else {
		var refusal struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(body, &refusal)
		page.Code = refusal.Code
	}
	c.sent++
	if c.afterEach != nil {
		if err := c.afterEach(ctx); err != nil {
			return page, err
		}
	}
	return page, nil
}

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

type wrongListError struct{ why string }

func (e *wrongListError) Error() string { return e.why }

type continuationWalk struct {
	Total  int
	Keys   []string
	Pages  int
	Second string
	Last   string
}

func (w continuationWalk) complete(form string, expected int) error {
	wrong := func(format string, args ...any) error {
		return &wrongListError{form + ": " + fmt.Sprintf(format, args...)}
	}
	if w.Total != expected {
		return wrong("the walk read a total of %d, expected %d", w.Total, expected)
	}
	if len(w.Keys) != expected {
		return wrong("the walk read %d keys of the expected %d", len(w.Keys), expected)
	}
	seen := make(map[string]struct{}, len(w.Keys))
	for _, key := range w.Keys {
		if _, repeated := seen[key]; repeated {
			return wrong("the walk read %s twice", key)
		}
		seen[key] = struct{}{}
	}
	pages := max(1, 1+(expected-1)/continuationLimit)
	if w.Pages != pages {
		return wrong("the walk read %d pages of the expected %d", w.Pages, pages)
	}
	if pages > 1 && (w.Second == "" || w.Last == "") {
		return wrong("the walk has no second or last page target")
	}
	if pages > 2 && w.Second == w.Last {
		return wrong("the walk has the same target for its second and last pages")
	}
	return nil
}

func (c *continuationClient) walk(ctx context.Context, first, form string) (continuationWalk, error) {
	var w continuationWalk
	for target := first; ; {
		page, err := c.get(ctx, target, form)
		if err != nil {
			return w, err
		}
		w.Pages++
		if page.Status != http.StatusOK {
			return w, &wrongListError{fmt.Sprintf("page %d of the walk (%s) answered %s", w.Pages, form, page.answer())}
		}
		if w.Pages == 1 {
			w.Total = page.Total
		}
		if page.Total != w.Total {
			return w, &wrongListError{fmt.Sprintf("page %d of the walk (%s) answered a total of %d, and its first page %d", w.Pages, form, page.Total, w.Total)}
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
			return w, &wrongListError{fmt.Sprintf("the walk (%s) read %d pages of a list of %d and was still linked on", form, w.Pages, w.Total)}
		}
		target = page.Next
	}
}

type continuationMade struct {
	at     time.Time
	second string
}

type continuationContent struct {
	Issues int `json:"issues"`
	Total  int `json:"total"`
}

type continuationPageCheck struct {
	Form       string              `json:"form"`
	Place      int                 `json:"place"`
	Want       continuationContent `json:"want"`
	Wrong      int                 `json:"wrong"`
	FirstWrong continuationContent `json:"first_wrong"`
}

func newContinuationPageCheck(form string, place, limit, total int) continuationPageCheck {
	return continuationPageCheck{Form: form, Place: place, Want: continuationContent{Issues: min(limit, total-place), Total: total}}
}

func (c *continuationPageCheck) read(page continuationPage) {
	answered := continuationContent{Issues: len(page.Keys), Total: page.Total}
	if page.Status != http.StatusOK || answered == c.Want {
		return
	}
	if c.Wrong == 0 {
		c.FirstWrong = answered
	}
	c.Wrong++
}

func (c continuationPageCheck) failure() string {
	return fmt.Sprintf("%d of its pages at place %d are wrong: the first %s", c.Wrong, c.Place, c.firstWrong())
}

func (c continuationPageCheck) firstWrong() string {
	return fmt.Sprintf("answered %d issues of a total of %d, not %d of %d", c.FirstWrong.Issues, c.FirstWrong.Total, c.Want.Issues, c.Want.Total)
}

func (c continuationPageCheck) hold(page continuationPage) error {
	if c.read(page); c.Wrong > 0 {
		return &wrongListError{fmt.Sprintf("%s: the page at place %d %s", c.Form, c.Place, c.firstWrong())}
	}
	return nil
}

func (c *continuationClient) firstPages(ctx context.Context, list continuationList, target string, check *continuationPageCheck) ([]continuationMade, error) {
	var made []continuationMade
	for range continuationRequests {
		at := time.Now()
		page, err := c.get(ctx, target, check.Form)
		if err != nil {
			return nil, err
		}
		check.read(page)
		if page.Status == http.StatusOK && page.Next != "" {
			made = append(made, continuationMade{at: at, second: page.Next})
		}
	}
	if len(made) == 0 {
		return nil, &wrongListError{fmt.Sprintf("no first page of %s (%s) answered 200 with a rel=\"next\" link", list.Path, check.Form)}
	}
	return made, nil
}
