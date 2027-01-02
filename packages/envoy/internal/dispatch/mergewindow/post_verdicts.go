package mergewindow

import (
	"cmp"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

func comparePosts(a, b change) int {
	aGroup, bGroup := a.verdict.mergeGroup(), b.verdict.mergeGroup()
	if order := falseFirst(!aGroup, !bGroup); order != 0 {
		return order
	}
	if aGroup && bGroup {
		return cmp.Or(falseFirst(a.queuePosition == 0, b.queuePosition == 0), cmp.Compare(a.queuePosition, b.queuePosition))
	}
	return cmp.Or(falseFirst(!a.clears(), !b.clears()), postOrder(a.verdict.Rank, b.verdict.Rank))
}

type publicationPost struct {
	publication *publication
	create      change
}

func installationOrder(pubs []*publication) []publicationPost {
	var frees, holds []publicationPost
	for _, p := range pubs {
		for _, c := range p.creates {
			if c.unreadRelabel() {
				continue
			}
			if c.verdict.mergeGroup() {
				c.queuePosition = p.groupPosition(c.verdict.Head)
			}
			if c.holds() {
				holds = append(holds, publicationPost{publication: p, create: c})
			} else {
				frees = append(frees, publicationPost{publication: p, create: c})
			}
		}
	}
	byOrder := func(a, b publicationPost) int {
		return cmp.Or(comparePosts(a.create, b.create), strings.Compare(a.publication.repo, b.publication.repo),
			strings.Compare(a.create.verdict.Head, b.create.verdict.Head))
	}
	slices.SortFunc(frees, byOrder)
	slices.SortFunc(holds, byOrder)
	order := make([]publicationPost, 0, len(frees)+len(holds))
	freeing := make(map[*publication]bool, len(pubs))
	for _, f := range frees {
		if !freeing[f.publication] {
			freeing[f.publication] = true
			for _, h := range holds {
				if h.publication == f.publication && h.create.revokes {
					order = append(order, h)
				}
			}
		}
		order = append(order, f)
	}
	for _, h := range holds {
		if !h.create.revokes || !freeing[h.publication] {
			order = append(order, h)
		}
	}
	return order
}

func (e *Evaluator) publish(pubs []*publication) {
	for _, x := range installationOrder(pubs) {
		p := x.publication
		if e.send(pubs, p, x.create); !p.capped {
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

func (e *Evaluator) send(pubs []*publication, p *publication, c change) {
	for {
		if e.renew(p); p.stopped {
			return
		}
		if (c.group || c.verdict.mergeGroup()) && p.destroyed[c.verdict.Head] {
			p.left--
			p.log.Info("dispatch: merge window: drop the run of a merge group destroyed while the pass waited", "head", c.verdict.Head)
			return
		}
		e.post(p, c)
		frees := p.freesAt
		if frees.IsZero() {
			return
		}
		p.freesAt = time.Time{}
		clk := e.clock()
		wait := frees.Sub(clk.Now())
		*p.waitLeft -= max(wait, 0)
		if err := clk.Sleep(p.ctx, wait); err != nil {
			p.cost.deferred += p.left
			p.capped = true
			p.stop(frees)
			return
		}
		e.forgetDestroyedGroups(pubs)
	}
}

func (e *Evaluator) forgetDestroyedGroups(pubs []*publication) {
	for _, p := range pubs {
		var heads []string
		for _, c := range slices.Concat(p.creates, p.patches) {
			if c.group || c.verdict.mergeGroup() {
				heads = append(heads, c.verdict.Head)
			}
		}
		if p.stopped || len(heads) == 0 {
			continue
		}
		rows, err := p.lease.Query(p.ctx, `select head_sha from merge_window_merge_groups where repo=$1 and destroyed_at is not null and head_sha=any($2::text[])`, p.repo, heads)
		if err == nil {
			var head string
			_, err = pgx.ForEachRow(rows, []any{&head}, func() error {
				if p.destroyed == nil {
					p.destroyed = map[string]bool{}
				}
				p.destroyed[head] = true
				return nil
			})
		}
		if err != nil {
			p.log.Error("dispatch: merge window: read the merge groups destroyed while the pass waited", "error", err)
			p.stop(time.Time{})
		}
	}
}

func (e *Evaluator) patch(publications []*publication) {
	type pending struct {
		p *publication
		c change
	}
	var all []pending
	for _, p := range publications {
		for _, c := range p.creates {
			if c.unreadRelabel() {
				all = append(all, pending{p, c})
			}
		}
		for _, c := range p.patches {
			all = append(all, pending{p, c})
		}
	}
	slices.SortStableFunc(all, func(a, b pending) int {
		if order := writeOrder(a.c, b.c, a.p.journal.named()); order != 0 {
			return order
		}
		if a.c.capWait != b.c.capWait {
			return falseFirst(a.c.capWait, b.c.capWait)
		}
		return cmp.Or(failureFirst(a.c, b.c), cmp.Compare(a.p.order, b.p.order), strings.Compare(a.c.verdict.Head, b.c.verdict.Head))
	})
	for _, x := range all {
		e.send(publications, x.p, x.c)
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
	group := c.group || c.verdict.mergeGroup()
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
		waits := p.waitLeft != nil && spent.hour < perHour && !c.halfBound(j.named()) && due.Sub(reservedAt) <= *p.waitLeft
		log.Info(j.logPrefix+" check-write budget refused", "retry_at", due,
			"minute_attempts", spent.minute, "hour_attempts", spent.hour, "waits", waits)
		if waits {
			p.freesAt = due
			return
		}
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
