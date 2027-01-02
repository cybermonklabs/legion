package look

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/logread"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
)

type servedLog struct {
	first, last uint64
	stored      map[uint64]int64
	lead        Leadership
	read        func(seq uint64)
	failing     error
}

func newServedLog(last uint64) *servedLog {
	l := &servedLog{first: 1, last: last, stored: make(map[uint64]int64), lead: Leadership{Server: "one", Since: ago(time.Hour)}}
	for seq := uint64(1); seq <= last; seq++ {
		l.stored[seq] = ago(time.Hour - time.Duration(seq)*time.Second)
	}
	return l
}

func (l *servedLog) Info(context.Context) (logread.Info, error) {
	return logread.Info{LogID: logID, First: l.first, Last: l.last, At: now}, nil
}

func (l *servedLog) Get(_ context.Context, seq uint64) (route.Message, error) {
	if l.read != nil {
		l.read(seq)
	}
	at, ok := l.stored[seq]
	switch {
	case l.failing != nil:
		return route.Message{}, l.failing
	case !ok:
		return route.Message{}, nats.ErrMsgNotFound
	}
	return route.Message{Seq: seq, StoredAt: at}, nil
}

func (l *servedLog) Leader(context.Context) (Leadership, error) { return l.lead, nil }

func (l *servedLog) known(seqs ...uint64) []Known {
	var known []Known
	for _, seq := range seqs {
		known = append(known, Known{LogID: logID, Seq: seq, StoredAt: l.stored[seq]})
	}
	return known
}

func (l *servedLog) log() *Log { return NewLog(l, l, Config{SignPause: time.Nanosecond}) }

func TestCompareFindsTheOldestLostNumber(t *testing.T) {
	for _, c := range []struct {
		name string
		lose func(*servedLog, []Known) []Known
		want uint64
	}{
		{"whole", func(_ *servedLog, known []Known) []Known { return known }, 0},
		{"lower-number-lost-beside-a-right-higher-one", func(l *servedLog, known []Known) []Known {
			l.stored[5] += 1e6
			return known
		}, 5},
		{"two-lost", func(l *servedLog, known []Known) []Known {
			l.stored[5] += 1e6
			l.stored[3] += 1e6
			return known
		}, 3},
		{"one-number-with-two-times", func(_ *servedLog, known []Known) []Known {
			return append(known, Known{LogID: logID, Seq: 9, StoredAt: known[0].StoredAt})
		}, 9},
		{"number-without-a-time-above-the-last", func(_ *servedLog, known []Known) []Known { return append(known, Known{LogID: logID, Seq: 11}) }, 11},
		{"number-without-a-time-below-the-last", func(_ *servedLog, known []Known) []Known { return append(known, Known{LogID: logID, Seq: 4}) }, 0},
		{"ended-by-age", func(l *servedLog, known []Known) []Known {
			l.first = 3
			delete(l.stored, 2)
			return append(known, Known{LogID: logID, Seq: 2, StoredAt: ago(71 * time.Hour)})
		}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			log := newServedLog(10)
			known := c.lose(log, log.known(3, 5, 9))
			got, err := log.log().Compare(t.Context(), func(Lead) []Known { return known })
			if err != nil || got.Known.Seq != c.want || (got.Verdict == Sign) != (c.want != 0) {
				t.Fatalf("%s: the comparison shows %q at %d, want a sign at %d, 0 for none (%v)", c.name, got.Verdict, got.Known.Seq, c.want, err)
			}
		})
	}
}

func TestTheSignOfALostListEntryNamesItsWriteID(t *testing.T) {
	log := newServedLog(10)
	place := log.known(5)[0]
	entry := place
	entry.Write = "00000000000000000000000000000001"
	log.stored[5] += 1e6
	for _, known := range [][]Known{{place, entry}, {entry, place}} {
		found, err := log.log().Compare(t.Context(), func(Lead) []Known { return known })
		if err != nil || found.Verdict != Sign || found.Known != entry {
			t.Errorf("a place and a list entry at one lost number give %+v (%v), want the sign of the entry", found, err)
		}
	}
}

func TestCompareStartsAgainUnderAnotherLead(t *testing.T) {
	log := newServedLog(10)
	known, next := log.known(3, 5), Leadership{Server: "two", Since: ago(30 * time.Second)}
	var asked []Lead
	var once bool
	log.read = func(seq uint64) {
		if seq == 5 && !once {
			once, log.lead = true, next
		}
	}
	got, err := log.log().Compare(t.Context(), func(lead Lead) []Known {
		asked = append(asked, lead)
		if len(asked) == 2 {
			log.stored[3] += 1e6
		}
		return known
	})
	if want := []Lead{{Leadership: Leadership{Server: "one", Since: ago(time.Hour)}}, {Leadership: next, Young: true}}; !slices.Equal(asked, want) {
		t.Fatalf("the numbers were asked for under %+v, want %+v (%v)", asked, want, err)
	}
	if err != nil || got.Verdict != Sign || got.Known.Seq != 3 || got.Lead != asked[1] {
		t.Fatalf("the comparison shows %q at %d under %+v, want a sign at 3 under the new lead (%v)", got.Verdict, got.Known.Seq, got.Lead, err)
	}
}

func TestALeadIsYoungForItsFirstMinute(t *testing.T) {
	for _, c := range []struct {
		since int64
		want  bool
	}{{ago(0), true}, {ago(time.Minute - time.Millisecond), true}, {ago(time.Minute), false}, {0, false}} {
		log := newServedLog(1)
		log.lead.Since = c.since
		if got, err := log.log().Compare(t.Context(), func(Lead) []Known { return nil }); err != nil || got.Lead.Young != c.want {
			t.Errorf("a lead since %d is young: %t, want %t (%v)", c.since, got.Lead.Young, c.want, err)
		}
	}
}

func TestCompareGivesNoVerdictWithoutAnAnswer(t *testing.T) {
	log := newServedLog(10)
	log.failing = errors.New("no answer")
	if got, err := log.log().Compare(t.Context(), func(Lead) []Known { return log.known(3) }); !errors.Is(err, log.failing) || got != (Compared{}) {
		t.Fatalf("a comparison without an answer shows %+v (%v), want the error alone", got, err)
	}
}

func TestLimitComparesTheMessageAtTheLastProvenNumber(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*servedLog)
		want   uint64
		shows  Verdict
	}{
		{"same-message", func(*servedLog) {}, 6, NoLoss},
		{"another-message", func(l *servedLog) { l.stored[6] += int64(time.Second) }, 6, Sign},
		{"log-ends-below", func(l *servedLog) { l.last = 5 }, 0, Sign},
		{"log-begins-above", func(l *servedLog) { l.first = 7; delete(l.stored, 6) }, 0, Sign},
	} {
		t.Run(c.name, func(t *testing.T) {
			log := newServedLog(10)
			at := time.UnixMilli(log.stored[6] / 1e6)
			c.change(log)
			known, shows, err := log.log().Limit(t.Context(), 6, at)
			if err != nil || shows != c.shows || shows == NoLoss && known != log.known(c.want)[0] {
				t.Fatalf("%s: the last proven number shows %q with %+v, want %q with number %d (%v)", c.name, shows, known, c.shows, c.want, err)
			}
		})
	}

	log := newServedLog(10)
	at := time.UnixMilli(log.stored[4] / 1e6)
	delete(log.stored, 6)
	delete(log.stored, 5)
	if known, shows, err := log.log().Limit(t.Context(), 6, at); err != nil || shows != NoLoss || known.Seq != 4 {
		t.Fatalf("the last proven number, at which nothing stood, shows %q with number %d, want %q with 4, the next lower one (%v)", shows, known.Seq, NoLoss, err)
	}
}
