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
