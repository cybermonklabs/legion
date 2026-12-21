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
// of the CI rollups (readRollups) in a minute on average, of the 60 seconds GitHub allows the whole
// App: each query after the first waits, before it is sent, five times the duration of the query
// before it (githubapp.GraphQLWait), so the read's last query holds back nothing after it. It is
// an average, not a ceiling: a query of 1 second, its wait of 5 and a query of 9.5 take 10.5
// seconds of GraphQL time in 16. The merge window's reconcile allows itself 20
// (delivery.WindowGraphQLTimePerMinute), which leaves 30 for delivery's search and other reads.
const RollupGraphQLTimePerMinute = 10 * time.Second

// RollupShare is the share of the pass's period (Reconciler.PassTimeout, else Interval) a process's
// first read of the CI rollups (readRollups) has, one part in RollupShare from the read's beginning
// on the pass's clock: a minute of a 5-minute pass, so the heads keep the rest of their share of the
// bound (CIResultsShare). The read ends at the first of these:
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
// ends within its share, one read of the shared limits, one pause and that one call. Every head the
// read did not class stays unread, and where nothing failed before, the read's failure names its
// share.
const RollupShare = 5

// rollupsPerQuery is the most heads one query of the CI rollups asks about (rollupQuery): a
// hundred fields of one commit each, which keeps one query short, the query in flight as the
// read's share ends (RollupShare) among them.
const rollupsPerQuery = 100

// readStart is this process's start read: at its first pass that read the heads it takes up
// (headsToTakeUp), before it takes up any of them, it reads the record of each of those heads, at
// most UnreadPerPass, from the CI bucket alone (cistore's ReadHead), within the pass's bound, and
// logs at INFO what the bucket holds of them, so the log shows what a new process starts with
// before any read of GitHub changes it. Then it asks GitHub for the CI rollups of those heads
// (readRollups) and answers them in the order the pass takes them up (startOrder), which states
// that order. It runs once, whatever it found.
//
// Each head the bucket holds no record of is named on a line of its own, `ci reconcile start: no
// record for head`, with repository, pr and sha, the head as its row names it, as the repair line
// names it (noteRepair). Then one line sums the read, `ci reconcile start: records read`:
// heads_inspected, the heads whose record it read and judged; records_missing, those of them the
// bucket holds no record of; records_uncarried, those with a record found of which none carries
// the head on by itself by its own rule (cistore's HeadRecord, whose Carriage.Carried judges that
// one record, whichever listener the pass runs beside); and complete, whether it judged every
// head. A read of the heads that found none logs that line with every count at zero, complete.
// The counts judge records one at a time and fold none: a head the start read counts carried can
// still be one the look before its read (carriesHead, cistore's Writer.CarriesHead) answers
// uncarried, and that look, not this read, decides whether the pass reads it.
//
// The bucket keys a record by the name GitHub gives its repository, in GitHub's letter case, and
// also by a row's own lower-cased spelling where a pass wrote it before a read taught it GitHub's
// name (takeUpHead), while a new process knows no GitHub name yet (githubNames). So where this
// pass's read of the marks read every key (marks.Whole), the start read looks for each head's
// record under every spelling those keys hold of its repository, letter case aside
// (marks.Spellings, cistore's KeySpellings), one read for each until one finds a record that
// carries the head: the head is missing where every one of them misses, or where the keys hold no
// spelling of its repository at all, which then costs no read; its record carries it where one
// found carries it, and carries nothing where none found does. Where the marks were not read
// whole, no spelling is proven, and the read under the row's spelling alone, which is all it
// makes, proves one thing only: a record found there that carries the head carries it, whatever
// another spelling holds. Every other head is left unjudged, one that read missed and one whose
// record found there carries nothing alike, since a record under a spelling it cannot see may
// carry the head. A head left unjudged, one with a read that failed and no record found that
// carries it, one whose repository name GitHub does not allow and one the pass's end left unread
// each leave the read incomplete; the first read that failed is the summary's error. A head's
// record waits on an end (cistore's HeadRecord.WaitsOnAnEnd) where the record found that carries
// it does, and where none found carries it, where any record found does.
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
				// The record that carries the head says whether it waits, whatever a record
				// found under another spelling before it says.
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
			// Unjudged: no spelling is proven, or a read that failed may have missed the record
			// that carries the head or the one that says it has a record at all.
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
	// A head a limit kept the read from asking about is asked about at a later pass, once the
	// limit ends (dueRollups); a head asked about, or with nothing to ask, is done with. A head to
	// repair is read whole by whichever pass takes it up until one read of it lands (takeUpHead),
	// not by this pass's order alone.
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

// dueRollups answers the heads of heads whose rollup a rate limit kept a start read from asking
// about (deferredRollups) and whose limit has ended at now, for a start read of their own
// (headsToTakeUp). It forgets each deferral heldForget past its end that no pass has taken its
// head up since: the head closed, moved to another commit, or was stamped.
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

// startRecord is what the start read found of one head's record (readStart): none at all
// (missing), one that carries the head (carried), and whether the record waits on an end (waits).
type startRecord struct {
	missing, carried, waits bool
}

// rollupClass is what GitHub's CI rollup of a head's commit says of the head, the classes in the
// order a process's first pass takes them up (startOrder).
type rollupClass int

const (
	// rollupConcluded is a rollup GitHub answers SUCCESS, FAILURE or ERROR: CI GitHub holds a
	// verdict of, which the head's record may lack.
	rollupConcluded rollupClass = iota
	// rollupPending is a rollup GitHub answers PENDING or EXPECTED.
	rollupPending
	// rollupUnread is a head the pass asked for no rollup of, or whose rollup it did not read.
	rollupUnread
	// rollupNone is a null rollup: the commit has no check run and no commit status at all.
	rollupNone
)

// startOrder is the order a process's first pass takes its heads up in, from what the start read
// found of their records (records) and what GitHub's CI rollup of each says (classes, nil where
// the pass read none, which leaves every head unread): first the heads whose rollup concluded,
// then those whose rollup is pending, then those whose rollup it did not read -- each carried
// head it did not ask about, and each head a failure left -- and last those whose rollup is null,
// whose commit has no CI at all. Within each class the heads with no record at all come first,
// newest first as the batch holds them, then the rest of the batch, newest first; among the rest
// of the concluded heads, the records that wait on an end, carried or not, come before the
// others, newest first. A head whose CI concluded is one whose record may lack its end: whole,
// where it has no record, and the end GitHub says has come, where its record still waits on one.
// The newest-first order alone reaches such a head only where it is newer than the heads the
// process before held, so the first pass reads it first, whatever its age, ahead of heads with no
// CI, whose read finds no check run or status to bring. With no rollup read the order is the start
// read's alone: the heads with no record first, newest first, then the rest, newest first. Each
// head is in it once.
//
// A head the start read found carried, whose record waits on an end and whose rollup concluded, is
// marked (unreadHead.readCarried), so the pass reads it whole rather than stamping it, and records
// the end GitHub says has come. Every later pass takes the heads up in the batch's own order. In
// every pass a head not so marked is stamped with no read only where the look before a read
// (carriesHead) answers carried: the start read's record-level answer decides this order and the
// rollups asked, not the stamp.
func startOrder(heads []unreadHead, records []startRecord, classes []rollupClass) []unreadHead {
	classOf := func(i int) rollupClass {
		if classes == nil {
			return rollupUnread
		}
		return classes[i]
	}
	// place is a head's place within its class: a head with no record first, then, among the
	// concluded heads, the records that wait on an end, then the rest.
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

// rollupHead is one head a read of the CI rollups asks about: its index in the batch, its
// repository's owner and name as the pass spells them to GitHub (githubName), and its commit.
type rollupHead struct {
	index            int
	owner, name, sha string
}

// rollupRead is what one read of the CI rollups found (readRollups): each head's class by its
// index in the batch, its first failure, and the heads a rate limit kept it from asking about,
// each by its index in the batch with the limit's end (deferred), which a later pass asks about at
// or after it (dueRollups).
type rollupRead struct {
	classes  []rollupClass
	failure  error
	deferred map[int]time.Time
}

// fail keeps err as the read's failure where it is the first.
func (read *rollupRead) fail(err error) {
	if read.failure == nil {
		read.failure = err
	}
}

// deferAll remembers that the limit at kept the read from asking about each of heads (deferred).
func (read *rollupRead) deferAll(heads []rollupHead, at *stop) {
	for _, head := range heads {
		remember(&read.deferred, head.index, at.until)
	}
}

// heldByInstallation is whether the limit at holds the queries of one installation alone: a limit
// on its REST budget or on its GraphQL points (githubapp.GraphQLInstallationScope). A limit on the
// App's REST budget, or on the App's GraphQL scope, which a token that names no installation
// meets, holds every installation's queries.
func heldByInstallation(at *stop) bool {
	return at.scope != githubapp.AppScope && at.scope != githubapp.GraphQLScope
}

// readRollups asks GitHub, on its GraphQL API, for the CI rollup (statusCheckRollup) of the
// commit of each head of heads the start read did not find carried, judging its records one at
// a time (readStart), and of each carried head whose record waits on an end, and answers each
// head's class by its index in heads (startOrder),
// or nil where it asked about none. A head whose repository name GitHub does not allow is not
// asked about. It asks about none where it has nothing to decide: no head, or one head whose
// record does not carry it, which the pass reads whatever its rollup says. A lone carried head
// whose record waits on an end is asked about, since its rollup decides whether the pass reads it
// or stamps it.
//
// It takes each repository's installation token once (the client caches it, and the head's read
// takes the same one), groups the heads by the installation the token is of, in the batch's order,
// and asks about each group's heads in queries of at most rollupsPerQuery (queryRollups). Before
// each query after the first it waits the share of GitHub's GraphQL time the query before it
// leaves (githubapp.GraphQLWait, RollupGraphQLTimePerMinute) on the pass's clock, as the merge
// window's reconcile waits between its own; no wait follows the last query. Then it reads the
// shared limits on the token's scopes, as a head's read does (takeUpHead), and leaves the pause a
// REST request leaves (pace): the queries are within the pass's bound, and the pass's first request
// waits nothing. RollupShare states the read's share of the pass and every way the read ends
// (askRollups).
//
// A token that fails other than as RollupShare says leaves its repository's heads unread, and the
// read goes on. queryRollups says what of an answer leaves one head unread.
//
// It logs one INFO line, `ci reconcile start: rollups read`: heads, the heads it asked about;
// queries, the queries it sent, a failed one among them and none a limit refused; concluded,
// pending and none, the heads of each of those classes; unread, the rest of the heads it asked
// about; and error, the first failure, where a token, a query or an entry failed, or the read's
// share, where that ended the read first.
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

// askRollups takes the tokens of asked and sends the queries of readRollups, writing in read each
// head's class and the read's first failure, within the read's share of the pass's period by the
// rules RollupShare states, which it measures on the pass's clock from its own beginning rather
// than arming a bound of its own. It returns where the read ends (RollupShare). A rate limit on
// one installation's budget or GraphQL points (heldByInstallation), the shared ledger's or
// GitHub's, ends that installation's queries alone: their heads are deferred to the limit's end,
// and the read goes on to the next installation's. A limit on the App's ends the read, and defers
// every head it had not asked about yet.
func (r *Reconciler) askRollups(ctx context.Context, asked []rollupHead, c *counts, read *rollupRead) {
	clock := r.deadlineClock()
	share := r.period() / RollupShare
	until := clock.Now().Add(share)
	// spent reports whether the read's share has run out by at, which ends the read there.
	spent := func(at time.Time) bool {
		if at.Before(until) {
			return false
		}
		read.fail(fmt.Errorf("the %s reached its bound of %s", rollupsRead, share))
		return true
	}
	// installation is the heads of one installation, in the batch's order, with the token and the
	// shared scope its queries are sent and budgeted under.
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
					// A token lookup is the App's call: its limit holds every query.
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
			// The repository's token failed: its heads stay unread.
			continue
		}
		scope := r.GitHub.TokenScope(token)
		// A token this client did not mint names no installation (TokenScope), and stands for
		// its own.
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
	// stopped defers the heads of installations[g] from its from-th on to at's end, and those of
	// every later installation too where at holds the App's queries, and answers whether the read
	// goes on to the next installation.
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
	// took is how long the query before the next one took, which sets the wait before it; zero
	// before the first, which waits nothing.
	var took time.Duration
	for g, group := range installations {
		for from := 0; from < len(group.heads); from += rollupsPerQuery {
			batch := group.heads[from:min(from+rollupsPerQuery, len(group.heads))]
			// No wait is slept that would end past the share, and no query is begun at or past it.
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
			if at := r.limited(ctx, scopes(group.scope)...); at != nil {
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

// rollupsRead is what a rate limit or the read's share that ends the read of the CI rollups ended
// (stop.endedThe, askRollups).
const rollupsRead = "read of the CI rollups"

// queryRollups sends one query of the CI rollups of batch, heads of one installation, with token
// (rollupQuery), and writes in read the class GitHub answered for each head and the first
// failure. It answers how long the query took on the pass's clock, which sets the wait before the
// next query (askRollups); false where the query failed or met a rate limit or the pass's end
// (RollupShare lists them), which leaves every head of batch unread; and the rate limit it met,
// nil for every other end, for askRollups to defer batch and the heads after it to (stopped). An
// errors entry names no head of batch where its path is empty or does not begin with the field
// h<i> of one. An errors entry whose path begins with the field of a head leaves that head unread,
// whatever data GitHub answers there, and the read goes on; so does a field GitHub answers null or
// with no commit. The failure it keeps, where none came before, is the query's own: the error's,
// or an errors entry's type and message, the entry that failed the query where one did, and else
// the first; a limit's failure is kept by askRollups.
func (r *Reconciler) queryRollups(ctx context.Context, token, scope string, batch []rollupHead, c *counts, read *rollupRead) (took time.Duration, goOn bool, at *stop) {
	query, variables := rollupQuery(batch)
	clock := r.deadlineClock()
	began := clock.Now()
	body, status, header, err := r.GitHub.GraphQL(ctx, token, query, variables)
	took = clock.Now().Sub(began)
	// A query a limit the shared ledger holds was not sent (githubapp.Client.GraphQL).
	if limited, ok := githubapp.AsRateLimit(err); !ok || !limited.Held {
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
	// refused is the heads of batch an errors entry names: GitHub refused that head's rollup, or a
	// part of it, and what it answers there, a null rollup among it, says nothing.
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

// rollupError is one entry of the errors of an answer to a query of CI rollups (queryRollups).
type rollupError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Path    []any  `json:"path"`
}

// head is the index in a batch of n heads of the head whose field h<i> (rollupQuery) the entry's
// path begins with, and false where the path is empty or begins with no field of the batch.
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

// failure is the entry as the rollups line names it: its type and its message, as ShownBody shows
// GitHub's text.
func (entry rollupError) failure() error {
	reason := entry.Message
	if entry.Type != "" {
		reason = entry.Type + ": " + reason
	}
	return errors.New("CI rollup query: " + githubapp.ShownBody(reason))
}

// rollupQuery is the query of the CI rollups of heads and its variables: for each head a field
// h<i>, from h0 on, that names its repository's owner, its repository's name and its commit in the
// variables o<i>, n<i> and s<i>, and asks for the state of that commit's statusCheckRollup.
func rollupQuery(heads []rollupHead) (string, map[string]any) {
	var parameters, fields strings.Builder
	variables := make(map[string]any, 3*len(heads))
	for i, head := range heads {
		if i > 0 {
			parameters.WriteString(", ")
		}
		fmt.Fprintf(&parameters, "$o%[1]d: String!, $n%[1]d: String!, $s%[1]d: GitObjectID!", i)
		fmt.Fprintf(&fields, " h%[1]d: repository(owner: $o%[1]d, name: $n%[1]d) { object(oid: $s%[1]d) { ... on Commit { statusCheckRollup { state } } } }", i)
		index := strconv.Itoa(i)
		variables["o"+index], variables["n"+index], variables["s"+index] = head.owner, head.name, head.sha
	}
	return "query(" + parameters.String() + ") {" + fields.String() + " }", variables
}

// rollupField is one field h<i> of the answer to a query of CI rollups (rollupQuery).
type rollupField struct {
	Object *struct {
		StatusCheckRollup *struct {
			State string `json:"state"`
		} `json:"statusCheckRollup"`
	} `json:"object"`
}

// class is the class of the head field answers about: unread where GitHub answered the field
// null or not at all, or found no commit, none where the commit has no rollup, and else by the
// rollup's state, unread for a state this read does not know.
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
