package marksobject_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"google.golang.org/api/option"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/marksobject"
)

// objectServer is an httptest stand-in for Cloud Storage's JSON API that answers each attributes
// read of gs://marks/on with status, and counts the reads.
type objectServer struct {
	server *httptest.Server
	mu     sync.Mutex
	status int
	reads  int
}

func newObjectServer(t *testing.T, status int) *objectServer {
	t.Helper()
	s := &objectServer{status: status}
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/storage/v1/b/marks/o/on" {
			http.Error(w, "unexpected request "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		s.reads++
		status := s.status
		s.mu.Unlock()
		if status != http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":{"code":` + strconv.Itoa(status) + `,"message":"` + http.StatusText(status) + `"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"kind":"storage#object","bucket":"marks","name":"on","generation":"1"}`))
	}))
	t.Cleanup(s.server.Close)
	return s
}

func (s *objectServer) set(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = status
}

func (s *objectServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

// reader is the Reader of setting against s, paced on clk with a re-wake interval of rewake.
func (s *objectServer) reader(t *testing.T, setting string, clk *clocktest.Fake, rewake time.Duration) *marksobject.Reader {
	t.Helper()
	r, err := marksobject.New(setting, option.WithEndpoint(s.server.URL+"/storage/v1/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatalf("marksobject.New(%q): %v", setting, err)
	}
	t.Cleanup(func() { _ = r.Close() })
	r.Pace(clk, rewake)
	return r
}

func TestTheMarksOnObjectReadRule(t *testing.T) {
	t.Parallel()
	const setting, rewake = "gs://marks/on", 3 * time.Hour
	start := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	read := func(t *testing.T, r *marksobject.Reader) (marksobject.State, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return r.Read(ctx)
	}

	t.Run("found", func(t *testing.T) {
		t.Parallel()
		s := newObjectServer(t, http.StatusOK)
		r := s.reader(t, setting, clocktest.New(start), rewake)
		if state, err := read(t, r); state != marksobject.Present || err != nil {
			t.Fatalf("the object found reads %v, %v; want present", state, err)
		}
		if v, ok := r.Series(); v != 1 || !ok {
			t.Fatalf("envoy_fanout_marks_on_object reads %v (series %t) for a found object, want 1", v, ok)
		}
	})

	t.Run("404", func(t *testing.T) {
		t.Parallel()
		s := newObjectServer(t, http.StatusNotFound)
		r := s.reader(t, setting, clocktest.New(start), rewake)
		if state, err := read(t, r); state != marksobject.Absent || err != nil {
			t.Fatalf("a 404 reads %v, %v; want absent", state, err)
		}
		if v, ok := r.Series(); v != 0 || !ok {
			t.Fatalf("envoy_fanout_marks_on_object reads %v (series %t) for an absent object, want 0", v, ok)
		}
	})

	t.Run("403 is an error", func(t *testing.T) {
		t.Parallel()
		s := newObjectServer(t, http.StatusForbidden)
		r := s.reader(t, setting, clocktest.New(start), rewake)
		state, err := read(t, r)
		if err == nil || state == marksobject.Present || state == marksobject.Absent {
			t.Fatalf("a 403 reads %v, %v; want an error, neither present nor absent", state, err)
		}
		if v, ok := r.Series(); ok {
			t.Fatalf("envoy_fanout_marks_on_object reads %v after a failed read, want no series", v)
		}
		s.set(http.StatusOK)
		if state, err := read(t, r); state != marksobject.Present || err != nil {
			t.Fatalf("the read after a failed one, at once, reads %v, %v; want the object read again and found", state, err)
		}
	})

	t.Run("none", func(t *testing.T) {
		t.Parallel()
		s := newObjectServer(t, http.StatusOK)
		r := s.reader(t, marksobject.SettingNone, clocktest.New(start), rewake)
		if state, err := read(t, r); state != marksobject.None || err != nil {
			t.Fatalf("the setting none reads %v, %v; want none, never a failed read", state, err)
		}
		if v, ok := r.Series(); v != 0 || !ok {
			t.Fatalf("envoy_fanout_marks_on_object reads %v (series %t) under none, want 0", v, ok)
		}
		if n := s.count(); n != 0 {
			t.Fatalf("the setting none read Cloud Storage %d times, want none", n)
		}
	})

	t.Run("empty or malformed is a failed read", func(t *testing.T) {
		t.Parallel()
		s := newObjectServer(t, http.StatusOK)
		for _, value := range []string{"", "gs://marks", "s3://marks/on", "gs:///on"} {
			r := s.reader(t, value, clocktest.New(start), rewake)
			state, err := read(t, r)
			if err == nil {
				t.Fatalf("the setting %q reads %v; want a failed read", value, state)
			}
			if value == "" && !errors.Is(err, marksobject.ErrNoSetting) {
				t.Fatalf("an empty setting reads %v; want ErrNoSetting", err)
			}
			if _, ok := r.Series(); ok {
				t.Fatalf("envoy_fanout_marks_on_object has a series under the setting %q, want none", value)
			}
		}
		if n := s.count(); n != 0 {
			t.Fatalf("a setting that does not parse read Cloud Storage %d times, want none", n)
		}
	})

	t.Run("intervals", func(t *testing.T) {
		t.Parallel()
		s := newObjectServer(t, http.StatusNotFound)
		clk := clocktest.New(start)
		r := s.reader(t, setting, clk, rewake)
		if state, _ := read(t, r); state != marksobject.Absent {
			t.Fatalf("the first read is %v, want absent", state)
		}
		s.set(http.StatusOK)
		clk.Advance(marksobject.AbsentEvery - time.Second)
		if state, _ := read(t, r); state != marksobject.Absent || s.count() != 1 {
			t.Fatalf("within a minute of the absent read: %v after %d reads, want absent from the one read", state, s.count())
		}
		clk.Advance(time.Second)
		if state, _ := read(t, r); state != marksobject.Present || s.count() != 2 {
			t.Fatalf("a minute after the absent read: %v after %d reads, want the object read again and found", state, s.count())
		}
		s.set(http.StatusNotFound)
		clk.Advance(rewake - time.Second)
		if state, _ := read(t, r); state != marksobject.Present || s.count() != 2 {
			t.Fatalf("within the re-wake interval of the found read: %v after %d reads, want present from the last read", state, s.count())
		}
		clk.Advance(time.Second)
		if state, _ := read(t, r); state != marksobject.Absent || s.count() != 3 {
			t.Fatalf("a re-wake interval after the found read: %v after %d reads, want the object read again and found absent", state, s.count())
		}
	})
}

// A read the storage answers 503, which the client retries until its context ends, holds nothing
// Series waits on: while that read retries, Series answers within a second, no series, as for a
// failed read; and the read ends with its context.
func TestTheSeriesAnswersWhileAReadRetries(t *testing.T) {
	t.Parallel()
	s := newObjectServer(t, http.StatusServiceUnavailable)
	r := s.reader(t, "gs://marks/on", clocktest.New(time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)), time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	read := make(chan error, 1)
	go func() {
		_, err := r.Read(ctx)
		read <- err
	}()
	for deadline := time.Now().Add(10 * time.Second); s.count() == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the read reached no storage within 10 s")
		}
	}
	answered := make(chan bool, 1)
	go func() {
		_, ok := r.Series()
		answered <- ok
	}()
	select {
	case ok := <-answered:
		if ok {
			t.Errorf("while the first read retries Series answers a series, want none")
		}
	case <-time.After(time.Second):
		t.Errorf("Series did not answer within a second while a read retries a 503")
	}
	cancel()
	select {
	case err := <-read:
		if err == nil {
			t.Errorf("the read ended by its context answered no error")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the retrying read did not end within 10 s of its context")
	}
}

// A read under a context with no deadline ends with an error within ReadTimeout, both where the
// storage answers 503, which the client retries, and where it never answers; the next read reads the
// storage again.
func TestAReadEndsWithinReadTimeout(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name  string
		serve func(t *testing.T) (url string, reads func() int)
	}{
		{"a 503 retried", func(t *testing.T) (string, func() int) {
			s := newObjectServer(t, http.StatusServiceUnavailable)
			return s.server.URL, s.count
		}},
		{"no answer", func(t *testing.T) (string, func() int) {
			var mu sync.Mutex
			reads := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				reads++
				mu.Unlock()
				<-r.Context().Done()
			}))
			t.Cleanup(server.Close)
			return server.URL, func() int {
				mu.Lock()
				defer mu.Unlock()
				return reads
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url, reads := row.serve(t)
			r, err := marksobject.New("gs://marks/on", option.WithEndpoint(url+"/storage/v1/"), option.WithoutAuthentication())
			if err != nil {
				t.Fatalf("marksobject.New: %v", err)
			}
			t.Cleanup(func() { _ = r.Close() })
			r.Pace(clocktest.New(start), time.Hour)
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			type result struct {
				state marksobject.State
				err   error
			}
			for i := 1; i <= 2; i++ {
				done := make(chan result, 1)
				go func() {
					state, err := r.Read(ctx)
					done <- result{state, err}
				}()
				var got result
				select {
				case got = <-done:
				case <-time.After(marksobject.ReadTimeout + 2*time.Second):
					t.Fatalf("read %d, under a context with no deadline, still runs %s on, want it cut at ReadTimeout %s", i, marksobject.ReadTimeout+2*time.Second, marksobject.ReadTimeout)
				}
				if got.err == nil || got.state == marksobject.Present || got.state == marksobject.Absent {
					t.Errorf("read %d reads %v, %v; want an error, neither present nor absent", i, got.state, got.err)
				}
				if n := reads(); n < i {
					t.Errorf("after read %d the storage was read %d times, want each read to reach it", i, n)
				}
			}
			if v, ok := r.Series(); ok {
				t.Errorf("envoy_fanout_marks_on_object reads %v after reads cut at ReadTimeout, want no series", v)
			}
		})
	}
}
