package outbox

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/roles"
)

const (
	controllerWatchRetry      = time.Second
	controllerWatchRetryBound = 30 * time.Second
)

var controllerWatchBackoff = retry.Backoff{Base: controllerWatchRetry, Cap: controllerWatchRetryBound}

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

func (w *controllerWakes) restore(projects []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, project := range projects {
		w.projects[project] = struct{}{}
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
	watch := o.deps.WatchControllerClaims
	if watch == nil {
		if o.deps.RoleClaims != nil {
			o.deps.log().Warn("dispatch outbox: role claims are read but no controller claim watch is wired; pending controller feeds wait for their timed retries", "instance", o.instance)
		}
		return &controllerWakes{}, func() {}
	}
	wakes := &controllerWakes{ready: make(chan struct{}, 1), projects: make(map[string]struct{})}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		wait, level := controllerWatchRetry, slog.LevelWarn
		for {
			err := watch(ctx, wakes.offer)
			if ctx.Err() != nil {
				return
			}
			if err == nil {
				wait, level = controllerWatchRetry, slog.LevelWarn
			}
			o.deps.log().Log(ctx, level, "dispatch outbox: the controller claim watch ended and starts again after a wait, reading every current claim", "instance", o.instance, "wait", wait, "error", err)
			if o.clock.Sleep(ctx, wait) != nil {
				return
			}
			wait, level = controllerWatchBackoff.Next(wait), slog.LevelDebug
		}
	}()
	return wakes, func() {
		cancel()
		<-done
	}
}

func makeControllerFeedsDue(ctx context.Context, deps Deps, projects []string) error {
	if len(projects) == 0 {
		return nil
	}
	_, err := deps.Store.Pool.Exec(ctx, `
		with legacy_ids as materialized (
			select e.id from events e
			where (select legacy_writes from event_delivery_rollout where one)
			  and coalesce(e.issue_key, e.artifact_id::text, e.project_key) = any($1::text[])
			  and e.project_key = any($1::text[]) and e.type = $2
			  and e.published_at is null and e.next_attempt_at > now()
			  and (e.payload ->> 'pending') is distinct from 'true'
			order by e.id for no key update of e
		), ready as (
			update events e set next_attempt_at = now()
			from legacy_ids r where e.id = r.id
		), state_ids as materialized (
			select s.id from event_delivery_state s
			join event_delivery_queue q on q.id = s.id
			where not (select legacy_writes from event_delivery_rollout where one)
			  and q.feed and q.owner = any($1::text[]) and q.next_attempt_at > now()
			  and s.published_at is null and s.next_attempt_at > now()
			order by s.id for no key update of s
		), state_ready as (
			update event_delivery_state s set next_attempt_at = now()
			from state_ids r where s.id = r.id
		), custody as (
			update outbox_controller_feeds set check_at = now()
			where project_key = any($1::text[]) and accepted_at is null and check_at > now()
		)
		update outbox_role_copy_expiries x set next_attempt_at = now()
		from events e where e.id = x.event_id and e.type = $2 and e.project_key = any($1::text[])
		  and x.settled_at is null and x.next_attempt_at > now()
	`, projects, model.ControllerFeedEventType)
	return err
}

func parkedProjects(events []*batchEvent) []string {
	var projects []string
	for _, event := range events {
		if (event.outcome.state == parked || !event.due && event.parked) && !slices.Contains(projects, event.project()) {
			projects = append(projects, event.project())
		}
	}
	return projects
}

func recheckParkedFeeds(ctx context.Context, deps Deps, projects []string) {
	var claimed []string
	for _, project := range projects {
		resolution, err := resolveRole(ctx, deps, contracts.ControllerRoleToken(strings.ToLower(project)))
		if err == nil && resolution.State != roles.Unclaimed {
			claimed = append(claimed, project)
		}
	}
	if err := makeControllerFeedsDue(ctx, deps, claimed); err != nil && ctx.Err() == nil {
		deps.log().Warn("dispatch outbox: could not release the parked controller feeds of a role claimed while they were parked", "projects", claimed, "error", err)
	}
}
