package privateprojects

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/privacyentry"
)

const (
	missingEnvoy      = "Envoy"
	missingEventStore = "Dispatch's event store"
	missingOwnCheck   = "Dispatch's own check"
	missingStores     = "privacy stores"
)

const (
	countLine       = "dispatch: the count of a project that goes private begins"
	privateLine     = "dispatch: a project's switch to private has ended: it is private"
	unfinishedLine  = "dispatch: a project's switch to private was not ended; the next pass tries again"
	unconfirmedLine = "dispatch: Envoy did not confirm a project's entry at the end of its switch to private; the next pass asks again"
)

const (
	restrictedWait  = time.Second
	envoyNamedAfter = 30 * time.Minute
)

var (
	errNotCompared = errors.New("Envoy's list was not compared with the database")
	errStoppedLate = errors.New("the waiting time stopped while the switch ended")
)

// CountConfig is what a Count asks before it ends a switch. A part that is nil or zero has not
// answered, so no switch ends without it, but for Clock and Logger, which then are the real clock
// and the default logger. A process that keeps no Bucket says why in NoEnvoy: it ends no switch,
// and its Run only names the projects that have been going private for too long.
type CountConfig struct {
	Bucket     *envoybus.PrivateProjects
	NoEnvoy    string
	DB         *store.Pool
	Events     *events.Broker
	Wait       time.Duration
	Stores     []string
	Restricted func(context.Context) (bool, error)
	EventStore func(context.Context) ([]string, error)
	Checks     func(since time.Time) []access.SwitchCondition
	Clock      clock.Clock
	Logger     *slog.Logger
}

// Count ends each project's switch to private. It counts Envoy's waiting time from the pass that
// first finds the project's entry on Envoy's list at preparing, for the project's newest switch,
// and only while no message server of Envoy is seen to hang. The count is in memory and bound to
// the entry's revision and the list's store, so a restart, a lost entry and a newer switch each
// begin it again. Every Dispatch process counts, and the first that is through ends the switch.
type Count struct {
	config         CountConfig
	copies         func(context.Context) (envoybus.PrivateProjectsCopies, error)
	confirm        func(ctx context.Context, project, storeID string, expected envoybus.StoredPrivateProject) (bool, error)
	lockWait       time.Duration
	serversWake    chan struct{}
	eventStoreWake chan struct{}

	mu         sync.Mutex
	going      []string
	compared   bool
	lost       map[string]int64
	quiet      quiet
	unread     error
	counts     map[string]*counted
	stopped    map[string]string
	eventStore eventStoreAnswer
}

type counted struct {
	entry   envoybus.StoredPrivateProject
	storeID string
	began   time.Time
	since   time.Time

	reason  string
	missing []string
	failed  bool

	unconfirmed error
}

// NewCount makes a Count that has begun nothing.
func NewCount(config CountConfig) *Count {
	config.Clock = cmp.Or(config.Clock, clock.Real())
	config.Logger = cmp.Or(config.Logger, slog.Default())
	return &Count{
		config: config, copies: config.Bucket.Copies, confirm: config.Bucket.Confirm, lockWait: lockWait,
		serversWake: make(chan struct{}, 1), eventStoreWake: make(chan struct{}, 1),
		counts: map[string]*counted{}, stopped: map[string]string{}, lost: map[string]int64{},
	}
}

// Run does what a count needs between the passes until ctx ends: while a project goes private it
// asks Envoy's message servers and Dispatch's event store, and once a minute it names each project
// that has been going private for too long.
func (c *Count) Run(ctx context.Context) {
	var loops sync.WaitGroup
	for _, loop := range []duty.WokenLoop{
		{Wake: c.serversWake, Pass: c.askServers},
		{Wake: c.eventStoreWake, Pass: c.askEventStore},
		{Pass: c.nameTheLate},
	} {
		loop.Clock = c.config.Clock
		loops.Go(func() { duty.RunWoken(ctx, loop) })
	}
	loops.Wait()
}

// Pass takes what a pass of the Writer found, once it has made its repairs: the list as it stands,
// and what the database said of each project, nil where it was not read. It begins, stops and
// compares each count, and ends the switch of each project whose count is through and for which
// nothing is missing.
func (c *Count) Pass(ctx context.Context, synced envoybus.PrivateProjectsSync, privacy map[string]access.ProjectPrivacy) {
	if privacy == nil {
		return
	}
	going := goingPrivate(privacy)
	c.follow(going)
	if len(going) == 0 {
		return
	}
	restricted, err := false, errNotCompared
	if synced.Compared {
		restricted, err = c.restricted(ctx)
	}
	c.mu.Lock()
	c.unread = err
	c.mu.Unlock()
	if err != nil {
		return
	}
	for _, project := range going {
		c.judge(ctx, project, privacy[project].Newest, synced, restricted)
	}
	through := c.through()
	for _, project := range slices.Sorted(maps.Keys(through)) {
		c.finish(ctx, project, through[project], c.lockWait/time.Duration(len(through)))
	}
}

// NoteCompared tells that a pass has read both stores and stored its repairs.
func (c *Count) NoteCompared() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.compared = true
}

// Compared reports whether a pass of this process has read both stores and stored its repairs
// since the start. Until then a project that the database calls private can have lost its switch.
func (c *Count) Compared() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.compared
}

// Lost reports whether a pass found the entry of the project's row revision missing from Envoy's
// list and no pass since has found it there. Until a newer row's entry is, a listener can take the
// project for public, whatever the row says.
func (c *Count) Lost(project string, revision int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return revision != 0 && c.lost[project] == revision
}

func (c *Count) noteLost(projects []envoybus.MissingProject) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, project := range projects {
		c.lost[project.Project] = project.Revision
	}
}

func (c *Count) noteStanding(entries map[string]envoybus.StoredPrivateProject) {
	c.mu.Lock()
	defer c.mu.Unlock()
	maps.DeleteFunc(c.lost, func(project string, revision int64) bool {
		entry, listed := entries[project]
		return listed && entry.Entry.Revision == revision
	})
}

// Missing names what a project that goes private still waits for, sinceClick after its newest
// switch by the database's time. revision is that switch's newest row: a count of an earlier row
// answers nothing for it. Before its count is through that is nothing, or Envoy from 30 minutes
// after that switch on, where this process has no waiting time to count, does not find the project
// on Envoy's list or does not see each of Envoy's message servers at work.
func (c *Count) Missing(project string, revision int64, sinceClick time.Duration) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	count := c.countOf(project, revision)
	switch {
	case c.isThrough(count):
		return slices.Clone(count.missing)
	case sinceClick >= envoyNamedAfter && c.envoyTrouble(project, count) != "":
		return []string{missingEnvoy}
	}
	return nil
}

func (c *Count) countOf(project string, revision int64) *counted {
	if count := c.counts[project]; count != nil && count.entry.Entry.Revision == revision {
		return count
	}
	return nil
}

func (c *Count) isThrough(count *counted) bool {
	return count != nil && c.unread == nil && c.quiet.through(count.began, c.config.Wait, c.config.Clock.Now())
}

func (c *Count) envoyTrouble(project string, count *counted) string {
	switch {
	case c.config.NoEnvoy != "":
		return c.config.NoEnvoy
	case c.config.Wait <= 0:
		return "no waiting time is set"
	case c.unread != nil:
		return c.unread.Error()
	case count == nil:
		return cmp.Or(c.stopped[project], "this process has not found its entry on Envoy's list")
	case !c.quiet.stands(c.config.Clock.Now()):
		return c.quiet.trouble()
	}
	return ""
}

func goingPrivate(privacy map[string]access.ProjectPrivacy) []string {
	var going []string
	for project, says := range privacy {
		if says.Private && says.NewestState == privacyentry.Preparing {
			going = append(going, project)
		}
	}
	slices.Sort(going)
	return going
}

func (c *Count) anyGoing() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.going) > 0
}

func (c *Count) follow(going []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	first := len(c.going) == 0 && len(going) > 0
	c.going = going
	maps.DeleteFunc(c.counts, func(project string, _ *counted) bool { return !slices.Contains(going, project) })
	maps.DeleteFunc(c.stopped, func(project, _ string) bool { return !slices.Contains(going, project) })
	if len(going) == 0 {
		c.quiet, c.unread = quiet{}, nil
	}
	if first {
		for _, wake := range []chan struct{}{c.serversWake, c.eventStoreWake} {
			select {
			case wake <- struct{}{}:
			default:
			}
		}
	}
}

func (c *Count) restricted(ctx context.Context) (bool, error) {
	if c.config.Restricted == nil {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, restrictedWait)
	defer cancel()
	return c.config.Restricted(ctx)
}

func (c *Count) judge(ctx context.Context, project string, newest int64, synced envoybus.PrivateProjectsSync, restricted bool) {
	entry, listed := synced.Entries[project]
	switch {
	case !listed:
		c.stop(project, "its entry was missing from Envoy's list")
		return
	case entry.Entry.State != privacyentry.Preparing || entry.Entry.Revision != newest:
		c.stop(project, "its entry named another switch")
		return
	case synced.StoreID == "":
		c.stop(project, "the store of Envoy's list carries no identity")
		return
	case !restricted:
		c.stop(project, "Envoy had no answer that something is private")
		return
	}
	reason := c.beginning(project, entry, synced.StoreID)
	if reason == "" {
		return
	}
	var since time.Time
	if err := c.config.DB.QueryRow(ctx, `select clock_timestamp()`).Scan(&since); err != nil {
		c.stop(project, "the database did not say its time")
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.config.Clock.Now()
	count := &counted{entry: entry, storeID: synced.StoreID, began: now, since: since, reason: reason}
	c.counts[project] = count
	delete(c.stopped, project)
	if c.quiet.stands(now) {
		c.logBeginning(project, count, "")
	}
}

func (c *Count) stop(project, reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.counts, project)
	c.stopped[project] = reason
}

func (c *Count) beginning(project string, entry envoybus.StoredPrivateProject, storeID string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	count := c.counts[project]
	switch {
	case count == nil:
		return cmp.Or(c.stopped[project], "its entry is on Envoy's list")
	case count.storeID != storeID:
		return "Envoy's list is in another store"
	case count.entry.Entry.Revision != entry.Entry.Revision:
		return "the project has a newer switch"
	case count.entry.Revision != entry.Revision:
		return "its entry was written again"
	}
	return ""
}

func (c *Count) logBeginning(project string, count *counted, reason string) {
	c.config.Logger.Info(countLine, "project", project, "reason", cmp.Or(count.reason, reason))
	count.reason = ""
}

func (c *Count) through() map[string]*counted {
	c.mu.Lock()
	defer c.mu.Unlock()
	through := map[string]*counted{}
	for project, count := range c.counts {
		if c.isThrough(count) {
			through[project] = count
		}
	}
	return through
}

func (c *Count) checks(count *counted) []access.SwitchCondition {
	var own []access.SwitchCondition
	if c.config.Checks != nil {
		own = c.config.Checks(count.since)
	}
	if len(own) == 0 {
		own = []access.SwitchCondition{nil}
	}
	return append(slices.Clone(own), c.eventStoreCheck(count.began))
}

func (c *Count) stillThrough(count *counted) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.isThrough(count)
}

func (c *Count) finish(ctx context.Context, project string, count *counted, wait time.Duration) {
	ctx, cancel := context.WithTimeout(ctx, wait+repairTimeout)
	defer cancel()
	var ended access.FinishedSwitch
	err := pgx.BeginFunc(ctx, c.config.DB, func(tx pgx.Tx) error {
		bound := fmt.Sprintf("%dms", max(wait, tryWait).Milliseconds())
		if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, bound); err != nil {
			return fmt.Errorf("bound the waits for its locks: %w", err)
		}
		var err error
		ended, err = access.FinishSwitch(ctx, tx, project, count.entry.Entry.Revision, access.SwitchConditions{
			Events: c.config.Events, Stores: c.config.Stores, Checks: c.checks(count),
			Confirm: func(ctx context.Context) (bool, error) {
				confirmed, err := c.confirm(ctx, project, count.storeID, count.entry)
				if err == nil && confirmed && !c.stillThrough(count) {
					return false, errStoppedLate
				}
				return confirmed, err
			},
		})
		return err
	})
	if err == nil && ended.Finished {
		c.config.Events.Publish(ended.Event)
		c.config.Logger.Info(privateLine, "project", project)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		if !count.failed && !errors.Is(ctx.Err(), context.Canceled) {
			c.config.Logger.Warn(unfinishedLine, "project", project, "error", err)
		}
		count.failed, count.missing = true, []string{missingOwnCheck}
		return
	}
	if ended.Unconfirmed != nil && count.unconfirmed == nil {
		c.config.Logger.Warn(unconfirmedLine, "project", project, "error", ended.Unconfirmed)
	}
	count.failed, count.missing, count.unconfirmed = false, ended.Missing, ended.Unconfirmed
	if (ended.Finished || ended.Superseded) && c.counts[project] == count {
		delete(c.counts, project)
	}
}
