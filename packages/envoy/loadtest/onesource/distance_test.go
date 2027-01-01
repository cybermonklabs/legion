package onesource_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

func attended(t *testing.T, station *onesource.Station, out io.Writer) (*onesource.Distant, string) {
	t.Helper()
	dir := t.TempDir()
	ctx, stop := context.WithCancel(context.Background())
	station.Log, station.Now = onesource.NewLog(io.Discard, time.Now), time.Now
	attendant := &onesource.Attendant{Station: station, Files: onesource.Folder(dir), Writing: time.Millisecond, Ready: time.Second}
	ended := make(chan error, 1)
	go func() { ended <- attendant.Attend(ctx) }()
	t.Cleanup(func() {
		stop()
		if err := <-ended; !errors.Is(err, context.Canceled) {
			t.Errorf("the attendant ends with %v", err)
		}
	})
	return &onesource.Distant{Files: onesource.Folder(dir), Out: out}, dir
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

func TestTheAttendantWritesForAsLongAsTheMigrationTakes(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithTimeout(context.Background(), 40*time.Second)
	defer stop()
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"code": "DATABASE_BUSY", "message": "a-planted-word"}`)
	}))
	defer refusing.Close()
	conn := connected(t)
	mustExec(t, conn, `insert into people (email, name) values ('somebody@example.invalid', 'somebody')`)
	var out bytes.Buffer
	distant, _ := attended(t, &onesource.Station{Database: conn.Config().Copy()}, &out)
	broken := onesource.Refuse("the migration broke")
	answer, err := distant.Ask(ctx, onesource.Asking{Do: onesource.DoBeside, Server: refusing.URL}, func(context.Context) error { return broken })
	if !errors.Is(err, broken) {
		t.Errorf("the end of the migration is lost: %v", err)
	}
	if answer.Waits == nil || strings.Contains(out.String(), "planted") {
		t.Errorf("the waits %+v, the log %s", answer.Waits, out.String())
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
