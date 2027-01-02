package mergestate

import (
	"context"
	"log/slog"
	"time"
)

const (
	parkedTriggers   = "an event of the pull request, a new subscriber, an answer after failed queries on its installation, or a reader start"
	unsettledTrigger = "a new head, a push to its base, another event of the pull request, a new subscriber, or a reader start"
	topicTriggers    = "an event of its pull request, a new subscriber, an answer after failed resolutions or queries, or a reader start"
)

func (r *Reader) logPark(rec Record, now time.Time, cause error) {
	if rec.TriedAt != ms(now) {
		return
	}
	at := slog.Time("next_try", time.UnixMilli(rec.NextReadAt))
	repo := slog.String("repo", rec.Owner+"/"+rec.Repo)
	switch {
	case rec.parked():
		r.log().Warn("merge state record parked after failed reads", repo, slog.String("number", rec.Number),
			slog.Int("failures", rec.Failed), slog.String("cause", causeOf(cause)), at, slog.String("or_on", parkedTriggers))
	case rec.Unsettled == UnknownRereads+1:
		r.log().Info("merge state record waits for GitHub to settle its merge state", repo, slog.String("number", rec.Number),
			slog.Int("unknown", rec.Unsettled), at, slog.String("or_on", unsettledTrigger))
	}
}

func (r *Reader) logTopicPark(topic Record, cause error) {
	if !topic.parked() {
		return
	}
	r.log().Warn("merge state topic parked after failed resolutions", slog.String("repo", topic.Owner+"/"+topic.Repo),
		slog.String("number", topic.Number), slog.Int("failures", topic.Failed), slog.String("cause", causeOf(cause)),
		slog.Time("next_try", time.UnixMilli(topic.NextReadAt)), slog.String("or_on", topicTriggers))
}

func causeOf(err error) string {
	if err == nil {
		return "GitHub gave no answer for this pull request"
	}
	return err.Error()
}

func (r *Reader) wakeParked(ctx context.Context, b Bucket, installation int64) {
	recs, err := records(ctx, b, AllKeys, r.log())
	if err != nil {
		r.log().Warn("merge state parked records not listed after an answer", slog.String("error", err.Error()))
		return
	}
	woken := r.wakeEach(b, recs, func(rec Record) bool {
		if !rec.parked() {
			return false
		}
		in := r.known[rec.repository()]
		return rec.TopicOnly || in == 0 || in == installation
	})
	r.log().Info("merge state woke parked records after an answer", slog.Int64("installation", installation), slog.Int("woken", woken))
}

func (r *Reader) wakeTopics(b Bucket, topics []Record) int {
	woken := r.wakeEach(b, topics, Record.parked)
	r.log().Info("merge state woke parked topics after an answer", slog.Int("woken", woken))
	return woken
}

func (r *Reader) wakeWaiting(ctx context.Context) bool {
	b, err := r.Bucket()
	if err != nil {
		return false
	}
	recs, err := records(ctx, b, AllKeys, r.log())
	if err != nil {
		r.log().Warn("merge state waiting records not listed at the hold's start", slog.String("error", err.Error()))
		return false
	}
	result := "enumerated"
	if len(recs) == 0 {
		result = "UNKNOWN"
	}
	wakes, why := Record.waits, "the reader's start"
	if r.woke {
		wakes, why = newlyParked, "a new hold"
	}
	woken := r.wakeEach(b, recs, wakes)
	r.woke = true
	r.log().Info("merge state woke waiting records", slog.String("on", why), slog.Int("records", len(recs)),
		slog.Int("woken", woken), slog.String("result", result))
	return true
}

func newlyParked(rec Record) bool { return rec.Failed == FailedMost }

func (r *Reader) wakeEach(b Bucket, recs []Record, wakes func(Record) bool) (woken int) {
	for _, rec := range recs {
		if !wakes(rec) {
			continue
		}
		shortened := false
		_, _, err := update(b, rec.PullRequest, false, func(current *Record) error {
			before, stamped := current.NextReadAt, current.WokenAt
			if wakes(*current) {
				current.wake(r.now())
			}
			shortened = current.NextReadAt != before
			if !shortened && current.WokenAt == stamped {
				return ErrUnchanged
			}
			return nil
		})
		if err != nil {
			r.log().Warn("merge state record not woken", slog.String("key", Key(rec.PullRequest)), slog.String("error", err.Error()))
			continue
		}
		if shortened {
			woken++
		}
	}
	return woken
}
