package look

import "testing"

func TestAnOwedPositionOfAnEarlierIdentityCountsOnlyWithinItsBoundAndResume(t *testing.T) {
	recovered := Ancestry{Now: Identity{"stream2", "loss2"}, StreamBefore: "stream1", StreamThrough: 40, LossBefore: "loss1", LossThrough: 30}
	first := Ancestry{Now: Identity{"stream2", "loss2"}}
	for _, row := range []struct {
		name              string
		a                 Ancestry
		of                string
		seq, resume, from uint64
	}{
		{"both parts changed, inside the bound", recovered, "stream1.loss1", 30, 50, 30},
		{"both parts changed, above the bound", recovered, "stream1.loss1", 31, 50, 50},
		{"the stream changed, inside the bound", recovered, "stream1.loss2", 40, 50, 40},
		{"the stream changed, above the bound", recovered, "stream1.loss2", 41, 50, 50},
		{"the loss value changed, inside the bound", recovered, "stream2.loss1", 30, 50, 30},
		{"the loss value changed, above the bound", recovered, "stream2.loss1", 31, 50, 50},
		{"inside the bound and above resume", recovered, "stream1.loss1", 28, 20, 20},
		{"inside the bound and at resume", recovered, "stream1.loss1", 20, 20, 20},
		{"the present identity, above resume", recovered, "stream2.loss2", 80, 50, 80},
		{"no loss value", recovered, "stream1", 10, 50, 1},
		{"no identity before the present one", first, "stream1.loss2", 10, 50, 1},
		{"an identity from before the one before", recovered, "stream0.loss0", 10, 50, 1},
	} {
		if from := row.a.Owed(row.of, row.seq, row.resume); from != row.from {
			t.Errorf("%s: number %d under %s is owed from %d, want %d", row.name, row.seq, row.of, from, row.from)
		}
	}
}
