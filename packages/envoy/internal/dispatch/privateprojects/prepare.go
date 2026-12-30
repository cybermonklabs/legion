package privateprojects

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func privacyOf(privacy access.ProjectPrivacy) envoybus.ProjectPrivacy {
	channels := privacy.SlackChannels
	if channels == nil {
		channels = []string{}
	}
	return envoybus.ProjectPrivacy{
		Explained: privacy.Explained(), Newest: privacy.Newest, NewestAt: privacy.NewestAt,
		NewestState: privacy.NewestState, SlackChannels: channels,
	}
}

func (w *Writer) prepare(ctx context.Context, projects []envoybus.MissingProject) (map[string]envoybus.ProjectPrivacy, error) {
	prepared := make(map[string]envoybus.ProjectPrivacy, len(projects))
	var failures []error
	if w.Count != nil {
		w.Count.noteLost(projects)
	}
	for _, project := range projects {
		privacy, err := w.prepareOne(ctx, project, 0)
		switch {
		case errors.Is(err, errLocked):
			w.pending = append(w.pending, project)
			prepared[project.Project] = envoybus.ProjectPrivacy{Deferred: true}
		case err != nil:
			failures = append(failures, fmt.Errorf("prepare project %s again: %w: %w", project.Project, errUnprepared, err))
		default:
			prepared[project.Project] = privacy
		}
	}
	return prepared, errors.Join(failures...)
}

func (w *Writer) preparePending(ctx context.Context) error {
	pending := w.pending
	w.pending = nil
	var failures []error
	for _, project := range pending {
		w.again = true
		if _, err := w.prepareOne(ctx, project, cmp.Or(w.retryWait, cmp.Or(w.lockWait, lockWait)/time.Duration(len(pending)))); err != nil {
			w.locked = w.locked || errors.Is(err, errLocked)
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (w *Writer) prepareOne(ctx context.Context, project envoybus.MissingProject, wait time.Duration) (envoybus.ProjectPrivacy, error) {
	ctx, cancel := context.WithTimeout(ctx, wait+repairTimeout)
	defer cancel()
	var event model.Event
	var changed bool
	err := pgx.BeginFunc(ctx, w.DB, func(tx pgx.Tx) error {
		if wait == 0 {
			held, err := store.TryLockOwners(ctx, tx, store.ProjectOwner(project.Project))
			if err != nil {
				return err
			}
			if len(held) == 0 {
				return errLocked
			}
		}
		bound := fmt.Sprintf("%dms", max(wait, tryWait).Milliseconds())
		if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, bound); err != nil {
			return err
		}
		var err error
		event, changed, err = access.RestartSwitch(ctx, tx, w.Events, project.Project, project.Revision, project.State)
		return err
	})
	if store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		err = fmt.Errorf("%w: %w", errLocked, err)
	}
	if err != nil {
		return envoybus.ProjectPrivacy{}, err
	}
	if changed {
		w.Events.Publish(event)
		w.lostEntry(project.Project)
	}
	projects, err := access.ReadPrivacy(ctx, w.DB, map[string]int64{project.Project: 0})
	if err != nil {
		return envoybus.ProjectPrivacy{}, err
	}
	now := projects[project.Project]
	if w.privacy != nil {
		w.privacy[project.Project] = now
	}
	if changed {
		return privacyOf(now), nil
	}
	if w.Count != nil {
		w.Count.noteLost([]envoybus.MissingProject{{Project: project.Project, Revision: now.Newest}})
	}
	return envoybus.ProjectPrivacy{Deferred: true}, nil
}

func (w *Writer) lostEntry(project string) {
	if w.lostEntries == nil {
		w.lostEntries = map[string]bool{}
	}
	if !w.lostEntries[project] {
		w.logger().Warn("dispatch: a private project's entry was lost from the private-projects bucket", "project", project)
		w.lostEntries[project] = true
	}
}
