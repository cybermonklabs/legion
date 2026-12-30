package main

import (
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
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

const issueListCorpusFileName = "issue-list-corpus.json"

const issueListTimeout = 140 * time.Second

const (
	encodingIdentity = "identity"
	encodingGzip     = "gzip"
)

const treesWord = "trees"

const dispatchTreesHeader = "Dispatch-Trees"

const issueListUserAgent = "loadgen-issue-list/"

const wholeWord = "whole"

type encodedForm struct {
	gzip      bool
	trees     bool
	whole     bool
	userAgent string
	keep      bool
	perSecond int64
	pager     *formPager
	cycle     string
}

func parseEncodedForm(caller string, words []string) (*encodedForm, error) {
	if len(words) == 0 {
		return nil, nil
	}
	f := &encodedForm{userAgent: issueListUserAgent + caller}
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
		case wholeWord:
			f.whole = true
		default:
			return nil, fmt.Errorf("%q after the encoding is not %s, %s or a value cycle", word, treesWord, wholeWord)
		}
	}
	if f.whole && f.cycle != "" {
		return nil, fmt.Errorf("a form that names %s names no value cycle", wholeWord)
	}
	return f, nil
}

func (f *encodedForm) setHeaders(h http.Header) {
	if f.gzip {
		h.Set("Accept-Encoding", encodingGzip)
	}
	if f.trees {
		h.Set(dispatchTreesHeader, "1")
	}
}

func (f *encodedForm) agent(value, path string) string {
	if value == "" {
		return f.userAgent
	}
	_, query, _ := strings.Cut(path, "?")
	page, _ := url.ParseQuery(query)
	return f.userAgent + "/" + page.Get("offset") + "/" + strconv.FormatInt(f.pager.total.Load(), 10) + "/" + page.Get("limit")
}

func issueListFormOf(agent string) (form string, ok bool) {
	if _, _, tag, numbered := requestAgentParts(agent); numbered {
		agent = tag
	}
	return strings.CutPrefix(agent, issueListUserAgent)
}

func (f *encodedForm) read(resp *http.Response) ([]byte, int64, error) {
	wire := &countedReader{r: resp.Body}
	if !f.keep && resp.StatusCode/100 == 2 {
		_, err := io.Copy(io.Discard, wire)
		return nil, wire.n, err
	}
	body, err := decodedBody(resp, wire)
	if err != nil {
		return nil, wire.n, err
	}
	b, err := io.ReadAll(body)
	return b, wire.n, err
}

func decodedBody(resp *http.Response, wire io.Reader) (io.Reader, error) {
	if resp.Header.Get("Content-Encoding") != encodingGzip {
		return wire, nil
	}
	return gzip.NewReader(wire)
}

type countedReader struct {
	r io.Reader
	n int64
}

func (c *countedReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func (rt *route) send(ctx context.Context, a *api, path string, w who, userAgent string) (callResult, string) {
	res, _ := a.sendRoute(ctx, rt, path, w, userAgent)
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

func (r *route) nextRequest() *route {
	if r.cycle == nil {
		return r
	}
	c := r.cycle
	request := &c.routes[c.order[c.next]]
	c.next = (c.next + 1) % len(c.order)
	return request
}

func resetIssueListCycles(mix routeMix, group int) {
	for i := range mix.Routes {
		rt := &mix.Routes[i]
		if rt.cycle == nil || rt.Group != group {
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

const changedAfterHole = "il_changed_after"

const largestPriorityHole = "il_largest_priority"

const (
	pageOffsetHole = "il_page_offset"
	pageCursorHole = "il_page_cursor"
)

const issueListPriorities = 12

func priorityHole(place int) string { return "il_priority_" + strconv.Itoa(place) }

type v2Reader struct {
	mark     string
	identity requestReader
	person   string
}

var (
	v2OutsideReader      = v2Reader{identity: identityToken}
	v2EveryProjectReader = v2Reader{mark: "listed-", identity: identityPerson, person: "person-7"}
	v2RestrictedReader   = v2Reader{mark: "restricted-", identity: identityPerson, person: issueListRestrictedReader}
	v2WalkReader         = v2Reader{mark: "walk-", identity: identityPerson, person: issuelistseed.LargestProjectReader}
)

const issueListRestrictedReader = "person-10"

func restrictedReaderProject(c issuelistseed.Corpus) issuelistseed.ProjectSize {
	for _, p := range slices.Backward(c.Projects) {
		if p.Issues > 0 {
			return p
		}
	}
	return issuelistseed.ProjectSize{}
}

func laterPriorityHoles() []string {
	var holes []string
	for place := 2; place <= issueListPriorities; place++ {
		holes = append(holes, priorityHole(place))
	}
	return holes
}

var issueListPlaceholders = append([]string{
	"il_big_project", "il_project_2243", "il_project_108", "il_project_12_to_49", "il_one_issue_project", "il_restricted_project",
	"il_subtree_869", "il_subtree_869_project", "il_largest_subtree", "il_largest_subtree_project", "il_parent_20", "il_leaf",
	largestPriorityHole, "il_open_priority", "il_keys_100", changedAfterHole, "il_after_every_update",
	"il_updated_from", "il_updated_to", "il_closed_from", "il_closed_to", pageOffsetHole, pageCursorHole,
	"il_big_last_offset_50", "il_big_last_offset_250",
}, laterPriorityHoles()...)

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
	lastOffset := func(limit int) string {
		i := slices.IndexFunc(c.Projects, func(p issuelistseed.ProjectSize) bool { return p.Key == c.LargestProject })
		if i < 0 || c.Projects[i].Issues == 0 {
			return ""
		}
		return strconv.Itoa((c.Projects[i].Issues - 1) / limit * limit)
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
		"il_big_last_offset_50":      lastOffset(50),
		"il_big_last_offset_250":     lastOffset(250),
	}
	for at, hole := range laterPriorityHoles() {
		if at+1 < len(c.Priorities) {
			values[hole] = c.Priorities[at+1].ID
		}
	}
	for hole, value := range values {
		values[hole] = url.QueryEscape(value)
	}
	values["il_keys_100"] = keys
	return values
}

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

func routesUseIssueList(mixes ...routeMix) bool {
	return slices.ContainsFunc(issueListPlaceholders, func(hole string) bool { return routesUseHole(hole, mixes...) })
}

func isIssueListHole(hole string) bool { return slices.Contains(issueListPlaceholders, hole) }

func isPagingHole(hole string) bool {
	return hole == changedAfterHole || hole == pageOffsetHole || hole == pageCursorHole
}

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

type issueListFormLine struct {
	Form         string               `json:"form"`
	Rate         float64              `json:"rate"`
	Group        int                  `json:"group,omitempty"`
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
		line := issueListFormLine{Form: rt.Caller, Rate: rt.Weight, Group: rt.Group, Path: rt.render(seedIssue{}, "", nil, ""), Identity: ident,
			Encoding: encoding, Trees: rt.form.trees, PriorityPage: templateForm(rt.Template).priorityPage}
		if rt.cycle != nil {
			for _, request := range rt.cycle.routes {
				line.Values = append(line.Values, issueListValueLine{Form: request.Caller, Value: request.value, Path: request.render(seedIssue{}, "", nil, "")})
			}
		}
		out = append(out, line)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("route mix %s names no form of the issue list (a line with an encoding)", mix.Source)
	}
	return out, nil
}

func runIssueListForms(args []string) error {
	fs := newCommandFlagSet("issue-list-forms", "-mix <path> [flags]",
		"Prints each scheduled form of a mix with its nested value paths over the issue list's corpus.")
	mixPath := fs.String("mix", "", "the route mix whose forms are printed, each line that names an encoding (routes-INFRA-7548.txt) (required)")
	corpusPath := fs.String("issue-list-corpus", "", "the issue list's corpus, whose values the {il_...} placeholders take (default $LOADTEST_ROOT/"+issueListCorpusFileName+", which loadgen seed-issue-lists writes)")
	concrete := fs.Bool("concrete-values", false, "enumerate every value path instead of aggregate scheduled forms; cycling values have no scheduled rate")
	if err := parseCommandFlags(fs, args); err != nil {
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

func runIssueListTotals(args []string) error {
	fs := newCommandFlagSet("issue-list-totals", "-forms <path> -pages <path> -json <path>",
		"Compares each page's total with its form's count by SQL, writes each form's verdict to -json and prints their table.")
	formsPath := fs.String("forms", "", "the forms, as loadgen issue-list-forms prints them, whose totals are given in their order (required)")
	pagesPath := fs.String("pages", "", "the pages the totals read, one JSON line a page, as v2_total_page writes them (required)")
	jsonPath := fs.String("json", "", "the file each form's totals are written to, with its pages and each page's verdict (required)")
	if err := parseCommandFlags(fs, args); err != nil {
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

type changedAfterLine struct {
	seed int64
	next atomic.Int64
}

func newChangedAfterLine(seed int64) *changedAfterLine {
	c := &changedAfterLine{seed: seed}
	c.next.Store(seed)
	return c
}

const (
	cursorPage    = "page"
	cursorLast    = "last"
	cursorRefusal = "refusal"
	cursorFault   = "fault"
)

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

type formPager struct {
	key    string
	start  int64
	next   atomic.Int64
	total  atomic.Int64
	stride bool
	shift  int64
	mu     sync.Mutex
}

func newFormPager(hole string, cursor int64) *formPager {
	p := &formPager{key: "offset"}
	if hole == pageCursorHole {
		p.key, p.start = "changed_after", cursor
	}
	p.next.Store(p.start)
	p.total.Store(-1)
	return p
}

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

type cursorSummary struct {
	Pages     int `json:"pages"`
	Refusals  int `json:"refusals"`
	Faults    int `json:"faults"`
	LastPages int `json:"last_pages,omitempty"`
}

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
