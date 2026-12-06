package replay

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// The recorder reads Dispatch by three routes and no other, and by none of them as of a time:
//
//   - GET /api/v1/issues/resolve?ref=<repo>#<n>, once for each pull request, which names the
//     issue Dispatch attributes it to now;
//   - GET /api/v1/issues/<KEY>/events, paged by seq (indexed on the issue and its seq), of each
//     candidate issue of a pull request, of each issue an attribution move names and of each
//     ancestor of an issue read; the whole log of an issue gives its creation time, its fields
//     over time and the attribution moves of the pull requests;
//   - GET /api/v1/projects, once.
//
// It never reads GET /api/v1/issues/<KEY>, which builds the issue's asks, documents, children,
// progress and blocks, nor sends as_of, which builds a shadow of the whole event log.

// eventPage is how many events one read of an issue's log asks for.
const eventPage = 200

// issueStateEvents are the event types of an issue's log the recorder reads besides the
// attribution moves (delivery.AttributionEventType): the whole-issue events, whose payload is the
// issue as the write left it.
var issueStateEvents = []string{"issue.created", "issue.updated", "issue.closed"}

// excludedEventTypes is the exclude_types of an issue's event reads: the comment, artifact, ask,
// result, message, handoff, block, child, thread and suggestion events, the claim, release, role
// holder and deploy events of an issue, decision.kept and role.undelivered, which carry no field
// the record holds. Dispatch takes at most 50 and refuses a type it does not write, so the list
// is cut from contracts.DispatchEventTypes.
var excludedEventTypes = func() string {
	prefixes := []string{"comment.", "artifact.", "ask.", "result.", "message.", "handoff.", "block.", "child.", "thread.", "suggestion."}
	others := []string{"issue.role_holders_changed", "issue.claimed", "issue.released", "issue.deployed", "decision.kept", "role.undelivered"}
	var types []string
	for _, kind := range contracts.DispatchEventTypes {
		if len(types) < 50 && (slices.Contains(others, kind) || slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(kind, p) })) {
			types = append(types, kind)
		}
	}
	return strings.Join(types, ",")
}()

// issueKeyPattern is a Dispatch issue key in text, as Dispatch's attribution reads one
// (delivery's issueKeyCandidate), and dispatchTrailerLine a `Dispatch:` trailer line of a body
// (delivery's dispatchTrailer).
var (
	issueKeyPattern     = regexp.MustCompile(`\b[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*\b`)
	dispatchTrailerLine = regexp.MustCompile(`(?im)^[ \t]*dispatch:[ \t]+(.*)$`)
)

// dispatchIssue is an issue as a whole-issue event's payload carries it.
type dispatchIssue struct {
	Project       string  `json:"project"`
	Number        int     `json:"number"`
	Status        string  `json:"status"`
	Priority      *int    `json:"priority"`
	Rank          string  `json:"rank"`
	Parent        *string `json:"parent"`
	Repo          *string `json:"repo"`
	ExternalLinks []struct {
		URL string `json:"url"`
	} `json:"external_links"`
}

// state is the issue's fields from at on.
func (i dispatchIssue) state(at time.Time) IssueAt {
	s := IssueAt{At: at, Priority: i.Priority, Rank: i.Rank, Status: i.Status}
	if i.Parent != nil {
		s.Parent = *i.Parent
	}
	if i.Repo != nil {
		s.Repo = *i.Repo
	}
	for _, link := range i.ExternalLinks {
		s.ExternalLinks = append(s.ExternalLinks, link.URL)
	}
	return s
}

// dispatchEvent is an event of an issue's log.
type dispatchEvent struct {
	Seq       int             `json:"seq"`
	Type      string          `json:"type"`
	CreatedAt time.Time       `json:"created_at"`
	Payload   json.RawMessage `json:"payload"`
}

// attributionMove is one issue.pull_request_attribution_changed event of a pull request: at At,
// the event's Seq, it moved from the issue From to the issue To ("" for none).
type attributionMove struct {
	At       time.Time
	Seq      int
	From, To string
}

// issueRead is one issue the recorder read, or failed to read.
type issueRead struct {
	issue  Issue
	failed error
	moves  []issueMove
	// empty is whether the issue's event log holds no event: Dispatch holds no issue of the key.
	// late is whether its first state is at or after To: the issue did not exist in the window.
	empty, late bool
}

type issueMove struct {
	n    int
	move attributionMove
}

// resolution is Dispatch's answer, as of the read, to which issue a pull request is attributed
// to: key "" where Dispatch answers none, err where the read failed.
type resolution struct {
	key string
	err error
}

// readAttribution asks Dispatch, once for each pull request, which issue it is attributed to now
// (the resolve, without as_of), and wants the issues whose event logs may hold the pull request's
// attribution: that issue, and each Dispatch key its head branch, its body's `Dispatch:` trailer
// and its titles name. readIssues reads their logs and folds the attribution out of them.
func (r *recorder) readAttribution(ctx context.Context) error {
	resolved := make([]resolution, len(r.pulls))
	err := r.runParallel(ctx, max(r.opt.DispatchConcurrency, 1), len(r.pulls), func(ctx context.Context, sub *recorder, i int) error {
		res := sub.resolve(ctx, r.pulls[i])
		if res.err != nil && fatal(ctx, res.err) {
			return res.err
		}
		resolved[i] = res
		return nil
	})
	if err != nil {
		return err
	}
	for i, p := range r.pulls {
		p.resolved = resolved[i]
		if p.resolved.err != nil {
			r.note("the Dispatch issue of #%d: its resolve is unread: %v", p.Number, p.resolved.err)
		}
		if p.resolved.key != "" {
			r.need(p.resolved.key)
		}
		p.candidates = p.candidateKeys()
		for _, key := range p.candidates {
			r.want(key)
		}
	}
	return nil
}

// resolve is the issue Dispatch attributes p to now.
func (r *recorder) resolve(ctx context.Context, p *pullRead) resolution {
	query := url.Values{"ref": {fmt.Sprintf("%s#%d", r.rec.Repo, p.Number)}}
	var answer struct {
		Key string `json:"key"`
	}
	switch err := r.get(ctx, "/api/v1/issues/resolve?"+query.Encode(), &answer); {
	case errors.Is(err, ErrNotFound):
		return resolution{}
	case err != nil:
		return resolution{err: err}
	}
	return resolution{key: answer.Key}
}

// candidateKeys are the issue keys whose event logs may hold an attribution of p: the issue its
// resolve names, then the keys its head branch, its body's `Dispatch:` trailer and its titles, the
// opening's and each change's, name.
func (p *pullRead) candidateKeys() []string {
	var keys []string
	add := func(found ...string) {
		for _, key := range found {
			if key != "" && !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
	}
	add(p.resolved.key)
	add(issueKeyPattern.FindAllString(strings.ToUpper(p.HeadRefName), -1)...)
	bodies := []string{p.Body}
	for _, b := range p.pull.Bodies {
		bodies = append(bodies, b.Text)
	}
	for _, body := range bodies {
		for _, line := range dispatchTrailerLine.FindAllStringSubmatch(body, -1) {
			add(issueKeyPattern.FindAllString(line[1], -1)...)
		}
	}
	titles := []string{p.Title}
	for _, t := range p.pull.Titles {
		titles = append(titles, t.Text)
	}
	for _, title := range titles {
		add(issueKeyPattern.FindAllString(title, -1)...)
	}
	return keys
}

// want asks readIssues to read the issue key.
func (r *recorder) want(key string) {
	if _, read := r.issues[key]; !read && !slices.Contains(r.wanted, key) {
		r.wanted = append(r.wanted, key)
	}
}

// need wants the issue key, which a resolve, an attribution move or an issue's parent names: the
// record must hold the issue, or its Unread.
func (r *recorder) need(key string) {
	r.named[key] = true
	r.want(key)
}

// readIssues reads the event log of each wanted issue, and of each issue its states name as a
// parent or its attribution moves name, until every one is read. It then settles which issues
// the record holds and folds each pull request's attribution over time.
func (r *recorder) readIssues(ctx context.Context) error {
	population := make(map[int]bool, len(r.pulls))
	for _, p := range r.pulls {
		population[p.Number] = true
	}
	for len(r.wanted) > 0 {
		wave := r.wanted
		r.wanted = nil
		// Hold every key of the wave before reading, so moves or parents within the wave do not
		// queue a key twice.
		for _, key := range wave {
			r.issues[key] = &issueRead{}
		}
		reads := make([]*issueRead, len(wave))
		err := r.runParallel(ctx, max(r.opt.DispatchConcurrency, 1), len(wave), func(ctx context.Context, sub *recorder, i int) error {
			key := wave[i]
			read, err := sub.readIssue(ctx, key, population)
			if err != nil {
				if fatal(ctx, err) {
					return err
				}
				sub.note("the issue %s: unread: %v", key, err)
				read = &issueRead{failed: err}
			}
			reads[i] = read
			return nil
		})
		if err != nil {
			return err
		}
		for i, key := range wave {
			read := reads[i]
			r.issues[key] = read
			for _, m := range read.moves {
				if !slices.ContainsFunc(r.moves[m.n], func(held attributionMove) bool {
					return held.At.Equal(m.move.At) && held.From == m.move.From && held.To == m.move.To
				}) {
					r.moves[m.n] = append(r.moves[m.n], m.move)
				}
				for _, named := range []string{m.move.From, m.move.To} {
					if named != "" {
						r.need(named)
					}
				}
			}
			read.moves = nil
			for _, s := range read.issue.States {
				if s.Parent != "" {
					r.need(s.Parent)
				}
			}
		}
	}
	r.settleIssues()
	r.foldAttributions()
	r.unreadIssues()
	return nil
}

// settleIssues decides which of the issues read the record holds. An issue whose log holds no
// event is no Dispatch issue: where the record must hold it (a resolve, a move or a state names
// it) it is unread, else it is dropped, as is an issue created at or after To.
func (r *recorder) settleIssues() {
	var unheld, late []string
	for _, key := range slices.Sorted(maps.Keys(r.issues)) {
		read := r.issues[key]
		switch {
		case read.empty && r.named[key]:
			read.failed = fmt.Errorf("Dispatch's event log of %s holds no event", key)
			r.note("the issue %s: unread: %v", key, read.failed)
		case read.empty:
			unheld = append(unheld, key)
			delete(r.issues, key)
		case read.late:
			late = append(late, key)
			delete(r.issues, key)
		}
	}
	if len(unheld) > 0 {
		r.note("%s, which a pull request's head branch, title or body names, hold no event in Dispatch's event logs: they are no Dispatch issue and the record holds none of them", strings.Join(unheld, ", "))
	}
	if len(late) > 0 {
		r.note("%s, which a pull request's head branch, title, body or resolve, or an attribution move, names, were created at or after %s: the record holds none of them", strings.Join(late, ", "), stamp(r.rec.To))
	}
}

// readIssue reads the whole event log of the issue key, paged by seq: each whole-issue event
// gives the issue's fields at the event's time (the first is its creation), and each attribution
// move of a pull request of the population is kept. A log with no event is an issue read empty.
func (r *recorder) readIssue(ctx context.Context, key string, population map[int]bool) (*issueRead, error) {
	issue := Issue{Key: key}
	var moves []issueMove
	after := 0
	for {
		query := url.Values{"order": {"asc"}, "after": {strconv.Itoa(after)}, "limit": {strconv.Itoa(eventPage)}, "exclude_types": {excludedEventTypes}}
		var page []dispatchEvent
		if err := r.get(ctx, "/api/v1/issues/"+url.PathEscape(key)+"/events?"+query.Encode(), &page); err != nil {
			if errors.Is(err, ErrNotFound) && after == 0 {
				return &issueRead{empty: true}, nil
			}
			return nil, err
		}
		for _, e := range page {
			if e.Seq <= after {
				return nil, refuse("Dispatch's event log of %s answers seq %d on the page after seq %d", key, e.Seq, after)
			}
			after = e.Seq
			switch {
			case slices.Contains(issueStateEvents, e.Type):
				var payload dispatchIssue
				if err := json.Unmarshal(e.Payload, &payload); err != nil {
					return nil, fmt.Errorf("decode the %s event %d of %s: %w", e.Type, e.Seq, key, err)
				}
				at := e.CreatedAt
				if n := len(issue.States); n > 0 {
					at = latest(at, issue.States[n-1].At)
				}
				issue.States = append(issue.States, payload.state(at))
				issue.Project, issue.Number = cmp.Or(issue.Project, payload.Project), cmp.Or(issue.Number, payload.Number)
			case e.Type == delivery.AttributionEventType:
				var payload struct {
					Repo   string  `json:"repo"`
					Number int     `json:"number"`
					From   *string `json:"from"`
					To     *string `json:"to"`
				}
				if err := json.Unmarshal(e.Payload, &payload); err != nil {
					return nil, fmt.Errorf("decode the %s event %d of %s: %w", e.Type, e.Seq, key, err)
				}
				if strings.EqualFold(payload.Repo, r.rec.Repo) && population[payload.Number] {
					moves = append(moves, issueMove{
						n:    payload.Number,
						move: attributionMove{At: e.CreatedAt, Seq: e.Seq, From: deref(payload.From), To: deref(payload.To)},
					})
				}
			}
		}
		if len(page) < eventPage {
			break
		}
	}
	switch {
	case after == 0:
		return &issueRead{empty: true}, nil
	case len(issue.States) == 0:
		return nil, fmt.Errorf("Dispatch's event log of %s holds no event that carries its fields", key)
	}
	project, number, _ := strings.Cut(key, "-")
	issue.Project, issue.Number = cmp.Or(issue.Project, project), cmp.Or(issue.Number, atoi(number))
	issue.States = keepBefore(issue.States, func(s IssueAt) time.Time { return s.At }, r.rec.To)
	switch {
	case len(issue.States) == 0:
		return &issueRead{late: true, moves: moves}, nil
	case !projectPattern.MatchString(issue.Project) || issue.Number <= 0:
		return nil, fmt.Errorf("Dispatch answers %s in the project %q with the number %d", key, issue.Project, issue.Number)
	}
	for _, s := range issue.States {
		if s.Priority != nil && (*s.Priority < 0 || *s.Priority > 3) {
			return nil, fmt.Errorf("Dispatch answers %s with the priority %d at %s, outside 0 to 3", key, *s.Priority, stamp(s.At))
		}
	}
	return &issueRead{issue: issue, moves: moves}, nil
}

// deref is *s, "" for nil.
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// attributionSource is how a pull request's attribution was decided, for foldAttributions' notes.
type attributionSource int

const (
	// attributionNoted is a source whose note foldAttribution made for the pull request alone.
	attributionNoted attributionSource = iota
	attributionByEvents
	attributionNone
)

// foldAttributions folds each pull request's attribution over time and notes how each was decided,
// the common cases once for all the pull requests they decided.
func (r *recorder) foldAttributions() {
	var byEvents, none []string
	for _, p := range r.pulls {
		switch r.foldAttribution(p) {
		case attributionByEvents:
			byEvents = append(byEvents, "#"+strconv.Itoa(p.Number))
		case attributionNone:
			none = append(none, "#"+strconv.Itoa(p.Number))
		}
	}
	if len(byEvents) > 0 {
		r.note("the attribution of %s is that of the issue.pull_request_attribution_changed events in the event logs of the candidate issues (the issue Dispatch's resolve names now, the keys its head branch, titles and body's Dispatch: trailer name, and the issues those events name) and their ancestors: each event moves it at its own time, and before the first it was the first event's from", strings.Join(byEvents, ", "))
	}
	if len(none) > 0 {
		r.note("the attribution of %s is none, read and found none: no candidate's event log holds an attribution event of it and Dispatch's resolve names no issue", strings.Join(none, ", "))
	}
}

// foldAttribution is p's attribution over time: its attribution events' moves, each at its own
// time, where the event logs of its candidates hold any; else the issue Dispatch's resolve names,
// from the first state of its log that holds an external link naming p's URL; else none. A
// candidate whose log is unread makes the attribution unread. It answers how it was decided.
func (r *recorder) foldAttribution(p *pullRead) attributionSource {
	n, resolved := p.Number, p.resolved
	moves := r.moves[n]
	slices.SortFunc(moves, func(a, b attributionMove) int { return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.Seq, b.Seq)) })
	unread := func() {
		r.addUnread(Unread{Fact: fmt.Sprintf("the Dispatch issue of #%d", n), Pull: n, Kind: UnreadAttribution, From: p.CreatedAt, To: r.rec.To})
	}
	var entries []AttributionAt
	source := attributionNoted
	switch {
	case len(moves) > 0:
		source = attributionByEvents
		entries = attributionByMoves(p, moves, r.rec.To)
		if final := moves[len(moves)-1].To; resolved.key != "" && resolved.key != final {
			r.note("#%d: Dispatch's event log attributes it to %q where its resolve names %s now; the event log's stands", n, final, resolved.key)
		}
	case resolved.err != nil:
		unread()
		r.note("#%d: no candidate's event log holds an attribution event of it and its resolve is unread: its attribution is unread", n)
	case resolved.key == "":
		source = attributionNone
		entries = []AttributionAt{{At: p.CreatedAt}}
	default:
		entries = r.attributionByLink(p)
	}
	for _, e := range entries {
		if k := len(p.pull.Attribution); k == 0 || p.pull.Attribution[k-1].Issue != e.Issue {
			p.pull.Attribution = append(p.pull.Attribution, e)
		}
	}
	var unreadKeys []string
	for _, key := range p.candidates {
		if read := r.issues[key]; read != nil && read.failed != nil && !slices.ContainsFunc(p.pull.Attribution, func(a AttributionAt) bool { return a.Issue == key }) {
			unreadKeys = append(unreadKeys, key)
		}
	}
	if len(unreadKeys) > 0 {
		unread()
		r.note("#%d: the event logs of %s are unread and name it in no attribution of its own, so its attribution is unread", n, strings.Join(unreadKeys, ", "))
	}
	return source
}

// attributionByMoves is the attribution of p by its attribution moves, sorted: at its opening the
// issue the last move up to then moved it to, or the first move's from where none was made yet,
// then each move before to at its own time.
func attributionByMoves(p *pullRead, moves []attributionMove, to time.Time) []AttributionAt {
	issue := moves[0].From
	if m, ok := last(moves, func(m attributionMove) time.Time { return m.At }, p.CreatedAt); ok {
		issue = m.To
	}
	entries := []AttributionAt{{At: p.CreatedAt, Issue: issue}}
	for _, m := range moves {
		if m.At.After(p.CreatedAt) && m.At.Before(to) {
			entries = append(entries, AttributionAt{At: m.At, Issue: m.To})
		}
	}
	return entries
}

// attributionByLink is the attribution of p where no candidate's event log holds an attribution
// event of it, and Dispatch's resolve names an issue: that issue from the first state of its log
// whose external links name p's URL. Where its log holds no such link, or the issue is not in the
// record, p is attributed to none; where its log is unread the attribution is to it, unread.
func (r *recorder) attributionByLink(p *pullRead) []AttributionAt {
	n, key := p.Number, p.resolved.key
	none := []AttributionAt{{At: p.CreatedAt}}
	read := r.issues[key]
	switch {
	case read == nil:
		r.note("#%d: no attribution event of it exists and Dispatch's resolve names %s, created at or after %s: its attribution is none", n, key, stamp(r.rec.To))
		return none
	case read.failed != nil:
		r.note("#%d: no attribution event of it exists and the event log of %s, which Dispatch's resolve names, is unread: its attribution to %s is unread", n, key, key)
		return []AttributionAt{{At: p.CreatedAt, Issue: key}}
	}
	k := slices.IndexFunc(read.issue.States, func(s IssueAt) bool {
		return slices.ContainsFunc(s.ExternalLinks, func(link string) bool { return sameURL(link, p.URL) })
	})
	if k < 0 {
		r.note("#%d: no attribution event of it exists and no state in the event log of %s, which Dispatch's resolve names, holds an external link naming its URL: its attribution is none", n, key)
		return none
	}
	from := read.issue.States[k].At
	r.note("#%d: no attribution event of it exists: its attribution is %s, which Dispatch's resolve names, from %s, the first state of its event log with an external link naming its URL", n, key, stamp(latest(from, p.CreatedAt)))
	if !from.After(p.CreatedAt) {
		return []AttributionAt{{At: p.CreatedAt, Issue: key}}
	}
	return []AttributionAt{{At: p.CreatedAt}, {At: from, Issue: key}}
}

// sameURL is whether two URLs are one, whatever their case and trailing slash.
func sameURL(a, b string) bool {
	return strings.EqualFold(strings.TrimSuffix(a, "/"), strings.TrimSuffix(b, "/"))
}

// unreadIssues records each issue whose reads failed as an Unread of kind issue over the window,
// held in the record with its key alone so that the Unread names an issue of the record, and makes
// the attribution of each pull request unread over each span it names that issue or an issue with
// it among its ancestors.
func (r *recorder) unreadIssues() {
	failed := map[string]bool{}
	for key, read := range r.issues {
		if read.failed == nil {
			continue
		}
		failed[key] = true
		project, number, _ := strings.Cut(key, "-")
		read.issue = Issue{Key: key, Project: project, Number: atoi(number)}
		first := r.rec.From
		for _, p := range r.pulls {
			for _, a := range p.pull.Attribution {
				if a.Issue == key {
					first = earliest(first, a.At)
				}
			}
		}
		read.issue.States = []IssueAt{{At: first}}
		r.addUnread(Unread{Fact: "the Dispatch issue " + key, Issue: key, Kind: UnreadIssue, From: r.rec.From, To: r.rec.To})
	}
	if len(failed) == 0 {
		return
	}
	for grew := true; grew; {
		grew = false
		for key, read := range r.issues {
			if failed[key] {
				continue
			}
			for _, s := range read.issue.States {
				if failed[s.Parent] {
					failed[key], grew = true, true
					break
				}
			}
		}
	}
	for _, p := range r.pulls {
		attribution := p.pull.Attribution
		for k, a := range attribution {
			if !failed[a.Issue] {
				continue
			}
			to := r.rec.To
			if k+1 < len(attribution) {
				to = attribution[k+1].At
			}
			r.addUnread(Unread{Fact: fmt.Sprintf("the Dispatch issue of #%d", p.Number), Pull: p.Number, Kind: UnreadAttribution, From: a.At, To: to})
		}
	}
	for _, key := range slices.Sorted(maps.Keys(r.issues)) {
		if read := r.issues[key]; read.failed == nil && failed[key] {
			r.note("%s: an issue above it on its parent chain is unread, so the attribution to it is unread", key)
		}
	}
}

// atoi is s as a number, 0 where it is none.
func atoi(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}

// readProjects reads the projects of the record's issues with their default repositories, as
// Dispatch answers them at ReadAt (the route holds no history). A failed read is noted: the
// replay reads no project's repository.
func (r *recorder) readProjects(ctx context.Context) error {
	wanted := map[string]bool{}
	for _, read := range r.issues {
		wanted[read.issue.Project] = true
	}
	if len(wanted) == 0 {
		return nil
	}
	var projects []struct {
		Key         string  `json:"key"`
		DefaultRepo *string `json:"default_repo"`
	}
	if err := r.get(ctx, "/api/v1/projects", &projects); err != nil {
		if fatal(ctx, err) {
			return err
		}
		r.note("the Dispatch projects: unread: %v", err)
		return nil
	}
	for _, p := range projects {
		if wanted[p.Key] {
			r.rec.Projects = append(r.rec.Projects, Project{Key: p.Key, DefaultRepo: deref(p.DefaultRepo)})
		}
	}
	slices.SortFunc(r.rec.Projects, func(a, b Project) int { return cmp.Compare(a.Key, b.Key) })
	r.note("each project's DefaultRepo is as Dispatch answered it at ReadAt")
	return nil
}
