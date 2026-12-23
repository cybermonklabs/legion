package outbox

import (
	"context"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

type controllerClaimsWatcher interface {
	WatchControllerClaims(context.Context, func(project string)) error
}

type controllerWakes struct {
	ready    chan struct{}
	mu       sync.Mutex
	projects map[string]struct{}
}

func (w *controllerWakes) offer(project string) {
	w.mu.Lock()
	w.projects[project] = struct{}{}
	w.mu.Unlock()
	select {
	case w.ready <- struct{}{}:
	default:
	}
}

func (w *controllerWakes) take() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	projects := make([]string, 0, len(w.projects))
	for project := range w.projects {
		projects = append(projects, project)
	}
	clear(w.projects)
	return projects
}

func (o *Outbox) startControllerWakes(ctx context.Context) (*controllerWakes, func()) {
	watcher, ok := o.deps.RoleClaims.(controllerClaimsWatcher)
	if !ok {
		return &controllerWakes{}, func() {}
	}
	wakes := &controllerWakes{ready: make(chan struct{}, 1), projects: make(map[string]struct{})}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			if err := watcher.WatchControllerClaims(ctx, wakes.offer); err != nil && ctx.Err() == nil {
				o.deps.log().Debug("dispatch outbox: controller claim watch ended; timed retries remain active", "error", err)
			}
			timer := o.clock.NewTimer(retry.BaseDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C():
			}
		}
	}()
	return wakes, func() {
		cancel()
		<-done
	}
}

// A claim only changes when a verified feed can try to send. The publisher reads the role again
// before forwarding: a claim that ended during this wake supplies no destination.
// A new holder can take a feed even if its prior destination failed; the wake keeps that
// attempt's failure and count intact.
func (o *Outbox) makeControllerFeedsDue(ctx context.Context, projects []string) {
	if len(projects) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	if _, err := o.deps.Store.Pool.Exec(ctx, `
		with held as (
			select 1 from duty_holds where name = $3 and holder = $4 and expires_at > now()
		), ready as (
			update events set next_attempt_at = now()
			where coalesce(issue_key, artifact_id::text, project_key) = any($1::text[])
			  and project_key = any($1::text[]) and type = $2
			  and published_at is null and next_attempt_at > now()
			  and (payload ->> 'pending') is distinct from 'true'
			  and exists (select 1 from held)
		)
		update outbox_role_copy_expiries x set next_attempt_at = now()
		from events e where e.id = x.event_id and e.type = $2 and e.project_key = any($1::text[])
		  and x.settled_at is null and x.next_attempt_at > now() and exists (select 1 from held)
	`, projects, model.ControllerFeedEventType, publisherHold, o.instance); err != nil && ctx.Err() == nil {
		o.deps.log().Debug("dispatch outbox: could not wake pending controller feeds; timed retries remain active", "error", err)
	}
}
