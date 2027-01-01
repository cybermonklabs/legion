package outbox

import (
	"context"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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
		if err := watcher.WatchControllerClaims(ctx, wakes.offer); err != nil && ctx.Err() == nil {
			o.deps.log().Debug("dispatch outbox: controller claim watch ended; timed retries remain active", "error", err)
		}
	}()
	return wakes, func() {
		cancel()
		<-done
	}
}

func (o *Outbox) makeControllerFeedsDue(ctx context.Context, projects []string) {
	if len(projects) == 0 {
		return
	}
	if _, err := o.deps.Store.Pool.Exec(ctx, `
		with ready as (
			update events set next_attempt_at = now()
			where coalesce(issue_key, artifact_id::text, project_key) = any($1::text[])
			  and project_key = any($1::text[]) and type = $2
			  and published_at is null and next_attempt_at > now()
			  and (payload ->> 'pending') is distinct from 'true'
		), custody as (
			update outbox_controller_feeds set check_at = now()
			where project_key = any($1::text[]) and accepted_at is null and check_at > now()
		)
		update outbox_role_copy_expiries x set next_attempt_at = now()
		from events e where e.id = x.event_id and e.type = $2 and e.project_key = any($1::text[])
		  and x.settled_at is null and x.next_attempt_at > now()
	`, projects, model.ControllerFeedEventType); err != nil && ctx.Err() == nil {
		o.deps.log().Debug("dispatch outbox: could not wake pending controller feeds; timed retries remain active", "error", err)
	}
}
