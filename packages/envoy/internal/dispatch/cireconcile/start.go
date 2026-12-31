package cireconcile

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// RollupGraphQLTimePerMinute is the GraphQL processing time a process's first pass allows its read
// of the CI rollups (readRollups) in a minute on average. Each query after the first waits five
// times the duration of the query before it (githubapp.GraphQLWait). The last query adds no
// pause. A slot wait is not counted as time at GitHub for this pace.
// The ordinary merge-window pass and its readiness sweep and event repair pace their own reads.
// These rates are averages, not ceilings; a GitHub rate limit still stops affected calls.
const RollupGraphQLTimePerMinute = 10 * time.Second

// RollupShare is the share of the pass's period (Reconciler.PassTimeout, else Interval) a process's
// first read of the CI rollups (readRollups) has, one part in RollupShare from the read's beginning
// on the pass's clock: a minute of a 5-minute pass, so the heads keep the rest of the bound. The
// read ends at the first of these:
//
//   - its share: at or past the share's end it begins no token lookup and no query, and it sleeps
//     no wait between two queries that would end past it;
//   - the first query that fails: a transport error or a request that timed out, a status GitHub
//     answers when it fails or refuses the query, an answer that does not decode, null data, or an
//     errors entry that names no head of the query (queryRollups);
//   - a rate limit at a token lookup or a query, GitHub's or the shared ledger's
//     (githubapp/ratelimit);
//   - the pass's own end (cutShort).
//
// It cuts no call to GitHub in flight: a query, which GitHub's own 10-second limit on a GraphQL
// query and the client's deadline of a request (githubapp.RequestTimeout) end, or a token lookup,
// which the client's deadlines of its own requests end -- in a cold first pass the installation
// lookup, the grant read and the mint. Between the check of its share before a wait and the check
// before the query it reads the shared limits once and leaves one pause (RequestPace), so the read
// ends within its share, one read of the shared limits, one pause and that one call, which can
// include the client's wait for the installation's bulk GraphQL slot.
// The pace uses the client's measurement of the GitHub request alone. Every head the read
// did not class stays unread, and where nothing failed before, the read's failure names its share.
const RollupShare = 5

const rollupsPerQuery = 100

func (r *Reconciler) readStart(ctx context.Context, writer Writer, heads []unreadHead, c *counts, marks bucketMarks) []unreadHead {
	r.startRead = true
	var inspected, missing, uncarried int
	var failure error
	records := make([]startRecord, len(heads))
	for i, head := range heads {
		if r.cutShort(ctx, c) {
			break
		}
		rowOwner, rowName, err := refs.SplitGitHubRepo(head.repo)
		if err != nil {
			continue
		}
		number := strconv.Itoa(head.number)
		record := &records[i]
		var found, failed bool
		read := func(owner, name string) {
			got, err := writer.ReadHead(owner, name, number, head.sha)
			if err != nil {
				failed = true
				if failure == nil {
					failure = err
				}
				return
			}
			if !got.Found {
				return
			}
			found = true
			if got.Carried {
				record.carried, record.waits = true, got.WaitsOnAnEnd()
			} else {
				record.waits = record.waits || got.WaitsOnAnEnd()
			}
		}
		if marks.Whole {
			for owner, name := range marks.Spellings.Of(rowOwner, rowName) {
				read(owner, name)
				if record.carried {
					break
				}
			}
		} else {
			read(rowOwner, rowName)
		}
		switch {
		case record.carried:
			inspected++
		case !marks.Whole || failed:
		case found:
			inspected++
			uncarried++
		default:
			inspected++
			missing++
			record.missing = true
			r.Logger.Info("ci reconcile start: no record for head", "repository", head.repo, "pr", head.number, "sha", head.sha)
		}
	}
	attrs := []any{
		"heads_inspected", inspected,
		"records_missing", missing,
		"records_uncarried", uncarried,
		"complete", inspected == len(heads),
	}
	if failure != nil {
		attrs = append(attrs, "error", failure)
	}
	r.Logger.Info("ci reconcile start: records read", attrs...)
	read := r.readRollups(ctx, heads, records, c)
	ordered := startOrder(heads, records, read.classes)
	for i, head := range heads {
		if until, deferred := read.deferred[i]; deferred {
			remember(&r.deferredRollups, head.key(), until)
		} else {
			delete(r.deferredRollups, head.key())
		}
	}
	found := r.clock()
	for _, head := range ordered {
		if head.readCarried {
			remember(&r.carriedRepairs, head.key(), found)
		}
	}
	return ordered
}

func (r *Reconciler) dueRollups(heads []unreadHead, now time.Time) []unreadHead {
	if len(r.deferredRollups) == 0 {
		return nil
	}
	var due []unreadHead
	for _, head := range heads {
		if until, deferred := r.deferredRollups[head.key()]; deferred && !now.Before(until) {
			due = append(due, head)
		}
	}
	for key, until := range r.deferredRollups {
		if now.Sub(until) > heldForget {
			delete(r.deferredRollups, key)
		}
	}
	return due
}

type startRecord struct {
	missing, carried, waits bool
}

type rollupClass int

const (
	rollupConcluded rollupClass = iota
	rollupPending
	rollupUnread
	rollupNone
)

func startOrder(heads []unreadHead, records []startRecord, classes []rollupClass) []unreadHead {
	classOf := func(i int) rollupClass {
		if classes == nil {
			return rollupUnread
		}
		return classes[i]
	}
	place := func(i int) int {
		switch {
		case records[i].missing:
			return 0
		case classOf(i) == rollupConcluded && !records[i].waits:
			return 2
		}
		return 1
	}
	order := make([]int, len(heads))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		return cmp.Or(cmp.Compare(classOf(a), classOf(b)), cmp.Compare(place(a), place(b)))
	})
	ordered := make([]unreadHead, len(heads))
	for at, i := range order {
		head := heads[i]
		head.readCarried = records[i].carried && records[i].waits && classOf(i) == rollupConcluded
		ordered[at] = head
	}
	return ordered
}

type rollupHead struct {
	index            int
	owner, name, sha string
}

type rollupRead struct {
	classes  []rollupClass
	failure  error
	deferred map[int]time.Time
}

func (read *rollupRead) fail(err error) {
	if read.failure == nil {
		read.failure = err
	}
}

func (read *rollupRead) deferAll(heads []rollupHead, at *stop) {
	for _, head := range heads {
		remember(&read.deferred, head.index, at.until)
	}
}

func heldByInstallation(at *stop) bool {
	return at.scope != githubapp.AppScope && at.scope != githubapp.GraphQLScope
}

func (r *Reconciler) readRollups(ctx context.Context, heads []unreadHead, records []startRecord, c *counts) rollupRead {
	var asked []rollupHead
	for i, head := range heads {
		if records[i].carried && !records[i].waits {
			continue
		}
		owner, name, err := refs.SplitGitHubRepo(r.githubName(head.repo))
		if err != nil {
			continue
		}
		asked = append(asked, rollupHead{index: i, owner: owner, name: name, sha: head.sha})
	}
	if len(asked) == 0 || (len(asked) == 1 && !records[asked[0].index].carried) {
		return rollupRead{}
	}
	read := rollupRead{classes: slices.Repeat([]rollupClass{rollupUnread}, len(heads))}
	r.askRollups(ctx, asked, c, &read)
	var counted [rollupNone + 1]int
	for _, head := range asked {
		counted[read.classes[head.index]]++
	}
	attrs := []any{
		"heads", len(asked),
		"queries", c.queries,
		"concluded", counted[rollupConcluded],
		"pending", counted[rollupPending],
		"none", counted[rollupNone],
		"unread", counted[rollupUnread],
		"deferred", len(read.deferred),
	}
	if read.failure != nil {
		attrs = append(attrs, "error", read.failure)
	}
	r.Logger.Info("ci reconcile start: rollups read", attrs...)
	return read
}

func (r *Reconciler) askRollups(ctx context.Context, asked []rollupHead, c *counts, read *rollupRead) {
	clock := r.deadlineClock()
	share := r.period() / RollupShare
	until := clock.Now().Add(share)
	spent := func(at time.Time) bool {
		if at.Before(until) {
			return false
		}
		read.fail(fmt.Errorf("the %s reached its bound of %s", rollupsRead, share))
		return true
	}
	type installation struct {
		token, scope string
		heads        []rollupHead
	}
	var installations []*installation
	byKey := map[string]*installation{}
	tokens := map[string]string{}
	for _, head := range asked {
		repository := head.owner + "/" + head.name
		token, taken := tokens[repository]
		if !taken {
			if r.cutShort(ctx, c) || spent(clock.Now()) {
				return
			}
			var err error
			token, err = r.GitHub.RepositoryToken(ctx, head.owner, head.name)
			if err != nil {
				if at := r.stopAt(err, githubapp.AppScope); at != nil {
					read.fail(at.endedThe(rollupsRead))
					read.deferAll(asked, at)
					return
				}
				if r.cutShort(ctx, c) {
					return
				}
				read.fail(err)
				token = ""
			}
			tokens[repository] = token
		}
		if token == "" {
			continue
		}
		scope := r.GitHub.TokenScope(token)
		key := scope
		if key == "" {
			key = token
		}
		group := byKey[key]
		if group == nil {
			group = &installation{token: token, scope: scope}
			byKey[key] = group
			installations = append(installations, group)
		}
		group.heads = append(group.heads, head)
	}
	stopped := func(g, from int, at *stop) bool {
		read.fail(at.endedThe(rollupsRead))
		read.deferAll(installations[g].heads[from:], at)
		if heldByInstallation(at) {
			return true
		}
		for _, later := range installations[g+1:] {
			read.deferAll(later.heads, at)
		}
		return false
	}
	var took time.Duration
	for g, group := range installations {
		for from := 0; from < len(group.heads); from += rollupsPerQuery {
			batch := group.heads[from:min(from+rollupsPerQuery, len(group.heads))]
			wait := githubapp.GraphQLWait(took, RollupGraphQLTimePerMinute)
			if spent(clock.Now().Add(wait)) {
				return
			}
			if wait > 0 {
				_ = clock.Sleep(ctx, wait)
			}
			if r.cutShort(ctx, c) {
				return
			}
			if at := r.queryLimited(ctx, scopes(group.scope)...); at != nil {
				if !stopped(g, from, at) {
					return
				}
				break
			}
			r.pace(ctx, c)
			if spent(clock.Now()) {
				return
			}
			var goOn bool
			var at *stop
			took, goOn, at = r.queryRollups(ctx, group.token, group.scope, batch, c, read)
			if at != nil {
				if !stopped(g, from, at) {
					return
				}
				break
			}
			if !goOn {
				return
			}
		}
	}
}

const rollupsRead = "read of the CI rollups"

func (r *Reconciler) queryRollups(ctx context.Context, token, scope string, batch []rollupHead, c *counts, read *rollupRead) (took time.Duration, goOn bool, at *stop) {
	query, variables := rollupQuery(batch)
	body, status, header, times, err := r.GitHub.GraphQLTimed(ctx, token, query, variables, githubapp.GraphQLBulk)
	took = times.GitHub
	if times.Sent {
		c.queries++
	}
	if err == nil {
		err = githubapp.CheckResponse(status, header, body)
	}
	if err != nil {
		if at := r.stopAt(err, scope); at != nil {
			return took, false, at
		}
		if !r.cutShort(ctx, c) {
			read.fail(fmt.Errorf("CI rollup query: %w", err))
		}
		return took, false, nil
	}
	var answer struct {
		Data   map[string]*rollupField `json:"data"`
		Errors []rollupError           `json:"errors"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		read.fail(fmt.Errorf("CI rollup query: %w", githubapp.ShownErr(err)))
		return took, false, nil
	}
	refused := make([]bool, len(batch))
	for _, entry := range answer.Errors {
		i, named := entry.head(len(batch))
		if !named {
			read.fail(entry.failure())
			return took, false, nil
		}
		refused[i] = true
	}
	if len(answer.Errors) > 0 {
		read.fail(answer.Errors[0].failure())
	}
	if answer.Data == nil {
		read.fail(errors.New("CI rollup query: GitHub answered no data"))
		return took, false, nil
	}
	for i, head := range batch {
		if !refused[i] {
			read.classes[head.index] = answer.Data["h"+strconv.Itoa(i)].class()
		}
	}
	return took, true, nil
}

type rollupError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Path    []any  `json:"path"`
}

func (entry rollupError) head(n int) (int, bool) {
	if len(entry.Path) == 0 {
		return 0, false
	}
	alias, _ := entry.Path[0].(string)
	digits, field := strings.CutPrefix(alias, "h")
	i, err := strconv.Atoi(digits)
	if !field || err != nil || i < 0 || i >= n || strconv.Itoa(i) != digits {
		return 0, false
	}
	return i, true
}

func (entry rollupError) failure() error {
	reason := entry.Message
	if entry.Type != "" {
		reason = entry.Type + ": " + reason
	}
	return errors.New("CI rollup query: " + githubapp.ShownBody(reason))
}

type rollupVariables struct {
	heads []rollupHead
}

func (v rollupVariables) MarshalJSON() ([]byte, error) {
	values := make(map[string]string, 3*len(v.heads))
	for i, head := range v.heads {
		index := strconv.Itoa(i)
		values["o"+index], values["n"+index], values["s"+index] = head.owner, head.name, head.sha
	}
	return json.Marshal(values)
}

func rollupQuery(heads []rollupHead) (string, rollupVariables) {
	var parameters, fields strings.Builder
	for i := range heads {
		if i > 0 {
			parameters.WriteString(", ")
		}
		fmt.Fprintf(&parameters, "$o%[1]d: String!, $n%[1]d: String!, $s%[1]d: GitObjectID!", i)
		fmt.Fprintf(&fields, " h%[1]d: repository(owner: $o%[1]d, name: $n%[1]d) { object(oid: $s%[1]d) { ... on Commit { statusCheckRollup { state } } } }", i)
	}
	return "query(" + parameters.String() + ") {" + fields.String() + " }", rollupVariables{heads: heads}
}

type rollupField struct {
	Object *struct {
		StatusCheckRollup *struct {
			State string `json:"state"`
		} `json:"statusCheckRollup"`
	} `json:"object"`
}

func (field *rollupField) class() rollupClass {
	switch {
	case field == nil || field.Object == nil:
		return rollupUnread
	case field.Object.StatusCheckRollup == nil:
		return rollupNone
	}
	switch field.Object.StatusCheckRollup.State {
	case "SUCCESS", "FAILURE", "ERROR":
		return rollupConcluded
	case "PENDING", "EXPECTED":
		return rollupPending
	}
	return rollupUnread
}
