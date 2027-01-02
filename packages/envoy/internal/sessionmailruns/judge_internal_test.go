package sessionmailruns

import (
	"testing"
	"time"
)

func TestACallWhoseTriesWereSetBackMayGoAfterTheFirstPause(t *testing.T) {
	now := time.Now()
	p := pacing{tries: 1, before: 3}
	p.fails(now)
	if want := now.Add(ownPauses[0]); !p.from.Equal(want) {
		t.Errorf("the next try may go after %s, want %s", p.from.Sub(now), ownPauses[0])
	}
}
