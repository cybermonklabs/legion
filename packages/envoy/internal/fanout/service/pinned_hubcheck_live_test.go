//go:build natslive

package service_test

import (
	"log/slog"
	"maps"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsversion"
)

func TestAReplacementPinnedConnectionChecksTheHubBeforeWriting(t *testing.T) {
	w := hubWorld(t)
	storageProxy := testnats.StartProxy(t, w.rig.Servers[0].URL(), testnats.ProxyRecordSubjects())
	storageProxy.AnnounceBuild(patchedHub.Version, patchedHub.GitCommit)
	conn, err := store.DialStorage(t.Name(), []string{storageProxy.URL()}, w.rig.Fanout.Seed, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	pinnedProxy := testnats.StartProxy(t, w.rig.Servers[1].URL(), testnats.ProxyRecordSubjects())
	pinnedProxy.AnnounceBuild(patchedHub.Version, patchedHub.GitCommit)
	pinned := w.rig.KeepPinned(t, pinnedProxy.URL())
	opts := w.options("pinned-replacement")
	opts.Pinned = pinned
	opts.HubGate = hubFactory(t, natsversion.HubRule{General: true, Patched: []natsversion.HubBuild{patchedHub}})
	s, err := service.Run(conn, opts)
	if err != nil {
		t.Fatal(err)
	}
	r := &replica{Service: s, holder: opts.Settings.Holder, conn: conn, proxy: storageProxy, health: httptest.NewServer(s.Handler())}
	t.Cleanup(func() {
		if err := s.Drain(testnats.Context(t)); err != nil {
			t.Errorf("drain: %v", err)
		}
		r.health.Close()
	})
	requireHubServing(t, w, r)
	previous := pinned.Client()
	pinnedProxy.AnnounceBuild("2.15.4", "unlisted")
	previous.Connection().Close()
	testwait.Until(t, "the pinned socket to be replaced", func() (bool, bool) {
		changed := pinned.Client() != previous
		return changed, changed
	})
	requireHubRefused(t, r, natsversion.ErrHubNotFixed)
	before := hubStoreState(t, w)
	testwait.Span(t, time.Second, "the refused pinned replacement must block writes on the still-passing storage socket")
	if after := hubStoreState(t, w); !maps.Equal(before, after) {
		t.Fatalf("pinned refusal changed %v to %v", before, after)
	}
}
