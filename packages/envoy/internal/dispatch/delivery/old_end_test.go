package delivery

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
)

func TestAnOldAnswerIsToldFromARealLossByWhenAMessageWasStored(t *testing.T) {
	t.Parallel()
	answered := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	type answer struct {
		first, last uint64
		epoch       int64
		copies      int
		place       streamPlace
		read        uint64
		storedAfter time.Duration
		start       uint64
		wentBack    bool
		old         bool
	}
	at := func(start, handed uint64) streamPlace { return streamPlace{start: start, handed: handed, epoch: 7} }
	for _, row := range []struct {
		name    string
		answers []answer
	}{
		{"a message stored 4 s after the first answer can be from before it, by another server's clock", []answer{
			{first: 1, last: 10, epoch: 7, copies: 3, place: at(21, 20), old: true},
			{first: 1, last: 12, epoch: 7, copies: 3, place: at(21, 20), read: 12, storedAfter: 4 * time.Second, old: true},
			{first: 1, last: 30, epoch: 7, copies: 3, place: at(21, 20), read: 20, storedAfter: 4 * time.Second, start: 21},
		}},
		{"a message stored 10 s after it is a real loss", []answer{
			{first: 1, last: 10, epoch: 7, copies: 3, place: at(21, 20), old: true},
			{first: 3, last: 12, epoch: 7, copies: 3, place: at(21, 20), read: 12, storedAfter: 10 * time.Second, start: 3, wentBack: true},
		}},
		{"an end that passed the position after a real loss moves the start back too", []answer{
			{first: 1, last: 10, epoch: 7, copies: 3, place: at(21, 20), old: true},
			{first: 1, last: 30, epoch: 7, copies: 3, place: at(21, 20), read: 20, storedAfter: 10 * time.Second, start: 1, wentBack: true},
		}},
		{"the messages before the position stay handled where the stream never ended before it", []answer{
			{first: 1, last: 22, epoch: 7, copies: 3, place: at(21, 25), old: true},
			{first: 1, last: 30, epoch: 7, copies: 3, place: at(21, 25), read: 25, storedAfter: 10 * time.Second, start: 21, wentBack: true},
		}},
		{"one end before the position is enough to move the start back, though a later one passed it", []answer{
			{first: 1, last: 10, epoch: 7, copies: 3, place: at(21, 25), old: true},
			{first: 1, last: 22, epoch: 7, copies: 3, place: at(21, 25), read: 22, storedAfter: 4 * time.Second, old: true},
			{first: 1, last: 30, epoch: 7, copies: 3, place: at(21, 25), read: 25, storedAfter: 10 * time.Second, start: 1, wentBack: true},
		}},
		{"the messages before the position are new ones where the stream was created again", []answer{
			{first: 1, last: 22, epoch: 7, copies: 3, place: streamPlace{start: 21, handed: 25}, old: true},
			{first: 1, last: 30, epoch: 8, copies: 3, place: streamPlace{start: 21, handed: 25}, read: 25, storedAfter: 10 * time.Second, start: 1, wentBack: true},
		}},
		{"another position starts another comparison", []answer{
			{first: 1, last: 10, epoch: 7, copies: 3, place: at(21, 20), old: true},
			{first: 1, last: 30, epoch: 7, copies: 3, place: at(26, 25), start: 26},
			{first: 1, last: 30, epoch: 7, copies: 3, place: at(21, 20), start: 21},
		}},
		{"an empty stream that lost all is still behind", []answer{
			{first: 0, last: 0, epoch: 7, copies: 3, place: at(21, 20), old: true},
			{first: 0, last: 0, epoch: 7, copies: 3, place: at(21, 20), old: true},
		}},
		{"one copy decides at once", []answer{
			{first: 1, last: 10, epoch: 7, copies: 1, place: at(21, 20), start: 1, wentBack: true},
		}},
		{"an earlier creation time is an old answer, whatever its end", []answer{
			{first: 1, last: 90, epoch: 6, copies: 3, place: at(21, 20), old: true},
			{first: 1, last: 30, epoch: 7, copies: 3, place: at(21, 20), read: 20, storedAfter: -time.Hour, start: 21},
		}},
		{"an earlier creation time of a stream that goes on is a real loss", []answer{
			{first: 1, last: 90, epoch: 6, copies: 3, place: at(21, 20), old: true},
			{first: 1, last: 91, epoch: 6, copies: 3, place: at(21, 20), read: 91, storedAfter: 10 * time.Second, start: 1, wentBack: true},
		}},
		{"an earlier creation time of a stream that stores nothing more stays an old answer", []answer{
			{first: 1, last: 90, epoch: 6, copies: 3, place: at(21, 20), old: true},
			{first: 1, last: 90, epoch: 6, copies: 3, place: at(21, 20), read: 90, storedAfter: -time.Hour, old: true},
			{first: 1, last: 90, epoch: 5, copies: 3, place: at(21, 20), read: 90, storedAfter: -time.Hour, old: true},
		}},
		{"an earlier creation time is compared on while the position moves", []answer{
			{first: 1, last: 90, epoch: 6, copies: 3, place: at(21, 20), old: true},
			{first: 1, last: 95, epoch: 6, copies: 3, place: at(26, 25), read: 95, storedAfter: 10 * time.Second, start: 1, wentBack: true},
		}},
		{"an earlier creation time is settled where nothing was handed out yet", []answer{
			{first: 1, last: 90, epoch: 6, copies: 3, place: at(1, 0), old: true},
			{first: 1, last: 91, epoch: 6, copies: 3, place: at(1, 0), read: 91, storedAfter: 10 * time.Second, start: 1, wentBack: true},
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var remembered oldEnd
			for i, step := range row.answers {
				var read uint64
				start, wentBack, err := remembered.startAt(t.Context(), step.place,
					envoybustest.NotificationStreamState{FirstSeq: step.first, LastSeq: step.last, Epoch: step.epoch, Replicas: step.copies, Now: answered.Add(time.Duration(i) * time.Minute)},
					func(_ context.Context, seq uint64) (time.Time, error) {
						read = seq
						return answered.Add(step.storedAfter), nil
					})
				if start != step.start || wentBack != step.wentBack || errors.Is(err, errOldEnd) != step.old || (err != nil) != step.old || read != step.read {
					t.Fatalf("answer %d: start %d, went back %t, message read %d, error %v; want start %d, went back %t, message read %d, an old answer %t",
						i+1, start, wentBack, read, err, step.start, step.wentBack, step.read, step.old)
				}
			}
		})
	}
}
