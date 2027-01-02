package mergewindow

import (
	"cmp"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// The classes of a create, in the order its installation's check writes are spent on them. A hold
// that revokes a pass standing at its head goes first, so GitHub does not show passing both a pull
// request that a change holds and one that it frees. A merge group's run follows: its entry is in
// the queue already, and its check holds the queue. Then the first run at a head where none is
// recorded, and last a run that changes the conclusion recorded at its head: one event can change
// the verdicts of hundreds of heads that have a run, and those must not keep a head with no run
// waiting for many passes.
const (
	revokeClass = iota
	groupClass
	firstRunClass
	changeClass
)

func (c change) spendClass() int {
	switch {
	case c.revokes:
		return revokeClass
	case c.grouped():
		return groupClass
	case c.firstRun():
		return firstRunClass
	}
	return changeClass
}

// comparePosts orders two creates by their class, and in a class successes before the other
// verdicts. Merge groups then go by queue position, the placed ones first; other heads by delivery
// rank, where a success that clears a failure or an action_required recorded at its head goes first.
func comparePosts(a, b change) int {
	if order := cmp.Or(cmp.Compare(a.spendClass(), b.spendClass()), falseFirst(a.holds(), b.holds())); order != 0 {
		return order
	}
	if a.grouped() && b.grouped() {
		return cmp.Or(falseFirst(a.queuePosition == 0, b.queuePosition == 0), cmp.Compare(a.queuePosition, b.queuePosition))
	}
	return cmp.Or(falseFirst(!a.clears(), !b.clears()), postOrder(a.verdict.Rank, b.verdict.Rank))
}

type publicationPost struct {
	publication *publication
	create      change
	turn        int
}

func installationOrder(pubs []*publication) []publicationPost {
	var order []publicationPost
	for _, p := range pubs {
		var own []publicationPost
		for _, c := range p.creates {
			if c.unreadRelabel() {
				continue
			}
			if c.verdict.mergeGroup() {
				c.queuePosition = p.groupPosition(c.verdict.Head)
			}
			own = append(own, publicationPost{publication: p, create: c})
		}
		slices.SortFunc(own, func(a, b publicationPost) int {
			return cmp.Or(comparePosts(a.create, b.create), strings.Compare(a.create.verdict.Head, b.create.verdict.Head))
		})
		for k := range own {
			own[k].turn = k
		}
		order = append(order, own...)
	}
	slices.SortFunc(order, func(a, b publicationPost) int {
		return cmp.Or(cmp.Compare(a.turn, b.turn), comparePosts(a.create, b.create), strings.Compare(a.publication.repo, b.publication.repo),
			strings.Compare(a.create.verdict.Head, b.create.verdict.Head))
	})
	return order
}

func (e *Evaluator) publish(pubs []*publication) {
	for _, x := range installationOrder(pubs) {
		p := x.publication
		if e.renew(p); p.stopped {
			continue
		}
		e.post(p, x.create)
		if !p.capped {
			continue
		}
		for _, other := range pubs {
			if !other.stopped && other.left > 0 {
				other.cost.deferred += other.left
				other.stop(p.due)
			}
		}
	}
}

func (e *Evaluator) patch(publications []*publication) {
	type pending struct {
		p    *publication
		c    change
		half bool
		turn int
	}
	byWrite := func(a, b pending) int {
		if order := writeOrder(a.c, b.c, a.p.journal.named()); order != 0 {
			return order
		}
		if a.c.capWait != b.c.capWait {
			return falseFirst(a.c.capWait, b.c.capWait)
		}
		return failureFirst(a.c, b.c)
	}
	var all []pending
	for _, p := range publications {
		var own []pending
		for _, c := range p.creates {
			if c.unreadRelabel() {
				own = append(own, pending{p: p, c: c})
			}
		}
		for _, c := range p.patches {
			own = append(own, pending{p: p, c: c})
		}
		slices.SortStableFunc(own, func(a, b pending) int {
			return cmp.Or(byWrite(a, b), strings.Compare(a.c.verdict.Head, b.c.verdict.Head))
		})
		turns := map[bool]int{}
		for k := range own {
			own[k].half = own[k].c.halfBound(p.journal.named())
			own[k].turn = turns[own[k].half]
			turns[own[k].half]++
		}
		all = append(all, own...)
	}
	slices.SortStableFunc(all, func(a, b pending) int {
		return cmp.Or(falseFirst(a.half, b.half), cmp.Compare(a.turn, b.turn), byWrite(a, b), cmp.Compare(a.p.order, b.p.order),
			strings.Compare(a.c.verdict.Head, b.c.verdict.Head))
	})
	for _, x := range all {
		if e.renew(x.p); !x.p.stopped {
			e.post(x.p, x.c)
		}
	}
}

func (e *Evaluator) renew(p *publication) {
	if p.stopped {
		return
	}
	if token := e.cachedRepoToken(p.repo, &e.checkTokens); token != "" {
		p.token = token
		return
	}
	e.mu.Lock()
	failed := e.mintFailures[p.repo]
	e.mu.Unlock()
	switch now := e.clock().Now(); {
	case now.Before(p.state.mintRetryAt):
	case now.Before(failed.until):
		p.state.mintRetryAt = failed.until
	default:
		if e.mintCheckToken(p.lease, p.member, failed.tries); p.mintErr == nil {
			return
		}
		e.logMintFailure(p.log, p.repo, p.mintErr)
	}
	p.stop(p.state.mintRetryAt)
}

func (e *Evaluator) post(p *publication, c change) {
	ctx, lease, log, repo := p.ctx, p.lease, p.log, p.repo
	j := p.journal
	group := c.grouped()
	log = log.With("head", c.verdict.Head, "create", c.create, "conclusion", c.verdict.Conclusion,
		"title", c.verdict.Title, "group", group)
	if group && !j.named() {
		log = log.With("queue_position", p.groupPosition(c.verdict.Head))
	}
	perMinute, perHour := PostsPerMinute, PostsPerHour
	if c.halfBound(j.named()) {
		perMinute, perHour = CapWaitPostsPerMinute, CapWaitPostsPerHour
	}
	clk := e.clock()
	reservedAt := clk.Now()
	reservation, due, spent, err := j.reserveCheckWrite(ctx, e.Pool, e.GitHub.TokenScope(p.token), &reservedAt, perMinute, perHour)
	if err != nil {
		log.Error(j.logPrefix+" reserve a check-write attempt", "error", err)
		p.stop(time.Time{})
		return
	}
	if reservation == 0 {
		log.Info(j.logPrefix+" check-write budget refused", "retry_at", due,
			"minute_attempts", spent.minute, "hour_attempts", spent.hour)
		p.cost.deferred += p.left
		p.capped = true
		p.stop(due)
		return
	}
	p.left--
	holdsHead := j.named() || (c.create && c.verdict.Conclusion == "success")
	var hold time.Time
	if holdsHead {
		hold = reservedAt.Add(createHeld)
	}
	invalidate := c.update || (c.create && !j.named())
	if err := j.beginPublication(ctx, lease, reservation, repo, c.verdict.Head, c.create, invalidate, hold); err != nil {
		_, _ = j.exec(ctx, e.Pool, `delete from merge_window_post_attempts where id=$1/*check*/`, reservation)
		log.Error(j.logPrefix+" journal the check-write intent", "error", err)
		p.stop(time.Time{})
		return
	}
	if j.named() && c.verdict.Conclusion == "success" {
		current, err := c.current(ctx, lease)
		if err != nil || !current {
			restoreErr := j.cancelUnsent(lease, reservation, invalidate, c.row.confirmed)
			if err != nil || restoreErr != nil {
				p.err = errors.Join(err, restoreErr)
				p.stop(time.Time{})
			} else {
				p.superseded++
			}
			return
		}
	}
	send, cancel := clk.WithDeadline(ctx, reservedAt.Add(postSendBy))
	id := c.row.id
	if c.create {
		id, err = e.GitHub.CreateCheckRun(send, p.token, p.owner, p.name, githubapp.CheckRunPost{
			Name: j.checkName, HeadSHA: c.verdict.Head, Conclusion: c.verdict.Conclusion,
			Title: c.verdict.Title, Summary: c.verdict.Summary, ExternalID: createExternalID(c.verdict.Head, reservation),
		})
	} else if c.update {
		err = e.GitHub.CompleteCheckRun(send, p.token, p.owner, p.name, id, c.verdict.Conclusion, c.verdict.Title, c.verdict.Summary)
	} else {
		err = e.GitHub.UpdateCheckRunOutput(send, p.token, p.owner, p.name, id, c.verdict.Title, c.verdict.Summary)
	}
	cancel()
	at := clk.Now()
	limited, isLimited := githubapp.AsRateLimit(err)
	if isLimited && limited.Held {
		if _, releaseErr := j.exec(ctx, e.Pool, `delete from merge_window_post_attempts where id = $1/*check*/`, reservation); releaseErr != nil {
			log.Error(j.logPrefix+" release an unsent attempt", "error", releaseErr)
		}
	}
	var status *githubapp.StatusError
	hasStatus := !isLimited && errors.As(err, &status)
	refused := isLimited || (hasStatus && status.Status < 500 && status.Status != http.StatusRequestTimeout)
	if err != nil && refused {
		if restoreErr := j.refusePublication(ctx, lease, reservation, repo, c.verdict.Head, invalidate, c.row.confirmed); restoreErr != nil {
			log.Error(j.logPrefix+" record a refused check write", "error", restoreErr)
		}
	} else if err != nil && holdsHead {
		if _, holdErr := j.exec(ctx, lease, `update merge_window_post_attempts set success_held_until=$2, observe_after=$2
			where id=$1 and unresolved and received_run_id=0/*check*/`, reservation, at.Add(createLands)); holdErr != nil {
			log.Error(j.logPrefix+" hold the head of a lost create", "error", holdErr)
		}
	}
	if err != nil {
		p.cost.refused++
		p.all = false
		log.Error(j.logPrefix+" post the check run", "error", err)
		switch {
		case isLimited:
			p.stop(at.Add(limited.Wait))
		case hasStatus && status.Status == 401:
			e.mu.Lock()
			if e.checkTokens[repo].value == p.token {
				delete(e.checkTokens, repo)
			}
			e.mu.Unlock()
			p.stop(time.Time{})
		case hasStatus && !c.create && status.Status == 403 && strings.HasPrefix(status.Message(), "Invalid app_id"):
			run, readErr := e.GitHub.CheckRun(ctx, p.token, p.owner, p.name, id)
			var appID int64
			var appErr error
			if readErr == nil {
				appID, _, appErr = e.GitHub.AppIdentity(ctx)
			}
			if readErr == nil && appErr == nil && appID > 0 && run.AppID > 0 && run.AppID != appID {
				tag, deleteErr := j.exec(ctx, lease, `delete from merge_window_verdicts where repo = $1 and head_sha = $2 and check_run_id = $3/*check*/`, repo, c.verdict.Head, id)
				if deleteErr != nil {
					log.Error(j.logPrefix+" forget a run owned by another App", "check_run", id, "run_app_id", run.AppID, "app_id", appID, "error", deleteErr)
				} else if tag.RowsAffected() > 0 {
					log.Info(j.logPrefix+" forget a run owned by another App", "check_run", id, "run_app_id", run.AppID, "app_id", appID)
				}
			} else {
				log.Info(j.logPrefix+" retain a refused run", "check_run", id, "run_app_id", run.AppID, "app_id", appID, "error", errors.Join(readErr, appErr))
			}
		case hasStatus && !c.create && (status.Status == 404 || status.Status == 410):
			if _, err := j.exec(ctx, lease, `delete from merge_window_verdicts where repo = $1 and head_sha = $2/*check*/`, repo, c.verdict.Head); err != nil {
				log.Error(j.logPrefix+" forget a run GitHub refused to patch", "error", err)
			}
		}
		return
	}
	if c.create {
		log.Info(j.logPrefix+" create a check run", "reason", c.reason, "check_run", id)
	}
	row := verdictRow{id: id, conclusion: c.verdict.Conclusion, title: c.verdict.Title, summary: c.summary,
		postedAt: at, confirmed: c.create || c.update || c.row.confirmed, revision: c.revision, appID: p.appID}
	if err := j.confirmPublication(ctx, lease, reservation, repo, c.verdict.Head, row); err != nil {
		j.publicationReceipt(e, reservation, id)
		p.all = false
		log.Error(j.logPrefix+" record the posted check run", "error", err)
		return
	}
	log.Info(j.logPrefix+" posted the check run", "check_run_id", id)
	if c.create {
		p.cost.created++
	} else if c.update {
		p.updated++
	} else {
		p.cost.patched++
	}
}
