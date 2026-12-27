package reusesetup_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/reusesetup"
)

type recorder struct {
	spans  []string
	claims [][]reusesetup.Claim
	errs   []error
}

func (r *recorder) Enter(name string) func([]reusesetup.Claim, error) {
	r.spans = append(r.spans, name)
	at := len(r.claims)
	r.claims = append(r.claims, nil)
	r.errs = append(r.errs, nil)
	return func(claims []reusesetup.Claim, err error) {
		r.claims[at] = claims
		r.errs[at] = err
	}
}

func use(t *testing.T, r reusesetup.Recorder) {
	t.Helper()
	reusesetup.Use(r)
	t.Cleanup(func() { reusesetup.Use(nil) })
}

func TestASharedSetUpHandsItsClaimsToTheRecorder(t *testing.T) {
	r := &recorder{}
	use(t, r)
	err := reusesetup.Shared("testdb.TakeSlots", func(s *reusesetup.Setup) error {
		s.Lock("testdb.(take).keep", "/tmp/slots/3")
		s.Service("testdb.serverSlots", "postgres", "127.0.0.1:5432")
		s.Directory("testdb.shareSlotDir", "/tmp/slots")
		s.Program("testdb.build", "git")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.spans, []string{"testdb.TakeSlots"}) {
		t.Fatalf("the recorder saw the spans %v", r.spans)
	}
	want := []reusesetup.Claim{
		{Declaration: "testdb.(take).keep", Kind: reusesetup.KindLock, What: "/tmp/slots/3"},
		{Declaration: "testdb.serverSlots", Kind: reusesetup.KindService, What: "postgres at 127.0.0.1:5432"},
		{Declaration: "testdb.shareSlotDir", Kind: reusesetup.KindDirectory, What: "/tmp/slots"},
		{Declaration: "testdb.build", Kind: reusesetup.KindProgram, What: "git"},
	}
	if !slices.Equal(r.claims[0], want) {
		t.Errorf("the recorder was given\n%v\nand not\n%v", r.claims[0], want)
	}
}

// A set-up that fails still closes its span, and the recorder is told why: a record of a process
// whose set-up failed may not be kept, whatever the set-up claimed.
func TestAFailedSetUpClosesItsSpanWithItsError(t *testing.T) {
	r := &recorder{}
	use(t, r)
	fault := errors.New("no slot on the server")
	if err := reusesetup.Shared("testdb.TakeSlots", func(s *reusesetup.Setup) error {
		s.Lock("testdb.(take).keep", "/tmp/slots/3")
		return fault
	}); !errors.Is(err, fault) {
		t.Fatalf("Shared answered %v, want the set-up's own error", err)
	}
	if len(r.claims) != 1 || len(r.claims[0]) != 1 || !errors.Is(r.errs[0], fault) {
		t.Errorf("the recorder was given claims %v and error %v", r.claims, r.errs)
	}
}

// An ordinary build links no recorder, and a fixture must behave there as it always did.
func TestWithNoRecorderTheSetUpJustRuns(t *testing.T) {
	use(t, nil)
	ran := false
	if err := reusesetup.Shared("testnats.sharedServer", func(s *reusesetup.Setup) error {
		ran = true
		s.Lock("testnats.gate", "/tmp/gate")
		if s.Name() != "testnats.sharedServer" {
			t.Errorf("the span is named %q", s.Name())
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !ran {
		t.Error("the set-up did not run")
	}
}

func TestASpanWithNoNameIsRefused(t *testing.T) {
	r := &recorder{}
	use(t, r)
	ran := false
	if err := reusesetup.Shared("", func(*reusesetup.Setup) error { ran = true; return nil }); err == nil {
		t.Error("a span with no name was taken")
	}
	if ran || len(r.spans) != 0 {
		t.Errorf("the set-up ran (%t) or a span was opened (%v)", ran, r.spans)
	}
}

func TestTwoRecordersInOneProcessIsARefusal(t *testing.T) {
	use(t, &recorder{})
	defer func() {
		if recovered := recover(); recovered == nil {
			t.Error("a second recorder was taken")
		}
	}()
	reusesetup.Use(&recorder{})
}
