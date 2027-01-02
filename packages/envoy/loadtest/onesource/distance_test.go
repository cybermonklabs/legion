package onesource_test

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/onesource"
	"github.com/sjawhar/envoy/loadtest/signin"
)

func attended(t *testing.T, station *onesource.Station, out io.Writer) (*onesource.Distant, string) {
	t.Helper()
	dir := t.TempDir()
	ctx, stop := context.WithCancel(context.Background())
	station.Log, station.Now = onesource.NewLog(io.Discard, time.Now), time.Now
	attendant := &onesource.Attendant{Station: station, Files: onesource.Folder(dir), Writing: time.Millisecond, Within: time.Second}
	ended := make(chan error, 1)
	go func() { ended <- attendant.Attend(ctx) }()
	t.Cleanup(func() {
		stop()
		if err := <-ended; !errors.Is(err, context.Canceled) {
			t.Errorf("the attendant ends with %v", err)
		}
	})
	return &onesource.Distant{Files: onesource.Folder(dir), Out: out, Every: time.Millisecond}, dir
}

func TestAnAskingThatFailsComesBackWithItsWordAndTheNextOneIsAnswered(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithTimeout(context.Background(), 20*time.Second)
	defer stop()
	var out bytes.Buffer
	distant, _ := attended(t, &onesource.Station{Runs: 30}, &out)
	for _, c := range []struct {
		asking onesource.Asking
		says   string
	}{
		{onesource.Asking{Do: "a-planted-word"}, "nobody knows what was asked for"},
		{onesource.Asking{Do: onesource.DoClone, Database: "postgres://a-planted-word:x@h:port/"}, "the clone has no address"},
		{onesource.Asking{Do: onesource.DoClone, Database: "postgres://a-planted-word:x@h:1/d"}, ""},
		{onesource.Asking{Do: onesource.DoAlone, Runs: 29}, "the measuring runs each item another number of times than the program that asks for it"},
	} {
		_, err := distant.Ask(ctx, c.asking, nil)
		if (err == nil) != (c.says == "") || err != nil && err.Error() != c.says {
			t.Errorf("%s: %v; want %q", c.asking.Do, err, c.says)
		}
	}
	if strings.Contains(out.String(), "planted") {
		t.Errorf("the log holds a value: %s", out.String())
	}
}

func TestALoadEndsWithTheMeasuringBesideItOnlyWhereThatHasFailed(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	for _, c := range []struct {
		do     onesource.Deed
		failed string
		ends   bool
	}{{onesource.DoHour, "starting the load", true}, {onesource.DoHour, "", false}, {onesource.DoBeside, "a write", false}} {
		dir := onesource.Folder(t.TempDir())
		distant := &onesource.Distant{Files: dir, Out: io.Discard, Every: time.Millisecond}
		raw, err := json.Marshal(onesource.Answered{Failed: c.failed, Hour: &onesource.Hour{Late: true}})
		if err = errors.Join(err, dir.Put(ctx, "1.writing", nil), dir.Put(ctx, "1.answered", raw)); err != nil {
			t.Fatal(err)
		}
		ended := false
		answer, err := distant.Ask(ctx, onesource.Asking{Do: c.do}, func(running context.Context) error {
			limit := 200 * time.Millisecond
			if c.ends {
				limit = time.Minute
			}
			select {
			case <-running.Done():
				ended = true
			case <-time.After(limit):
			}
			return nil
		})
		if ended != c.ends || answer.Hour == nil || !answer.Hour.Late || (err == nil) != (c.failed == "") {
			t.Errorf("%s that says %q: what ran beside it was ended: %v, and the answer is %+v, %v", c.do, c.failed, ended, answer.Hour, err)
		}
	}
}

type nobodyThere struct{ onesource.Folder }

func (nobodyThere) Get(context.Context, string) ([]byte, bool, error) {
	return nil, false, errors.New("nobody measures")
}

func TestALoadEndsWhereNobodyMeasuresBesideIt(t *testing.T) {
	t.Parallel()
	distant := &onesource.Distant{Files: nobodyThere{onesource.Folder(t.TempDir())}, Out: io.Discard, Every: time.Millisecond}
	ended := false
	if _, err := distant.Ask(t.Context(), onesource.Asking{Do: onesource.DoHour}, func(running context.Context) error {
		select {
		case <-running.Done():
			ended = true
		case <-time.After(time.Minute):
		}
		return nil
	}); err == nil || !ended {
		t.Errorf("the load goes on alone: %v, %v", !ended, err)
	}
}

func TestTheAttendantWritesForAsLongAsTheMigrationTakes(t *testing.T) {
	t.Parallel()
	server, station, _, _ := besideAMigration(t)
	ctx, stop := context.WithTimeout(context.Background(), 40*time.Second)
	defer stop()
	var refuses atomic.Bool
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !refuses.Load() {
			server.ServeHTTP(w, r)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"code": "DATABASE_BUSY", "message": "a-planted-word"}`)
	}))
	defer refusing.Close()
	var out bytes.Buffer
	distant, _ := attended(t, station, &out)
	broken := onesource.Refuse("the migration broke")
	answer, err := distant.Ask(ctx, onesource.Asking{Do: onesource.DoBeside, Server: refusing.URL}, func(context.Context) error {
		refuses.Store(true)
		return broken
	})
	if !errors.Is(err, broken) {
		t.Errorf("the end of the migration is lost: %v", err)
	}
	if answer.Waits == nil || strings.Contains(out.String(), "planted") {
		t.Errorf("the waits %+v, the log %s", answer.Waits, out.String())
	}
}

func TestNoMigrationBeginsBeforeTheAttendantWrites(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
	defer stop()
	mustExec(t, conn, `alter schema public rename to aside; create schema public; create table projects (key text, visibility text); create table issues (project_key text)`)
	distant, _ := attended(t, &onesource.Station{Database: conn.Config().Copy()}, io.Discard)
	began := false
	_, err := distant.Ask(ctx, onesource.Asking{Do: onesource.DoBeside, Server: "http://127.0.0.1:1"}, func(context.Context) error { began = true; return nil })
	if err == nil || !strings.Contains(err.Error(), "no public project") || began {
		t.Errorf("a clone on which nobody can write: %v, and the migration began: %v", err, began)
	}
}

func TestTheAttendantSaysWhatACloneHeldAndWhatChanged(t *testing.T) {
	t.Parallel()
	s, station, client, _ := besideAMigration(t)
	distant, _ := attended(t, station, io.Discard)
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
	defer stop()
	held, err := distant.Ask(ctx, onesource.Asking{Do: onesource.DoHeld, Server: client.Base}, nil)
	if err != nil || held.Held == nil || len(held.Held.Rows) != 2 || held.Held.Queues["search_items_queue"] != 1 {
		t.Fatalf("the clone held %+v, %v", held.Held, err)
	}
	s.mu.Lock()
	s.rows["/rows/two"] = 4
	s.mu.Unlock()
	changed, err := distant.Ask(ctx, onesource.Asking{Do: onesource.DoChanged, Server: client.Base, Held: held.Held}, nil)
	if want := []onesource.ItemOf{{Subject: "two", Item: "#1 PROBEA-1"}}; err != nil || !slices.Equal(changed.Changed, want) {
		t.Errorf("changed are %+v, %v; want %+v", changed.Changed, err, want)
	}
	if _, err := distant.Ask(ctx, onesource.Asking{Do: onesource.DoChanged, Server: client.Base}, nil); err == nil {
		t.Error("nobody said what the clone held, and that is no error")
	}
}

func TestTheAttendantSignsPeopleInAtTheClusterAndNamesThemToItsOwnServers(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		settings []string
		names    bool
	}{
		"its own servers take a header":      {[]string{"DISPATCH_IDENTITY=header:X-Dispatch-User"}, true},
		"its own servers sign people in too": {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, station, client, _ := besideAMigration(t)
			issuer := httptest.NewTLSServer(http.NotFoundHandler())
			t.Cleanup(issuer.Close)
			root := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: issuer.Certificate().Raw})
			var err error
			if station.People, err = signin.Through(issuer.URL, root); err != nil {
				t.Fatal(err)
			}
			station.Settings = c.settings
			signsIn := func() int { return s.times(func(one string) bool { return strings.Contains(one, " /auth/") }) }
			_, err = station.ToOwn(client.Base).Do(t.Context(), onesource.Call{Method: http.MethodGet, Path: "/rows/one", Person: "reader@example.invalid"})
			if named := err == nil && signsIn() == 0; named != c.names {
				t.Errorf("a server of its own was asked with a header: %v, %v; want %v", named, err, c.names)
			}
			before := signsIn()
			distant, _ := attended(t, station, io.Discard)
			ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
			defer stop()
			if _, err := distant.Ask(ctx, onesource.Asking{Do: onesource.DoHeld, Server: client.Base}, nil); err == nil || signsIn() == before {
				t.Errorf("nobody signed in at a server of the cluster: %v", err)
			}
		})
	}
}

func TestAFileBetweenThePodsIsWholeOrNotThere(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	folder := onesource.Folder(dir)
	if _, there, err := folder.Get(ctx, "1.asked"); there || err != nil {
		t.Errorf("a file that nobody wrote: %v, %v", there, err)
	}
	raw, err := json.Marshal(onesource.Asking{Do: onesource.DoAlone})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "2.asked"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := folder.Put(ctx, "2.asked", raw); err == nil {
		t.Error("a file that could not be put in its place counts as written")
	}
	if err := folder.Put(ctx, "1.asked", raw); err != nil {
		t.Fatal(err)
	}
	if got, there, err := folder.Get(ctx, "1.asked"); err != nil || !there || !bytes.Equal(got, raw) {
		t.Errorf("read %q, %v, %v", got, there, err)
	}
}
