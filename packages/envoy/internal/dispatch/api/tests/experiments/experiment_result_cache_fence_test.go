//go:build testhooks

package experiments_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestExperimentResultCacheRelabelAndRestoreWithoutAnIntermediateRead(t *testing.T) {
	t.Parallel()
	m := mountResultCache(t, api.ExperimentSettings{ResultCachePublicOnly: true})
	other := createCacheExperimentIssue(t, m.handler, "Another issue for an experiment label")
	cacheItem(t, m.handler, cacheStart, "live")
	m.refresh(t, true)
	_, original := cacheItem(t, m.handler, cacheStart, "hit")
	compareCacheSession(t, original, m.issue, m.issue+"-session-1")

	for _, labelled := range []string{other, m.issue} {
		changed, err := m.database.Pool.Exec(t.Context(), `
			update issues set labels = case key when $1 then array[$2]::text[] else '{}'::text[] end
			where key in ($3, $4)`, labelled, cacheExperimentLabel, m.issue, other)
		if err != nil || changed.RowsAffected() != 2 {
			t.Fatalf("move the label to %s: changed %d issues, error %v", labelled, changed.RowsAffected(), err)
		}
	}
	m.store.version.Store(2)
	_, live := cacheItem(t, m.handler, cacheStart, "live")
	compareCacheSession(t, live, m.issue, m.issue+"-session-2")
	m.refresh(t, true)
	_, renewed := cacheItem(t, m.handler, cacheStart, "hit")
	compareCacheSession(t, renewed, m.issue, m.issue+"-session-2")
}

func TestExperimentResultCacheRejectsAnOlderEpochAfterSwitchingCopies(t *testing.T) {
	t.Parallel()
	provider := &cacheAccessProvider{signal: core.ExperimentAccessSignal{Copy: "copy-a", Epoch: 6, Complete: true}}
	m := mountResultCache(t, api.ExperimentSettings{ResultCacheAccess: provider})
	setSignal := func(copy string, epoch uint64) {
		provider.mu.Lock()
		defer provider.mu.Unlock()
		provider.signal = core.ExperimentAccessSignal{Copy: copy, Epoch: epoch, Complete: true}
	}
	cacheItem(t, m.handler, cacheStart, "live")
	m.refresh(t, true)
	cacheItem(t, m.handler, cacheStart, "hit")
	setSignal("copy-b", 8)
	assertCacheWithheld(t, m.handler)
	cacheItem(t, m.handler, cacheStart, "live")
	m.refresh(t, true)
	cacheItem(t, m.handler, cacheStart, "hit")

	setSignal("copy-a", 5)
	assertCacheWithheld(t, m.handler)
	assertCacheWithheld(t, m.handler)
	m.refresh(t, false)
	setSignal("copy-a", 7)
	assertCacheWithheld(t, m.handler)
}

func TestExperimentResultCacheRestartsWithPrivacyPreparation(t *testing.T) {
	t.Parallel()
	m := mountResultCache(t, api.ExperimentSettings{ResultCachePublicOnly: true})
	cacheItem(t, m.handler, cacheStart, "live")
	m.refresh(t, true)
	cacheItem(t, m.handler, cacheStart, "hit")
	m.stop()
	if _, err := m.database.Pool.Exec(t.Context(), `
		insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
		values ('SBX', 1, 'preparing', 'alice@example.com', now())`); err != nil {
		t.Fatal(err)
	}

	options := m.options
	options.Store, options.Lifetime = m.database, t.Context()
	restarted, _, _, served := testserver.NewRegisteredTestServer(t, options)
	queries := m.store.bounds.Load()
	assertCacheWithheld(t, restarted)
	if api.ServerRefreshExperimentResultsForTest(served, t.Context()) {
		t.Fatal("the restarted preview published a cache generation during privacy preparation")
	}
	if got := m.store.bounds.Load(); got != queries {
		t.Fatalf("the restarted preview issued %d new primary reads during privacy preparation", got-queries)
	}
}
