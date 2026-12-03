package replay

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The recorder's Dispatch reads, after the ScaleWindowSim collector's Part 3: Dispatch's
// attribution of each pull request at each time it changed (the resolve of its URL as of that
// time, else the keys its branch, its body's trailer and its title name), corrected by the
// issue.pull_request_attribution_changed events of the issues read; and each attributed issue's
// fields over time from its event log, with every ancestor's.

// The event types of an issue's log the recorder reads: the whole-issue events, whose payload is
// the issue as the write left it (asof's issue state types), and the attribution moves.
const (
	attributionEventType = "issue.pull_request_attribution_changed"
	eventPage            = 200
)

var issueStateEvents = []string{"issue.created", "issue.updated", "issue.closed"}

// excludedEventTypes is the exclude_types of an issue's event reads: the comment, document, ask,
// result, message, handoff, block, child, thread and suggestion events and the claim and role
// holder events, which carry no field the record holds. Dispatch takes at most 50 and refuses a
// type it does not write, so the list is cut from contracts.DispatchEventTypes.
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

// dispatchIssue is an issue as Dispatch answers it, and as a whole-issue event's payload carries
// it.
type dispatchIssue struct {
	Key           string    `json:"key"`
	Project       string    `json:"project"`
	Number        int       `json:"number"`
	Status        string    `json:"status"`
	Priority      *int      `json:"priority"`
	Rank          string    `json:"rank"`
	Parent        *string   `json:"parent"`
	Repo          *string   `json:"repo"`
	CreatedAt     time.Time `json:"created_at"`
	LastSeq       int       `json:"last_seq"`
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

// sameFields is whether two states hold the same fields, whatever their times.
func sameFields(a, b IssueAt) bool {
	a.At, b.At = time.Time{}, time.Time{}
	return (a.Priority == nil) == (b.Priority == nil) && (a.Priority == nil || *a.Priority == *b.Priority) &&
		a.Rank == b.Rank && a.Parent == b.Parent && a.Repo == b.Repo && a.Status == b.Status && slices.Equal(a.ExternalLinks, b.ExternalLinks)
}

// dispatchEvent is an event of an issue's log.
type dispatchEvent struct {
	Seq       int             `json:"seq"`
	Type      string          `json:"type"`
	CreatedAt time.Time       `json:"created_at"`
	Payload   json.RawMessage `json:"payload"`
}

// attributionMove is an issue.pull_request_attribution_changed event: pull request Number of Repo
// moved from the issue From to the issue To ("" for none) at At.
type attributionMove struct {
	At       time.Time
	Seq      int
	From, To string
}

// birth is an issue key's creation time as Dispatch answers it now, held false where Dispatch
// holds no such issue.
type birth struct {
	at   time.Time
	held bool
}

// issueRead is one issue the recorder read, or failed to read.
type issueRead struct {
	issue  Issue
	failed error
	moves  []issueMove
}

type issueMove struct {
	n    int
	move attributionMove
}

// resolvedAt is Dispatch's attribution of a pull request at one time, as the recorder asked it:
// read false where the reads failed.
type resolvedAt struct {
	at       time.Time
	key      string
	read     bool
	fallback string
}

// readAttribution asks Dispatch which issue each pull request was attributed to at its opening,
// at From, and at each change of its head, base, title or state in the window: the issue whose
// external link was its URL then (resolve as of that time), else the first key its head branch,
// its body's `Dispatch:` trailer or its title names that Dispatch held then. It wants each issue
// named, for readIssues.
func (r *recorder) readAttribution(ctx context.Context) error {
	type job struct {
		p *pullRead
		t time.Time
	}
	var jobs []job
	for _, p := range r.pulls {
		for _, t := range r.attributionTimes(p) {
			jobs = append(jobs, job{p: p, t: t})
		}
	}
	r.resolveAttempts = len(jobs)
	type result struct {
		resolved resolvedAt
		err      error
	}
	results := make([]result, len(jobs))
	err := r.runParallel(ctx, len(jobs), func(ctx context.Context, sub *recorder, i int) error {
		resolved, err := sub.resolve(ctx, jobs[i].p, jobs[i].t)
		if err != nil && fatal(ctx, err) {
			return err
		}
		results[i] = result{resolved: resolved, err: err}
		return nil
	})
	if err != nil {
		return err
	}
	for i, j := range jobs {
		res := results[i]
		if res.err != nil {
			r.note("the Dispatch issue of #%d at %s: unread: %v", j.p.Number, stamp(j.t), res.err)
		}
		j.p.resolved = append(j.p.resolved, res.resolved)
		if res.resolved.key != "" {
			r.want(res.resolved.key)
		}
	}
	return nil
}

// attributionTimes is each time the recorder asks Dispatch for p's attribution: its opening,
// From where it opened before, and each change of its head, base, title or state after both and
// before To.
func (r *recorder) attributionTimes(p *pullRead) []time.Time {
	pull := &p.pull
	times := []time.Time{p.CreatedAt}
	if p.CreatedAt.Before(r.rec.From) {
		times = append(times, r.rec.From)
	}
	start := latest(p.CreatedAt, r.rec.From)
	add := func(at time.Time) {
		if at.After(start) && at.Before(r.rec.To) {
			times = append(times, at)
		}
	}
	for _, h := range pull.Heads {
		add(h.At)
	}
	for _, b := range pull.Bases {
		add(b.At)
	}
	for _, t := range pull.Titles {
		add(t.At)
	}
	for _, s := range pull.States {
		add(s.At)
	}
	slices.SortFunc(times, func(a, b time.Time) int { return a.Compare(b) })
	return slices.CompactFunc(times, func(a, b time.Time) bool { return a.Equal(b) })
}

// resolve is Dispatch's attribution of p at t (readAttribution).
func (r *recorder) resolve(ctx context.Context, p *pullRead, t time.Time) (resolvedAt, error) {
	query := url.Values{"ref": {fmt.Sprintf("%s#%d", r.rec.Repo, p.Number)}, "as_of": {stamp(t)}}
	var answer struct {
		Key string `json:"key"`
	}
	err := r.get(ctx, "/api/v1/issues/resolve?"+query.Encode(), &answer)
	switch {
	case err == nil && answer.Key != "":
		return resolvedAt{at: t, key: answer.Key, read: true}, nil
	case err != nil && !errors.Is(err, ErrNotFound):
		return resolvedAt{at: t}, err
	}
	title := p.Title
	if v, ok := last(p.pull.Titles, func(v TextAt) time.Time { return v.At }, t); ok {
		title = v.Text
	}
	var trailer []string
	for _, line := range dispatchTrailerLine.FindAllStringSubmatch(p.Body, -1) {
		trailer = append(trailer, issueKeyPattern.FindAllString(line[1], -1)...)
	}
	sources := []struct {
		name string
		keys []string
	}{
		{"its head branch", issueKeyPattern.FindAllString(strings.ToUpper(p.HeadRefName), -1)},
		{"its body's Dispatch: trailer", trailer},
		{"its title", issueKeyPattern.FindAllString(title, -1)},
	}
	for _, source := range sources {
		for _, key := range source.keys {
			held, err := r.heldAt(ctx, key, t)
			if err != nil {
				return resolvedAt{at: t}, fmt.Errorf("whether Dispatch held %s: %w", key, err)
			}
			if held {
				return resolvedAt{at: t, key: key, read: true, fallback: source.name}, nil
			}
		}
	}
	return resolvedAt{at: t, read: true}, nil
}

// heldAt is whether Dispatch held the issue key at t: whether it holds it now, created by t.
// Concurrent resolves for the same key share one in-flight read; a failed read is evicted so a
// later caller retries as sequential execution would.
func (r *recorder) heldAt(ctx context.Context, key string, t time.Time) (bool, error) {
	for {
		r.births.mu.Lock()
		entry, ok := r.births.entries[key]
		if !ok {
			entry = &birthEntry{done: make(chan struct{})}
			r.births.entries[key] = entry
			r.births.mu.Unlock()

			var answer dispatchIssue
			err := r.get(ctx, "/api/v1/issues/"+url.PathEscape(key), &answer)
			switch {
			case errors.Is(err, ErrNotFound):
				entry.b = birth{}
			case err != nil:
				entry.err = err
				r.births.mu.Lock()
				delete(r.births.entries, key)
				r.births.mu.Unlock()
				close(entry.done)
				return false, err
			default:
				entry.b = birth{at: answer.CreatedAt, held: true}
			}
			close(entry.done)
			return entry.b.held && !entry.b.at.After(t), nil
		}
		r.births.mu.Unlock()

		select {
		case <-entry.done:
		case <-ctx.Done():
			return false, ctx.Err()
		}
		if entry.err != nil {
			if fatal(ctx, entry.err) {
				return false, entry.err
			}
			continue
		}
		return entry.b.held && !entry.b.at.After(t), nil
	}
}

// want asks readIssues to read the issue key.
func (r *recorder) want(key string) {
	if _, read := r.issues[key]; !read && !slices.Contains(r.wanted, key) {
		r.wanted = append(r.wanted, key)
	}
}

// readIssues reads each wanted issue, and each issue its states name as a parent or its
// attribution moves name, until every one is read. It then folds each pull request's attribution
// over time.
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
		err := r.runParallel(ctx, len(wave), func(ctx context.Context, sub *recorder, i int) error {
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
						r.want(named)
					}
				}
			}
			read.moves = nil
			for _, s := range read.issue.States {
				if s.Parent != "" {
					r.want(s.Parent)
				}
			}
		}
	}
	for _, p := range r.pulls {
		r.foldAttribution(p)
	}
	r.unreadIssues()
	return nil
}

// readIssue reads the issue key: its state at From (as of From), and its event log, paged by seq,
// from which each whole-issue event gives its fields at the event's time and each attribution
// move of a pull request of the population is kept.
func (r *recorder) readIssue(ctx context.Context, key string, population map[int]bool) (*issueRead, error) {
	var atFrom dispatchIssue
	err := r.get(ctx, "/api/v1/issues/"+url.PathEscape(key)+"?"+url.Values{"as_of": {stamp(r.rec.From)}}.Encode(), &atFrom)
	foundAtFrom := err == nil
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	issue := Issue{Key: key, Project: atFrom.Project, Number: atFrom.Number}
	var moves []issueMove
	after := 0
	for {
		query := url.Values{"order": {"asc"}, "after": {strconv.Itoa(after)}, "limit": {strconv.Itoa(eventPage)}, "exclude_types": {excludedEventTypes}}
		var page []dispatchEvent
		if err := r.get(ctx, "/api/v1/issues/"+url.PathEscape(key)+"/events?"+query.Encode(), &page); err != nil {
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
			case e.Type == attributionEventType:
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
	if foundAtFrom {
		s := atFrom.state(r.rec.From)
		switch folded, ok := last(issue.States, func(s IssueAt) time.Time { return s.At }, r.rec.From); {
		case !ok:
			s.At = earliest(atFrom.CreatedAt, r.rec.From)
			issue.States = slices.Insert(issue.States, 0, s)
			r.note("%s: its event log holds no state at or before %s; its state as of then stands from its creation at %s", key, stamp(r.rec.From), stamp(s.At))
		case !sameFields(folded, s):
			k, _ := slices.BinarySearchFunc(issue.States, r.rec.From, func(v IssueAt, t time.Time) int {
				if v.At.After(t) {
					return 1
				}
				return -1
			})
			issue.States = slices.Insert(issue.States, k, s)
			r.note("%s: its state as of %s differs from its event log's fold; the record holds the state as of then from then", key, stamp(r.rec.From))
		}
	}
	issue.States = keepBefore(issue.States, func(s IssueAt) time.Time { return s.At }, r.rec.To)
	switch {
	case len(issue.States) == 0:
		return nil, fmt.Errorf("Dispatch answers no state of %s before %s", key, stamp(r.rec.To))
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

// foldAttribution is p's attribution over time: the resolve's answer at each time asked, where
// Dispatch's event log says otherwise its moves' (the event wins, and the notes say so), and each
// move at its own time. A time whose reads failed and that no move covers makes the attribution
// unread until the next time asked.
func (r *recorder) foldAttribution(p *pullRead) {
	n := p.Number
	moves := r.moves[n]
	slices.SortFunc(moves, func(a, b attributionMove) int { return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.Seq, b.Seq)) })
	byEvents := func(t time.Time) (string, bool) {
		if m, ok := last(moves, func(m attributionMove) time.Time { return m.At }, t); ok {
			return m.To, true
		}
		if len(moves) > 0 {
			return moves[0].From, true
		}
		return "", false
	}
	var entries []AttributionAt
	fallback := map[string]bool{}
	for i, resolved := range p.resolved {
		key, ok := byEvents(resolved.at)
		switch {
		case ok && resolved.read && key != resolved.key:
			r.note("#%d at %s: Dispatch's event log attributes it to %q where its resolve answered %q; the event log's stands", n, stamp(resolved.at), key, resolved.key)
		case ok:
		case resolved.read:
			key = resolved.key
			if resolved.fallback != "" {
				fallback[resolved.fallback] = true
			}
		default:
			to := r.rec.To
			if i+1 < len(p.resolved) {
				to = p.resolved[i+1].at
			}
			r.addUnread(Unread{Fact: fmt.Sprintf("the Dispatch issue of #%d", n), Pull: n, Kind: UnreadAttribution, From: resolved.at, To: to})
			continue
		}
		entries = append(entries, AttributionAt{At: resolved.at, Issue: key})
	}
	for _, m := range moves {
		if !m.At.Before(p.CreatedAt) && m.At.Before(r.rec.To) {
			entries = append(entries, AttributionAt{At: m.At, Issue: m.To})
		}
	}
	slices.SortStableFunc(entries, func(a, b AttributionAt) int { return a.At.Compare(b.At) })
	for _, e := range entries {
		if k := len(p.pull.Attribution); k == 0 || p.pull.Attribution[k-1].Issue != e.Issue {
			p.pull.Attribution = append(p.pull.Attribution, e)
		}
	}
	if len(fallback) > 0 {
		r.note("#%d: where no issue linked its URL, its attribution is the first key Dispatch held then in %s, not Dispatch's record", n, strings.Join(sortedKeys(fallback), " or "))
	}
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
	for _, key := range sortedKeys(r.issues) {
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
