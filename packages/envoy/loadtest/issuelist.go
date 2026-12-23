package main

import (
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

// The load of dispatch://INFRA-7548's issue list (routes-INFRA-7548.txt): each line of its mix is
// one form of GET /api/v1/issues, GET /api/v2/issues or GET /api/v2/projects/{key}/issues, at its
// rate a second, sent with the headers of the clients that send it in production, over the corpus
// `loadgen seed-issue-lists` writes (issuelistseed.Production), whose keys the line's placeholders
// take. routes-INFRA-7548-v2-tenfold.txt is the same kind of mix of every /api/v2 form R7 names,
// over the corpus at ten times the data (seed-issue-lists -profile tenfold, issuelistseed.Tenfold),
// each of whose lines pages through its form's whole answer (formPager).

// issueListCorpusFileName is the issue list's corpus under $LOADTEST_ROOT, which loadgen
// seed-issue-lists writes (issuelistseed.Corpus) and the issue list's placeholders read.
const issueListCorpusFileName = "issue-list-corpus.json"

// issueListTimeout is the client's bound on one request of an issue-list form: above the bound of
// Dispatch's streamed listing (internal/dispatch/api's DefaultIssueStreamBound, 130 s), so no
// client of a run closes a request that Dispatch still streams, and a stream that reaches its bound
// is ended by the server, which logs it, never by the client.
const issueListTimeout = 140 * time.Second

// The encodings a form's line names: identity sends no Accept-Encoding, as the scripts' urllib and
// curl send none, and gzip sends Accept-Encoding: gzip, as the web app does.
const (
	encodingIdentity = "identity"
	encodingGzip     = "gzip"
)

// treesWord is the line's word after its encoding that sends Dispatch-Trees: 1, the web app's ask
// for the issue trees its pages draw.
const treesWord = "trees"

// dispatchTreesHeader is the header of that ask (internal/dispatch/api's displayTreesHeader).
const dispatchTreesHeader = "Dispatch-Trees"

// issueListUserAgent begins the User-Agent of each request of a form, which ends with the form's
// name, its line's caller: the access-log judge joins Dispatch's request lines to the forms by it,
// since the line holds no query.
const issueListUserAgent = "loadgen-issue-list/"

// routeForm is the request shape of a line that names an encoding after its template: one form of
// the issue list's load. Its requests ride the forms' own client (api.forms), which adds no
// Accept-Encoding and decodes nothing, under issueListTimeout; they carry the form's encoding, the
// trees header where the line names it, and the form's User-Agent; and each body is read to its
// last byte, one that ends early counted apart from a transport error (callResult.cut). keep says
// the form's 2xx bodies are kept, which bindIssueList sets on a changed_after line, whose cursor
// reads its pages, and on a line that pages, whose pager reads them. pager is the page a line that
// pages ({il_page_offset} or {il_page_cursor}) reads next, which bindIssueList gives it; nil on
// every other line.
type routeForm struct {
	gzip      bool
	trees     bool
	userAgent string
	keep      bool
	pager     *formPager
	cycle     string
}

// parseRouteForm reads the words of a line after its template: none is no form, else the encoding
// and then trees or nothing. caller is the line's caller, the form's name.
func parseRouteForm(caller string, words []string) (*routeForm, error) {
	if len(words) == 0 {
		return nil, nil
	}
	f := &routeForm{userAgent: issueListUserAgent + caller}
	switch words[0] {
	case encodingIdentity:
	case encodingGzip:
		f.gzip = true
	case treesWord:
		return nil, fmt.Errorf("names %s with no encoding before it: a form names its encoding (%s or %s), then %s", treesWord, encodingIdentity, encodingGzip, treesWord)
	default:
		return nil, fmt.Errorf("encoding %q is neither %s nor %s", words[0], encodingIdentity, encodingGzip)
	}
	for _, word := range words[1:] {
		switch word {
		case treesWord:
			if f.trees {
				return nil, fmt.Errorf("repeats %s", treesWord)
			}
			f.trees = true
		case "cycle-priority", "cycle-advances":
			if f.cycle != "" {
				return nil, errors.New("a form names one value cycle")
			}
			f.cycle = word
		default:
			return nil, fmt.Errorf("%q after the encoding is not %s or a value cycle", word, treesWord)
		}
	}
	return f, nil
}

// setHeaders sets the form's headers on a request: Accept-Encoding: gzip for gzip (none for
// identity, since the forms' transport adds none), Dispatch-Trees: 1 for trees, and the form's
// User-Agent.
func (f *routeForm) setHeaders(h http.Header) {
	if f.gzip {
		h.Set("Accept-Encoding", encodingGzip)
	}
	if f.trees {
		h.Set(dispatchTreesHeader, "1")
	}
	h.Set("User-Agent", f.userAgent)
}

// read reads an answer's body to its last byte and answers how many bytes of it came over the
// wire. A 2xx body is kept only where the form keeps its bodies (a changed_after line's page, which
// its cursor reads, and a paging line's page, which its pager reads) and is discarded as it arrives
// otherwise, so a listing of megabytes takes none of the client's memory; a body outside 2xx is
// kept for its error code. A kept body that Dispatch gzipped is decoded. The error is a body that
// ended before its last byte, or one that does not decode.
func (f *routeForm) read(resp *http.Response) ([]byte, int64, error) {
	wire := &countedReader{r: resp.Body}
	if !f.keep && resp.StatusCode/100 == 2 {
		_, err := io.Copy(io.Discard, wire)
		return nil, wire.n, err
	}
	var body io.Reader = wire
	if resp.Header.Get("Content-Encoding") == encodingGzip {
		gz, err := gzip.NewReader(wire)
		if err != nil {
			return nil, wire.n, err
		}
		body = gz
	}
	b, err := io.ReadAll(body)
	return b, wire.n, err
}

// countedReader counts the bytes read through it.
type countedReader struct {
	r io.Reader
	n int64
}

func (c *countedReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// send sends one request of the route to path as w: a form through the forms' client with its
// headers (api.callForm), which keeps the body of a changed_after line's page for its cursor and of
// a paging line's page for its pager, and any other route as a route has always been sent
// (api.call). It answers what the answer did to the line's cursor (changedAfterLine.observe) or to
// its pager (formPager.observe), "" for a route with neither.
func (rt *route) send(ctx context.Context, a *api, path string, w who) (callResult, string) {
	var res callResult
	if rt.form != nil {
		form := rt.form
		if rt.value != "" {
			copy := *form
			_, query, _ := strings.Cut(path, "?")
			values, _ := url.ParseQuery(query)
			copy.userAgent += "/" + values.Get("offset") + "/" + strconv.FormatInt(form.pager.total.Load(), 10) + "/" + values.Get("limit")
			form = &copy
		}
		res = a.callForm(ctx, path, w, form)
	} else {
		res = a.call(ctx, http.MethodGet, path, w, nil)
	}
	switch {
	case rt.cursor != nil:
		return res, rt.cursor.observe(res)
	case rt.form != nil && rt.form.pager != nil:
		return res, rt.form.pager.observe(path, res)
	}
	return res, ""
}

type formCycle struct {
	routes []route
	order  []int
	next   int
}

// Selection happens on the scheduler's single goroutine, before a request can wait for a reply.
func (r *route) nextRequest() *route {
	if r.cycle == nil {
		return r
	}
	c := r.cycle
	request := &c.routes[c.order[c.next]]
	c.next = (c.next + 1) % len(c.order)
	return request
}

func resetIssueListCycles(mix routeMix) {
	for i := range mix.Routes {
		rt := &mix.Routes[i]
		if rt.cycle == nil {
			continue
		}
		old := rt.cycle
		next := &formCycle{routes: make([]route, len(old.routes)), order: old.order}
		for k, request := range old.routes {
			form := *request.form
			form.pager = newFormPager(pageOffsetHole, 0)
			form.pager.stride = k > 0
			form.pager.total.Store(request.form.pager.total.Load())
			request.form = &form
			next.routes[k] = request
		}
		rt.cycle = next
	}
}

func (r *route) initCycle() error {
	if r.form == nil || r.form.cycle == "" {
		return nil
	}
	var key, original string
	var labels, queries []string
	switch r.form.cycle {
	case "cycle-priority":
		key, original = "priority", "priority=0"
		labels = []string{"0", "none", "all", "levels", "3"}
		queries = []string{original, "priority=none", "priority=0&priority=1&priority=2&priority=3&priority=none",
			"priority=0&priority=1&priority=2&priority=3", "priority=3"}
	case "cycle-advances":
		key, original = "advances", "advances={il_largest_priority}"
		labels, queries = []string{"id", "none"}, []string{original, "advances=none"}
	}
	path, query, _ := strings.Cut(r.Template, "?")
	pairs := strings.Split(query, "&")
	at := slices.Index(pairs, original)
	if at < 0 || !slices.Contains(r.holes, pageOffsetHole) {
		return fmt.Errorf("%s needs %s and offset={%s}", r.form.cycle, original, pageOffsetHole)
	}
	for i, pair := range pairs {
		if pair == "own=true" || (strings.HasPrefix(pair, key+"=") && i != at) {
			return fmt.Errorf("%s needs one %s filter without own=true", r.form.cycle, key)
		}
	}
	r.cycle = &formCycle{routes: make([]route, len(labels))}
	r.cycle.order = []int{0, 1}
	if key == "priority" {
		r.cycle.order = []int{0, 1, 0, 2, 0, 3, 0, 4}
	}
	for i, label := range labels {
		request := *r
		request.cycle, request.value = nil, label
		form := *r.form
		form.cycle, form.userAgent = "", r.form.userAgent+"/"+label
		request.form = &form
		if i > 0 {
			request.Caller += "-" + label
		}
		pairs[at] = queries[i]
		request.Template = path + "?" + strings.Join(pairs, "&")
		var err error
		request.lits, request.holes, err = checkTemplate(request.Template)
		if err != nil {
			return err
		}
		r.cycle.routes[i] = request
	}
	return nil
}

// changedAfterHole is the placeholder of a changed_after line's own cursor (changedAfterLine).
const changedAfterHole = "il_changed_after"

// largestPriorityHole is the placeholder of the largest priority, whose list the web app's
// priority page reads (listForm.priorityPage).
const largestPriorityHole = "il_largest_priority"

// pageOffsetHole and pageCursorHole are the placeholders of a line that pages through its form's
// whole answer (formPager): {il_page_offset} the offset= of the line's next page, and
// {il_page_cursor} the changed_after= of a changed_after line's next page.
const (
	pageOffsetHole = "il_page_offset"
	pageCursorHole = "il_page_cursor"
)

// Three readers run changed_after, priority, advances and advances with own=true on both routes:
// public projects through a token, every project, and one small project. A fourth reader sees
// the largest project alone and runs priority and advances. Values share their form's rate.
// Pinned forms use the corpus's pinner, who owns every project.
type v2Reader struct {
	// mark is what the names of the reader's forms carry after their route's prefix (v2- or
	// v2-project-): the access-log judge tells the readers' rows apart by the form's name.
	mark string
	// identity is what the reader's lines read as, and person the one person they name, if any.
	identity identity
	person   string
}

var (
	// v2OutsideReader sees every project but the private one: a person's own token, of person-0 to
	// person-6 (routePeople), each a full member whom the private project's list does not name. The
	// harness mints each such token with no project listed (mintTokens), and an agent credential that
	// lists no project sees the public projects alone, whatever its person owns or is listed on
	// (access.VisibleProjectsSQL).
	v2OutsideReader = v2Reader{identity: identityToken}
	// v2EveryProjectReader sees every project: person-7 in the identity header, a full member of the
	// corpus's people, whom writePrivateProject names alone on the private project's list.
	v2EveryProjectReader = v2Reader{mark: "listed-", identity: identityPerson, person: "person-7"}
	// v2RestrictedReader sees one small project alone: issueListRestrictedReader in the identity
	// header.
	v2RestrictedReader = v2Reader{mark: "restricted-", identity: identityPerson, person: issueListRestrictedReader}
	// v2WalkReader sees the largest project alone: issuelistseed.LargestProjectReader in the
	// identity header, a restricted member whom the Tenfold seed lists on that project alone.
	v2WalkReader = v2Reader{mark: "walk-", identity: identityPerson, person: issuelistseed.LargestProjectReader}
)

// issueListRestrictedReader is the restricted member whom the Tenfold seed lists on one small
// project alone (writeRestrictedReader), so that a request in its identity header reads as a
// reader who sees that project and no other. Its number is past the corpus's people, person-0 to
// person-9, whom issuelistseed writes as full members before the reader's row, which would keep
// the reader a full member, and past the seven the stack's writes and lines act as (routePeople),
// whose writes would meet a restricted member's refusals. A person's request keeps the restricted
// row as the seed wrote it (store.PgPeopleStore.Record).
const issueListRestrictedReader = "person-10"

// restrictedReaderProject is the one project the restricted reader sees: the last of c's projects
// that holds an issue, which is the smallest such, since the corpus lists its projects largest
// first. A project of none would answer its changed_after reads nothing ever. It is the zero
// ProjectSize where no project holds an issue.
func restrictedReaderProject(c issuelistseed.Corpus) issuelistseed.ProjectSize {
	for _, p := range slices.Backward(c.Projects) {
		if p.Issues > 0 {
			return p
		}
	}
	return issuelistseed.ProjectSize{}
}

// issueListPlaceholders are the placeholders of the issue list's mixes, in the order the refusal of
// an unknown placeholder lists them. Each takes its value from the corpus loadgen
// seed-issue-lists wrote (issueListValues), {il_changed_after} from its line's cursor and
// {il_page_offset} and {il_page_cursor} from its line's pager.
var issueListPlaceholders = []string{
	"il_big_project", "il_project_2243", "il_project_108", "il_project_12_to_49", "il_one_issue_project", "il_restricted_project",
	"il_subtree_869", "il_subtree_869_project", "il_largest_subtree", "il_largest_subtree_project", "il_parent_20", "il_leaf",
	largestPriorityHole, "il_open_priority", "il_keys_100", changedAfterHole, "il_after_every_update",
	"il_updated_from", "il_updated_to", "il_closed_from", "il_closed_to", pageOffsetHole, pageCursorHole,
}

// issueListValues are the values the issue list's placeholders take from corpus, each URL-escaped
// for a query: {il_big_project} the largest project (7,558 issues in Production, 75,580 in
// Tenfold); {il_project_2243}, {il_project_108}, {il_project_12_to_49} and {il_one_issue_project}
// the projects of 2,243, 108, 12 to 49 issues and one issue; {il_restricted_project} the one
// project the restricted reader sees (restrictedReaderProject); {il_subtree_869} the root of the
// 869-issue subtree and {il_subtree_869_project} its project; {il_largest_subtree} the root of the
// largest subtree (Production's 869 issues, Tenfold's 8,690) and {il_largest_subtree_project} its
// project; {il_parent_20} an issue with 20 children; {il_leaf} an issue with none;
// {il_largest_priority} the priority of the largest list and {il_open_priority} the one whose open
// list holds 100 to 600 issues; {il_keys_100} the corpus's 100 keys as 100 key= pairs;
// {il_after_every_update} a moment after every issue's update; and {il_updated_from} and
// {il_updated_to}, {il_closed_from} and {il_closed_to}, the windows of the newest tenth of the
// updates and of the closes. Each moment is in RFC 3339. A value the corpus does not hold, the 100
// keys among them, is "", which bindIssueList refuses.
func issueListValues(c issuelistseed.Corpus) map[string]string {
	largest := ""
	if len(c.Priorities) > 0 {
		largest = c.Priorities[0].ID
	}
	keys := ""
	if len(c.Keys) == 100 {
		pairs := make([]string, len(c.Keys))
		for i, key := range c.Keys {
			pairs[i] = "key=" + url.QueryEscape(key)
		}
		keys = strings.Join(pairs, "&")
	}
	moment := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.UTC().Format(time.RFC3339)
	}
	projectOf := func(key string) string {
		if cut := strings.LastIndexByte(key, '-'); cut > 0 {
			return key[:cut]
		}
		return ""
	}
	values := map[string]string{
		"il_big_project":             c.LargestProject,
		"il_project_2243":            c.ProjectOf2243,
		"il_project_108":             c.ProjectOf108,
		"il_project_12_to_49":        c.ProjectOf12To49,
		"il_one_issue_project":       c.OneIssueProject,
		"il_restricted_project":      restrictedReaderProject(c).Key,
		"il_subtree_869":             c.Subtree869,
		"il_subtree_869_project":     projectOf(c.Subtree869),
		"il_largest_subtree":         c.LargestSubtree,
		"il_largest_subtree_project": projectOf(c.LargestSubtree),
		"il_parent_20":               c.ParentOf20,
		"il_leaf":                    c.Leaf,
		largestPriorityHole:          largest,
		"il_open_priority":           c.OpenListPriority,
		"il_after_every_update":      moment(c.AfterEveryUpdate),
		"il_updated_from":            moment(c.UpdatedWindow.From),
		"il_updated_to":              moment(c.UpdatedWindow.To),
		"il_closed_from":             moment(c.ClosedWindow.From),
		"il_closed_to":               moment(c.ClosedWindow.To),
	}
	for hole, value := range values {
		values[hole] = url.QueryEscape(value)
	}
	values["il_keys_100"] = keys
	return values
}

// readIssueListCorpus reads the issue list's corpus that loadgen seed-issue-lists wrote.
func readIssueListCorpus(path string) (issuelistseed.Corpus, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return issuelistseed.Corpus{}, fmt.Errorf("read the issue list's corpus (loadgen seed-issue-lists writes it, which stack.sh seed --corpus issue-lists runs): %w", err)
	}
	var c issuelistseed.Corpus
	if err := json.Unmarshal(b, &c); err != nil {
		return issuelistseed.Corpus{}, fmt.Errorf("issue list corpus %s: %w", path, err)
	}
	return c, nil
}

// routesUseIssueList says whether a route of any of the mixes uses a placeholder of the issue
// list's.
func routesUseIssueList(mixes ...routeMix) bool {
	return slices.ContainsFunc(issueListPlaceholders, func(hole string) bool { return routesUseHole(hole, mixes...) })
}

func isIssueListHole(hole string) bool { return slices.Contains(issueListPlaceholders, hole) }

// isPagingHole says whether hole moves with its line's answers: a changed_after line's cursor
// ({il_changed_after}) or a paging line's page ({il_page_offset}, {il_page_cursor}).
func isPagingHole(hole string) bool {
	return hole == changedAfterHole || hole == pageOffsetHole || hole == pageCursorHole
}

// bindIssueList gives each route of mixes that uses a placeholder of the issue list's the values
// of corpus (issueListValues), each that uses {il_changed_after} a cursor of its own, which starts
// at the corpus's (issuelistseed.Corpus.ChangedAfter), and each form that uses {il_page_offset} or
// {il_page_cursor} a pager of its own (formPager), which starts at offset 0 or at the corpus's
// cursor; the form keeps the pages its cursor or its pager reads (routeForm.keep). It refuses a
// placeholder the corpus holds no value of, naming it, its route and the corpus file source, so no
// request goes out with an empty key in it; a line that pages more than one way, or a paging
// placeholder on a line that names no encoding, whose answers no pager reads; and a line of
// pinned=true that reads as anyone but the person who pins the corpus's issues (Corpus.PinnedBy),
// naming both, since anyone else's pins are none and the form's answer would leave its size class.
// A mix given twice (the one population's routes as both of a step's mixes) is bound once.
func bindIssueList(corpus issuelistseed.Corpus, source string, mixes ...routeMix) error {
	values := issueListValues(corpus)
	for _, m := range mixes {
		for i := range m.Routes {
			rt := &m.Routes[i]
			if _, query, _ := strings.Cut(rt.Template, "?"); strings.Contains("&"+query+"&", "&pinned=true&") &&
				(rt.person == "" || rt.person != corpus.PinnedBy) {
				reader := "a person drawn for each request"
				if rt.person != "" {
					reader = rt.person
				}
				return fmt.Errorf("route mix %s: %s reads the pins of %s, and the issue list's corpus %s pins its issues as %q (pinned_by): name it as person:%s", m.Source, rt.Name, reader, source, corpus.PinnedBy, corpus.PinnedBy)
			}
			if !slices.ContainsFunc(rt.holes, isIssueListHole) {
				continue
			}
			paging := 0
			for _, hole := range rt.holes {
				if isPagingHole(hole) {
					paging++
				}
			}
			if paging > 1 {
				return fmt.Errorf("route mix %s: %s uses %d of {%s}, {%s} and {%s}, and a line pages one way", m.Source, rt.Name, paging, changedAfterHole, pageOffsetHole, pageCursorHole)
			}
			for _, hole := range rt.holes {
				switch {
				case (hole == changedAfterHole || hole == pageCursorHole) && corpus.ChangedAfter <= 0:
					return fmt.Errorf("route mix %s: %s uses {%s}, and the issue list's corpus %s names no cursor (changed_after)", m.Source, rt.Name, hole, source)
				case hole == changedAfterHole:
					if rt.cursor == nil {
						rt.cursor = newChangedAfterLine(corpus.ChangedAfter)
					}
					if rt.form != nil {
						rt.form.keep = true
					}
				case (hole == pageOffsetHole || hole == pageCursorHole) && rt.form == nil:
					return fmt.Errorf("route mix %s: %s uses {%s}, which pages a form of the issue list's, and the line names no encoding", m.Source, rt.Name, hole)
				case hole == pageOffsetHole || hole == pageCursorHole:
					if rt.form.pager == nil {
						rt.form.pager = newFormPager(hole, corpus.ChangedAfter)
						rt.form.pager.stride = rt.value != "" && rt.value != "0" && rt.value != "id"
					}
					rt.form.keep = true
				case isIssueListHole(hole) && values[hole] == "":
					return fmt.Errorf("route mix %s: %s uses {%s}, and the issue list's corpus %s holds no value of it", m.Source, rt.Name, hole, source)
				}
			}
			rt.issueList = values
			if rt.cycle != nil {
				if err := bindIssueList(corpus, source, routeMix{Source: m.Source, Routes: rt.cycle.routes}); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// writeIssueList writes the value of a placeholder of the issue list's: its line's cursor for
// {il_changed_after}, its line's pager's next page for {il_page_offset} and {il_page_cursor}, else
// the corpus's value, each of which bindIssueList gave the route. A placeholder with no value
// bound is written as the template holds it.
func (r route) writeIssueList(b *strings.Builder, hole string) {
	switch {
	case hole == changedAfterHole && r.cursor != nil:
		b.WriteString(strconv.FormatInt(r.cursor.next.Load(), 10))
		return
	case (hole == pageOffsetHole || hole == pageCursorHole) && r.form != nil && r.form.pager != nil:
		b.WriteString(strconv.FormatInt(r.form.pager.next.Load(), 10))
		return
	}
	if value, ok := r.issueList[hole]; ok {
		b.WriteString(value)
		return
	}
	b.WriteString("{" + hole + "}")
}

// issueListFormLine is one form of a route mix as `loadgen issue-list-forms` prints it, a JSON
// line each: the form's name, its rate a second, the path of its first request as the load client
// renders it over the corpus (route.render after bindIssueList: the corpus's values, a
// changed_after line's seed cursor, and a paging line's first page, offset=0 or the corpus's
// cursor), who it is sent as (its line's identity word, person:<login> for a line of one person),
// its encoding, whether it sends Dispatch-Trees, and whether it is a form of the web app's
// priority page (listForm.priorityPage).
type issueListFormLine struct {
	Form         string               `json:"form"`
	Rate         float64              `json:"rate"`
	Path         string               `json:"path"`
	Identity     string               `json:"identity"`
	Encoding     string               `json:"encoding"`
	Trees        bool                 `json:"trees"`
	PriorityPage bool                 `json:"priority_page"`
	Values       []issueListValueLine `json:"values,omitempty"`
}

type issueListValueLine struct {
	Form  string `json:"form"`
	Value string `json:"value"`
	Path  string `json:"path"`
}

func concreteIssueListForms(forms []issueListFormLine) []issueListFormLine {
	var out []issueListFormLine
	for _, f := range forms {
		if len(f.Values) == 0 {
			out = append(out, f)
			continue
		}
		values := f.Values
		f.Values, f.Rate = nil, 0
		for _, value := range values {
			f.Form, f.Path = value.Form, value.Path
			out = append(out, f)
		}
	}
	return out
}

// issueListFormLines is each form of the route mix at mixPath, in the mix's order, rendered over the
// issue list's corpus at corpusPath by the code `loadgen run` sends them with: bound as the run
// binds them (bindIssueList), so a corpus that holds no value of a placeholder a form uses, names
// no cursor, or pins as another person than the pinned line reads as, is refused as the run refuses
// it. A form that uses a placeholder only a step fills (the seed's or the loop's) is refused, and so
// is a mix that names no form.
func issueListFormLines(mixPath, corpusPath string) ([]issueListFormLine, error) {
	mix, err := loadRouteMix(mixPath)
	if err != nil {
		return nil, err
	}
	corpus, err := readIssueListCorpus(corpusPath)
	if err != nil {
		return nil, err
	}
	if err := bindIssueList(corpus, corpusPath, mix); err != nil {
		return nil, err
	}
	var out []issueListFormLine
	for _, rt := range mix.Routes {
		if rt.form == nil {
			continue
		}
		for _, hole := range rt.holes {
			if !isIssueListHole(hole) {
				return nil, fmt.Errorf("route mix %s: %s uses {%s}, which a step fills and the issue list's corpus does not", mix.Source, rt.Name, hole)
			}
		}
		ident := string(rt.Identity)
		if rt.person != "" {
			ident += ":" + rt.person
		}
		encoding := encodingIdentity
		if rt.form.gzip {
			encoding = encodingGzip
		}
		line := issueListFormLine{Form: rt.Caller, Rate: rt.Weight, Path: rt.render(seedIssue{}, "", ""), Identity: ident,
			Encoding: encoding, Trees: rt.form.trees, PriorityPage: templateForm(rt.Template).priorityPage}
		if rt.cycle != nil {
			for _, request := range rt.cycle.routes {
				line.Values = append(line.Values, issueListValueLine{Form: request.Caller, Value: request.value, Path: request.render(seedIssue{}, "", "")})
			}
		}
		out = append(out, line)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("route mix %s names no form of the issue list (a line with an encoding)", mix.Source)
	}
	return out, nil
}

// runIssueListForms is `loadgen issue-list-forms`: each form of a route mix as the load client
// sends it over the issue list's corpus (issueListFormLines), one JSON line a form, which the Job's
// EXPLAIN of each form sends (job/issue-list-run.sh) in place of a renderer of its own.
func runIssueListForms(args []string) error {
	fs := flag.NewFlagSet("issue-list-forms", flag.ExitOnError)
	mixPath := fs.String("mix", "", "the route mix whose forms are printed, each line that names an encoding (routes-INFRA-7548.txt) (required)")
	corpusPath := fs.String("issue-list-corpus", "", "the issue list's corpus, whose values the {il_...} placeholders take (default $LOADTEST_ROOT/"+issueListCorpusFileName+", which loadgen seed-issue-lists writes)")
	concrete := fs.Bool("concrete-values", false, "enumerate every value path instead of aggregate scheduled forms; cycling values have no scheduled rate")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *mixPath == "" {
		return errors.New("-mix is required")
	}
	if *corpusPath == "" {
		*corpusPath = filepath.Join(loadtestRoot(), issueListCorpusFileName)
	}
	forms, err := issueListFormLines(*mixPath, *corpusPath)
	if err != nil {
		return err
	}
	if *concrete {
		forms = concreteIssueListForms(forms)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	for _, f := range forms {
		if err := enc.Encode(f); err != nil {
			return err
		}
	}
	return nil
}

// totalsPage is one page that the totals after c-v2-tenfold's window read (job/issue-list-run.sh,
// v2_total_page): its form, its place among the form's pages (page, its offset or cursor, path,
// and whether it is the first page past the form's end), the answer's status, the form's count by
// SQL (null for a changed_after form), whether the answer held a total and that total, and its
// items, changed_through, changed_complete and error code. Equal is issueListTotals' verdict of
// the page.
type totalsPage struct {
	Form            string  `json:"form"`
	Page            int     `json:"page"`
	Position        string  `json:"position"`
	Path            string  `json:"path"`
	PastEnd         bool    `json:"past_end"`
	Status          int     `json:"status"`
	Count           *int64  `json:"count"`
	HasTotal        bool    `json:"has_total"`
	Total           *int64  `json:"total"`
	Items           *int    `json:"items"`
	ChangedThrough  *int64  `json:"changed_through"`
	ChangedComplete *bool   `json:"changed_complete"`
	ErrorCode       *string `json:"error_code"`
	Equal           bool    `json:"equal"`
}

// formTotals is one form's totals: its count by SQL, how many pages it read and how many of them
// were equal, whether it read the first page past its end, the totals and the statuses they
// answered (each once, a null total first), its pages, and Pass: it read a page and the first page
// past its end, and every page it read was equal.
type formTotals struct {
	Form       string       `json:"form"`
	Count      *int64       `json:"count"`
	PagesRead  int          `json:"pages_read"`
	PagesEqual int          `json:"pages_equal"`
	PastEnd    bool         `json:"past_end"`
	Totals     []*int64     `json:"totals"`
	Statuses   []int        `json:"statuses"`
	Pass       bool         `json:"pass"`
	Pages      []totalsPage `json:"pages"`
}

// jsonLines decodes each JSON value of the file at path into a T.
func jsonLines[T any](path string) ([]T, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []T
	dec := json.NewDecoder(f)
	for {
		var v T
		if err := dec.Decode(&v); errors.Is(err, io.EOF) {
			return out, nil
		} else if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		out = append(out, v)
	}
}

// issueListTotals compares each page's total with its form's count by SQL, for each form of the
// file at formsPath (issue-list-forms' lines) in its order, over the pages of the file at
// pagesPath. A page is equal where it answered 200 with a total that is its form's count, a null
// total for a changed_after form, whose count is null, so a page that answered no total, or a
// changed_after page that answered a number, is not. The first page past a form's end answers its
// total as every other page does, and a form that did not read it does not pass.
func issueListTotals(formsPath, pagesPath string) ([]formTotals, error) {
	forms, err := jsonLines[issueListFormLine](formsPath)
	if err != nil {
		return nil, err
	}
	forms = concreteIssueListForms(forms)
	pages, err := jsonLines[totalsPage](pagesPath)
	if err != nil {
		return nil, err
	}
	out := make([]formTotals, 0, len(forms))
	for _, f := range forms {
		t := formTotals{Form: f.Form}
		for _, p := range pages {
			if p.Form != f.Form {
				continue
			}
			p.Equal = p.Status == http.StatusOK && p.HasTotal && (p.Total == nil) == (p.Count == nil) && (p.Total == nil || *p.Total == *p.Count)
			if t.PagesRead == 0 {
				t.Count = p.Count
			}
			t.PagesRead++
			t.PastEnd = t.PastEnd || p.PastEnd
			if p.Equal {
				t.PagesEqual++
			}
			if !slices.ContainsFunc(t.Totals, func(v *int64) bool { return (v == nil) == (p.Total == nil) && (v == nil || *v == *p.Total) }) {
				t.Totals = append(t.Totals, p.Total)
			}
			if !slices.Contains(t.Statuses, p.Status) {
				t.Statuses = append(t.Statuses, p.Status)
			}
			t.Pages = append(t.Pages, p)
		}
		slices.SortFunc(t.Totals, func(a, b *int64) int {
			switch {
			case a == nil:
				return -1
			case b == nil:
				return 1
			}
			return cmp.Compare(*a, *b)
		})
		slices.Sort(t.Statuses)
		t.Pass = t.PagesRead > 0 && t.PagesEqual == t.PagesRead && t.PastEnd
		out = append(out, t)
	}
	return out, nil
}

// writeIssueListTotals writes the totals as a table: each form's count by SQL, its pages read and
// equal, whether it read the first page past its end, the totals and statuses they answered, and
// its verdict.
func writeIssueListTotals(md *markdown, totals []formTotals) {
	md.line("| Form | Count by SQL | Pages read | Pages equal | Past its end | Totals answered | Statuses | Verdict |")
	md.line("| --- | ---: | ---: | ---: | --- | --- | --- | --- |")
	for _, t := range totals {
		count, answered, statuses := "null", make([]string, len(t.Totals)), make([]string, len(t.Statuses))
		if t.Count != nil {
			count = strconv.FormatInt(*t.Count, 10)
		}
		for i, v := range t.Totals {
			answered[i] = "null"
			if v != nil {
				answered[i] = strconv.FormatInt(*v, 10)
			}
		}
		for i, s := range t.Statuses {
			statuses[i] = strconv.Itoa(s)
		}
		verdict := "FAIL"
		if t.Pass {
			verdict = "pass"
		}
		pastEnd := "not read"
		if t.PastEnd {
			pastEnd = "read"
		}
		md.row(t.Form, count, strconv.Itoa(t.PagesRead), strconv.Itoa(t.PagesEqual), pastEnd, strings.Join(answered, ", "), strings.Join(statuses, ", "), verdict)
	}
}

// runIssueListTotals is `loadgen issue-list-totals`: the totals after c-v2-tenfold's window
// (issueListTotals), which job/issue-list-run.sh's v2_totals runs over the pages it read: each
// form's totals as one JSON array into -json, and their table on stdout. The verdict is each form's
// pass in the array; it exits non-zero only when it cannot read its files or write the array.
func runIssueListTotals(args []string) error {
	fs := flag.NewFlagSet("issue-list-totals", flag.ExitOnError)
	formsPath := fs.String("forms", "", "the forms, as loadgen issue-list-forms prints them, whose totals are given in their order (required)")
	pagesPath := fs.String("pages", "", "the pages the totals read, one JSON line a page, as v2_total_page writes them (required)")
	jsonPath := fs.String("json", "", "the file each form's totals are written to, with its pages and each page's verdict (required)")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *formsPath == "" || *pagesPath == "" || *jsonPath == "" {
		return errors.New("-forms, -pages and -json are required")
	}
	totals, err := issueListTotals(*formsPath, *pagesPath)
	if err != nil {
		return err
	}
	b, err := json.Marshal(totals)
	if err != nil {
		return err
	}
	if err := os.WriteFile(*jsonPath, append(b, '\n'), 0o644); err != nil {
		return err
	}
	var md markdown
	writeIssueListTotals(&md, totals)
	_, err = io.WriteString(os.Stdout, md.String())
	return err
}

// changedAfterLine is the cursor one changed_after line of the mix pages with, as a caller that
// follows the issues' changes does: each request sends as changed_after the changed_through of the
// newest answer of its own line, and the first the corpus's cursor. A read on from a page that
// said changed_complete: false goes in the line's next slot of the open loop, never sooner, since
// a line sends only in its own slots: the cursor moves when an answer is read, and a slot sends
// where it stands. A refusal, as the base answers each new filter (400 QUERY_KEY_UNKNOWN), sends
// the seed cursor again in the next slot; any other failure sends the same cursor again.
type changedAfterLine struct {
	seed int64
	next atomic.Int64
}

func newChangedAfterLine(seed int64) *changedAfterLine {
	c := &changedAfterLine{seed: seed}
	c.next.Store(seed)
	return c
}

// The outcomes of one answer to a changed_after line (changedAfterLine.observe) or to a paging line
// (formPager.observe), which the line's route summary counts (cursorSummary).
const (
	cursorPage    = "page"
	cursorLast    = "last"
	cursorRefusal = "refusal"
	cursorFault   = "fault"
)

// observe moves the line's cursor by one answer, and says which outcome the answer was: a page, a
// 200 whose changed_through the next request sends (never its largest item's last_event_id: a
// read that examined issues past its last match answers a changed_through above it, the horizon
// on its final page); a refusal, a 4xx other than the outage statuses (httpoutage.Is: 408 and
// 429), after which the seed cursor is sent again; or a fault, any other answer (a transport
// error, a body that ended early, a 5xx, a 200 with no changed_through), after which the cursor
// stays where it is.
func (c *changedAfterLine) observe(res callResult) string {
	switch {
	case res.err != nil:
		return cursorFault
	case res.status == http.StatusOK:
		var page struct {
			ChangedThrough *int64 `json:"changed_through"`
		}
		if json.Unmarshal(res.body, &page) != nil || page.ChangedThrough == nil {
			return cursorFault
		}
		c.next.Store(*page.ChangedThrough)
		return cursorPage
	case res.status/100 == 4 && !httpoutage.Is(res.status):
		c.next.Store(c.seed)
		return cursorRefusal
	}
	return cursorFault
}

// formPager is the page a line that pages ({il_page_offset} or {il_page_cursor}) reads next, which
// is how the deployed readers page the /api/v2 issue list: through the form's whole answer, a page
// a request in the line's own slots of the open loop, and then from its first page again. By
// offset (key offset, start 0): each answer's next page is at its offset plus its items, until a
// page holds fewer items than its limit or the offset reaches its total, after which the line
// reads offset 0 again. By cursor (key changed_after, start the corpus's cursor): each answer's
// next page is at its changed_through, until a page says changed_complete: true, after which the
// line reads from the corpus's cursor again. A refusal reads the first page again; any other
// failure reads the same page again. An answer moves the pager only from the page its own request
// read (the key's value in its path), so two requests of one page in flight together move it once,
// and an answer that comes after the pager moved on moves it nowhere.
type formPager struct {
	key    string
	start  int64
	next   atomic.Int64
	total  atomic.Int64
	stride bool
	shift  int64
	mu     sync.Mutex
}

// newFormPager is the pager of a line that uses hole, pageOffsetHole or pageCursorHole, cursor the
// corpus's changed_after cursor, where a cursor pager starts.
func newFormPager(hole string, cursor int64) *formPager {
	p := &formPager{key: "offset"}
	if hole == pageCursorHole {
		p.key, p.start = "changed_after", cursor
	}
	p.next.Store(p.start)
	p.total.Store(-1)
	return p
}

// observe moves the pager by one answer to a request of path, and says which outcome the answer
// was: a page, a 200 whose next page the line reads next; the last page, a 200 after which the line
// reads its first page again; a refusal, a 4xx other than the outage statuses (httpoutage.Is: 408
// and 429), after which it reads its first page again; or a fault, any other answer (a transport
// error, a body that ended early, a 5xx, a 200 that holds no page of the pager's kind), after which
// it reads the same page again.
func (p *formPager) observe(path string, res callResult) string {
	_, query, _ := strings.Cut(path, "?")
	values, err := url.ParseQuery(query)
	if err != nil {
		return cursorFault
	}
	sent, err := strconv.ParseInt(values.Get(p.key), 10, 64)
	switch {
	case err != nil || res.err != nil:
		return cursorFault
	case res.status == http.StatusOK:
		var page struct {
			Items           []struct{} `json:"items"`
			Total           *int64     `json:"total"`
			Limit           int64      `json:"limit"`
			ChangedThrough  *int64     `json:"changed_through"`
			ChangedComplete *bool      `json:"changed_complete"`
		}
		if json.Unmarshal(res.body, &page) != nil {
			return cursorFault
		}
		next, outcome := p.start, cursorLast
		switch {
		case p.key == "changed_after" && (page.ChangedThrough == nil || page.ChangedComplete == nil):
			return cursorFault
		case p.key == "changed_after" && !*page.ChangedComplete:
			next, outcome = *page.ChangedThrough, cursorPage
		case p.key == "offset" && page.Limit <= 0:
			return cursorFault
		case p.key == "offset":
			if page.Total != nil {
				p.total.Store(*page.Total)
			}
			n := int64(len(page.Items))
			if n == page.Limit && (page.Total == nil || sent+n < *page.Total) {
				next, outcome = sent+n, cursorPage
			}
			if p.stride && page.Total != nil {
				p.mu.Lock()
				defer p.mu.Unlock()
				if p.next.Load() != sent {
					return outcome
				}
				pages := max(int64(1), (*page.Total+page.Limit-1)/page.Limit)
				step := max(int64(1), (pages+31)/32)
				last := (pages - 1) * page.Limit
				if sent < last {
					next, outcome = min(last, sent+step*page.Limit), cursorPage
					if sent == 0 && p.shift > 0 {
						next = min(last, p.shift*page.Limit)
					}
				} else {
					p.shift = (p.shift + 1) % step
				}
			}
		}
		p.next.CompareAndSwap(sent, next)
		return outcome
	case res.status/100 == 4 && !httpoutage.Is(res.status):
		p.next.CompareAndSwap(sent, p.start)
		return cursorRefusal
	}
	return cursorFault
}

// cursorSummary is what a changed_after line's answers in the window did to its cursor
// (changedAfterLine.observe), or a paging line's to its pager (formPager.observe): the pages it
// read on from, the refusals after which it sent the first cursor or page again, and the faults
// after which it sent the same one again; and, of a paging line alone, LastPages, the last pages
// after each of which it read its form's answer from the first page again.
type cursorSummary struct {
	Pages     int `json:"pages"`
	Refusals  int `json:"refusals"`
	Faults    int `json:"faults"`
	LastPages int `json:"last_pages,omitempty"`
}

// add counts one answer's outcome.
func (s *cursorSummary) add(outcome string) {
	switch outcome {
	case cursorPage:
		s.Pages++
	case cursorLast:
		s.LastPages++
	case cursorRefusal:
		s.Refusals++
	default:
		s.Faults++
	}
}
