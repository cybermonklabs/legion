package notice

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestThePresencesAreKnownWhileTheReadServiceWritesThemWithoutABreak(t *testing.T) {
	record := func(stored, since, previous time.Duration) ReadService {
		return ReadService{StoredAt: after(stored), ReadServiceRecord: native.ReadServiceRecord{Since: after(since), Previous: after(previous)}}
	}
	for name, c := range map[string]struct {
		service ReadService
		want    bool
	}{
		"no record":        {ReadService{}, false},
		"stored 90 s ago":  {record(-90*time.Second, -time.Hour, -120*time.Second), true},
		"stored 91 s ago":  {record(-91*time.Second, -time.Hour, -121*time.Second), false},
		"writes for 300 s": {record(-10*time.Second, -300*time.Second, -40*time.Second), true},
		"writes for 299 s": {record(-10*time.Second, -299*time.Second, -40*time.Second), false},
		"stored 90 s after the record it rests on":     {record(-10*time.Second, -time.Hour, -100*time.Second), true},
		"stored 91 s after the record it rests on":     {record(-10*time.Second, -time.Hour, -101*time.Second), false},
		"stored before the record it rests on":         {record(-10*time.Second, -time.Hour, -9*time.Second), false},
		"rests on no record, so it counts from itself": {ReadService{StoredAt: after(-10 * time.Second)}, false},
	} {
		if got := c.service.isContinuous(start); got != c.want {
			t.Errorf("%s: the presences are known: %t, want %t", name, got, c.want)
		}
	}
}
