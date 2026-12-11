package github

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

// ReadsEvery is how often ReadGrants reads the covered-repositories list again.
const ReadsEvery = time.Minute

// readReason is the sentence each read grant's request carries.
const readReason = "webhook intake's processor reads the check runs, check suites, commit statuses and pull requests of these tracked repositories to reconcile and answer their CI records"

// ReadGrantsConfig is the processor's read grants.
type ReadGrantsConfig struct {
	// Cipher is the route to Cipher the grants are asked through.
	Cipher *Cipher
	// Entry is the read entry ENVOY_INTAKE_GITHUB_READ_PROFILE names.
	Entry string
	// Installations is the hook list's installations, by account: a covered repository of an
	// account they do not name gets no request.
	Installations map[string]string
	// Covered reads Dispatch's covered-repositories list, each "<owner>/<name>": the processor's
	// covered-repositories read gives it.
	Covered func(ctx context.Context) ([]string, error)
	// Live reads the live grants; nil reads none.
	Live *Live
	// Clock, Logger and Metrics are each Keeper's.
	Clock   clock.Clock
	Logger  *slog.Logger
	Metrics *Metrics
}

// ReadGrants keeps the read entry's grants (R13): for each account the installations name, its
// repositories of the covered list, at most cipherclient.MaxTargetRepositories to a request, never a
// whole account and never one the list does not name, each group under a Keeper of its own, asked
// again when the list changes. A repository is covered only while the live grant of its group is
// live (Covers), and each event that leaves one uncovered is counted in
// envoy_intake_github_grant_refusals_total{reason}: a refusal, a grant that ended with no new one, a
// call refused for a grant Cipher ended, a grant a read no longer lists before its end, and, once
// for each account, a covered repository of an account the installations do not name
// (no_installation), which is logged at ERROR and left to Dispatch.
type ReadGrants struct {
	config ReadGrantsConfig
	// lifecycle serializes refresh and shutdown, including their joins, without blocking
	// coverage lookups on mu while a removed Keeper finishes its broker call.
	lifecycle sync.Mutex

	mu sync.Mutex
	// running is each group's Keeper, by its target's key, and the end of its run.
	running map[string]*readGrant
	// byRepository is the key of each covered repository's group.
	byRepository map[string]string
	// missing is each account logged and counted as no installation's, until the list no longer
	// names it.
	missing map[string]bool
	// covered is the list last planned, to tell a change.
	covered string
}

// readGrant is one group's Keeper and the end of its run.
type readGrant struct {
	keeper *Keeper
	stop   context.CancelFunc
	done   chan struct{}
}

// NewReadGrants is the read grants config describes, asking for none yet (Run, Refresh).
func NewReadGrants(config ReadGrantsConfig) (*ReadGrants, error) {
	if config.Cipher == nil || config.Covered == nil || config.Entry == "" {
		return nil, errors.New("intake github: read grants need Cipher, the read entry and the covered list")
	}
	if config.Clock == nil {
		config.Clock = clock.Real()
	}
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	return &ReadGrants{config: config, running: map[string]*readGrant{}, byRepository: map[string]string{}, missing: map[string]bool{}}, nil
}

// Run reads the covered list at once and every ReadsEvery until ctx ends, asking for the grants of
// each change, and then stops every group.
func (r *ReadGrants) Run(ctx context.Context) {
	defer r.stopAll()
	for {
		if err := r.Refresh(ctx); err != nil && ctx.Err() == nil {
			r.config.Logger.Warn("intake github: the covered repositories could not be read; the read grants stay as they were", "error", err.Error())
		}
		if r.config.Clock.Sleep(ctx, ReadsEvery) != nil {
			return
		}
	}
}

// Refresh reads the covered list once and, where it changed, starts a Keeper for each group it
// newly names and stops each it no longer names, leaving the others' grants in use.
func (r *ReadGrants) Refresh(ctx context.Context) error {
	r.lifecycle.Lock()
	defer r.lifecycle.Unlock()
	covered, err := r.config.Covered(ctx)
	if err != nil {
		return err
	}
	planned, missing := targets(covered, r.config.Installations)
	key := strings.Join(missing, ",") + ";"
	for _, target := range planned {
		key += target.key() + ";"
	}
	var stopped []*readGrant
	r.mu.Lock()
	defer func() {
		r.mu.Unlock()
		for _, running := range stopped {
			<-running.done
		}
	}()
	if key == r.covered {
		return nil
	}
	r.covered = key
	stillMissing := map[string]bool{}
	for _, account := range missing {
		stillMissing[account] = true
		if r.missing[account] {
			continue
		}
		r.config.Logger.Error("intake github: covered repositories of an account the hook list's installations do not name get no read grant; Dispatch keeps them",
			"entry", r.config.Entry, "account", account, "reason", ReasonNoInstallation)
		r.config.Metrics.uncovered(ReasonNoInstallation)
	}
	r.missing = stillMissing
	wanted := map[string]Target{}
	byRepository := map[string]string{}
	for _, target := range planned {
		key := target.key()
		wanted[key] = target
		for _, repository := range target.Repositories {
			byRepository[repository] = key
		}
	}
	for key, running := range r.running {
		if _, keep := wanted[key]; !keep {
			running.stop()
			stopped = append(stopped, running)
			delete(r.running, key)
		}
	}
	for key, target := range wanted {
		if _, started := r.running[key]; started {
			continue
		}
		keeper, err := NewKeeper(KeeperConfig{
			Cipher: r.config.Cipher, Entry: r.config.Entry, Target: target, Reason: readReason, Live: r.config.Live,
			Clock: r.config.Clock, Logger: r.config.Logger, Metrics: r.config.Metrics, Uncovered: r.config.Metrics.uncovered,
		})
		if err != nil {
			return err
		}
		runCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
		running := &readGrant{keeper: keeper, stop: stop, done: make(chan struct{})}
		go func() {
			defer close(running.done)
			keeper.Run(runCtx)
		}()
		r.running[key] = running
	}
	r.byRepository = byRepository
	return nil
}

// stopAll stops every group's Keeper and waits for each.
func (r *ReadGrants) stopAll() {
	r.lifecycle.Lock()
	defer r.lifecycle.Unlock()
	r.mu.Lock()
	stopped := make([]*readGrant, 0, len(r.running))
	for key, running := range r.running {
		running.stop()
		stopped = append(stopped, running)
		delete(r.running, key)
	}
	r.byRepository = map[string]string{}
	r.covered = ""
	r.mu.Unlock()
	for _, running := range stopped {
		<-running.done
	}
}

// keeperOf is the Keeper of repository's group, nil where the list names it in none.
func (r *ReadGrants) keeperOf(repository string) *Keeper {
	account, name, ok := splitRepository(repository)
	if !ok {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	running, ok := r.running[r.byRepository[strings.ToLower(account)+"/"+name]]
	if !ok {
		return nil
	}
	return running.keeper
}

// Covers reports whether a live grant names repository, "<owner>/<name>": the processor covers
// it only while one does.
func (r *ReadGrants) Covers(repository string) bool {
	keeper := r.keeperOf(repository)
	return keeper != nil && keeper.Covered()
}

// Transport is the transport of the grant that names repository, and false where the covered list
// names it in no group: each call through it goes through Cipher's proxy under that grant, and none
// is sent while it is not live.
func (r *ReadGrants) Transport(repository string) (http.RoundTripper, bool) {
	keeper := r.keeperOf(repository)
	if keeper == nil {
		return nil, false
	}
	return keeper.Transport(), true
}
