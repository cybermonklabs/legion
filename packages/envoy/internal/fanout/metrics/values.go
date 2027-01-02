// Package metrics serves what fan-out's slices owe, why one stands still and what they have stored. See
// README.md for each series and for who calls what.
package metrics

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/slice"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	sampleEvery = 15 * time.Second
	answerLimit = 5 * time.Second
)

var causes = []string{native.FanoutStopSignNote, native.FanoutStopLossLook, native.FanoutStopHubRefused, native.FanoutStopSettings}

const (
	formRefused      = "form_refused"
	olderRow         = "older_row"
	placeLost        = "place_lost"
	damagedCopy      = "damaged_copy"
	copyNotFound     = "copy_not_found"
	copyImpossible   = "copy_impossible"
	noBorder         = "no_border"
	searchUnanswered = "search_unanswered"
)

var faults = []string{formRefused, olderRow, placeLost, damagedCopy, copyNotFound, copyImpossible, noBorder, searchUnanswered}

var forgedReasons = []string{
	copyrules.LaneRefusedHeaderBlock, copyrules.LaneRefusedDirectGet, copyrules.LaneRefusedMessageID,
	copyrules.ForgedTopic, native.ForgedSourceReason, route.ForgedPrivateName,
}

// Log is the log as its leader answers; *look.StreamLeader is one.
type Log interface {
	Info(ctx context.Context) (logread.Info, error)
	Get(ctx context.Context, seq uint64) (route.Message, error)
}

// Runner is a running slice; *slice.Runner is one.
type Runner interface {
	Owing(ctx context.Context) (slice.Owing, error)
	Counts() slice.Counts
}

type ages struct{ lag, late time.Duration }

// Values holds the series of the slices that this process owns.
type Values struct {
	clock   clock.Clock
	stopped *metrics.FixedGauge

	stored, again, refused, ended, faults, forged, setAside *metrics.FixedCounter

	mu   sync.Mutex
	ages map[int]ages
}

// New registers the series. Those of the two ages appear with a slice's first sample, and all others stand at
// zero from here on, since a counter that is first seen at one shows no rise.
func New(registry *metrics.Registry, c clock.Clock) *Values {
	partition := metrics.Label{Name: "partition"}
	for number := range native.FanoutSlices {
		partition.Values = append(partition.Values, strconv.Itoa(number))
	}
	v := &Values{
		clock: c, ages: make(map[int]ages),
		stopped: registry.NewFixedGauge("envoy_fanout_partition_stopped", "1 while the slice stands still for the cause.",
			partition, metrics.Label{Name: "cause", Values: causes}),
		stored: registry.NewFixedCounter("envoy_fanout_partition_copies_stored_total", "Copies that the slice stored in mailboxes.", partition),
		again: registry.NewFixedCounter("envoy_fanout_partition_copies_stored_again_total",
			"Copies that came due again while the mailbox already held the message or a later one.", partition),
		refused: registry.NewFixedCounter("envoy_fanout_partition_copies_refused_total", "Copies that the mailboxes refused, each try.", partition),
		ended: registry.NewFixedCounter("envoy_fanout_partition_mail_ended_total",
			"Log messages that ended by their age before they were read, once for the slice or for each session behind.", partition),
		faults: registry.NewFixedCounter("envoy_fanout_partition_faults_total",
			"Things that the slice met and that never happen in good order, by what it met.", partition, metrics.Label{Name: "fault", Values: faults}),
		forged: registry.NewFixedCounter("envoy_fanout_forged_messages_total",
			"Log messages that no session gets because they count as forged, each at one slice, by reason.", partition, metrics.Label{Name: "reason", Values: forgedReasons}),
		setAside: registry.NewFixedCounter("envoy_fanout_partition_sessions_set_aside_total",
			"Sessions that the slice set aside to go on for all others, each time again, by what made it do so.",
			partition, metrics.Label{Name: "cause", Values: slice.SetAsideCauses}),
	}
	registry.NewGaugeSetFunc("envoy_fanout_partition_late_seconds",
		"Age of the oldest log message of which a required copy is missing, 0 for none. A slice that cannot know it has no series.",
		func() []metrics.GaugeSample { return v.series(func(a ages) time.Duration { return a.late }) })
	registry.NewGaugeSetFunc("envoy_fanout_partition_lag_seconds",
		"Age of the oldest log message that the slice still owes to a session, 0 for none. A slice that cannot know it has no series.",
		func() []metrics.GaugeSample { return v.series(func(a ages) time.Duration { return a.lag }) })
	return v
}

func (v *Values) series(of func(ages) time.Duration) []metrics.GaugeSample {
	v.mu.Lock()
	defer v.mu.Unlock()
	var series []metrics.GaugeSample
	for number, a := range v.ages {
		series = append(series, metrics.GaugeSample{Labels: [][2]string{{"partition", strconv.Itoa(number)}}, FloatValue: of(a).Seconds()})
	}
	return series
}

// Slice is one slice under one claim of this process.
type Slice struct {
	v         *Values
	number    int
	partition string
	log       Log

	mu       sync.Mutex
	owing    slice.Owing
	run      Runner
	passLate func() int64
	stands   string
	counted  slice.Counts

	caughtUp int64
}

// Slice begins the values of a slice that this process has claimed. Nothing is served before Watch.
func (v *Values) Slice(number int, log Log) *Slice {
	return &Slice{v: v, number: number, partition: strconv.Itoa(number), log: log}
}

// Waits is for slice.Takeover: until Runs, the values go by what the takeover knows.
func (s *Slice) Waits(owing slice.Owing) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.owing = owing
	s.showCause()
}

// Finds is for slice.Takeover: it counts a fault that no Runner counts.
func (s *Slice) Finds(fault slice.Fault) {
	switch fault {
	case slice.FormRefused:
		s.v.faults.Inc(s.partition, formRefused)
	case slice.PlaceLost:
		s.v.faults.Inc(s.partition, placeLost)
	}
}

// Runs says that run has the slice from now on, and with a nil run that the last one has ended and a takeover
// begins. passLate is Late of its old-log pass's Values: only the pass knows of a session that had waited for
// another reason and now waits for rights that cannot be read.
func (s *Slice) Runs(run Runner, passLate func() int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count()
	s.run, s.passLate, s.counted = run, passLate, slice.Counts{}
}

// Stand says for which cause the slice's process makes it stand still, "" once it goes on. A runner that gives
// no answer meanwhile owes what it owed at its last one.
func (s *Slice) Stand(cause string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stands = cause
	s.showCause()
}

func (s *Slice) cause() string { return cmp.Or(s.stands, s.owing.Stopped) }

func (s *Slice) showCause() {
	for _, cause := range causes {
		stands := 0.0
		if cause == s.cause() {
			stands = 1
		}
		s.v.stopped.Set(stands, s.partition, cause)
	}
}

func (s *Slice) count() {
	if s.run == nil {
		return
	}
	now, before := s.run.Counts(), s.counted
	s.v.stored.Add(now.Copies-before.Copies, s.partition)
	s.v.again.Add(now.Covered-before.Covered, s.partition)
	s.v.refused.Add(now.Refused-before.Refused, s.partition)
	s.v.ended.Add(now.Ended-before.Ended, s.partition)
	s.v.faults.Add(now.FormsRefused-before.FormsRefused, s.partition, formRefused)
	s.v.faults.Add(now.OlderRows-before.OlderRows+now.PassedNewer-before.PassedNewer, s.partition, olderRow)
	s.v.faults.Add(now.MissingCopies-before.MissingCopies, s.partition, damagedCopy)
	s.v.faults.Add(now.CopiesMissing-before.CopiesMissing, s.partition, copyNotFound)
	s.v.faults.Add(now.CopiesImpossible-before.CopiesImpossible, s.partition, copyImpossible)
	s.v.faults.Add(now.NoBorder-before.NoBorder, s.partition, noBorder)
	s.v.faults.Add(now.SearchesUnanswered-before.SearchesUnanswered, s.partition, searchUnanswered)
	for reason, forged := range now.Forged {
		s.v.forged.Add(forged-before.Forged[reason], s.partition, reason)
	}
	for cause, sessions := range now.SetAside {
		s.v.setAside.Add(sessions-before.SetAside[cause], s.partition, cause)
	}
	s.counted = now
}

// Watch takes a sample at once and every 15 seconds, and ends the slice's ages and its cause with ctx, the
// claim. One Watch runs for a slice at a time.
func (s *Slice) Watch(ctx context.Context) {
	defer s.end()
	for {
		next := s.v.clock.NewTimer(sampleEvery)
		if err := s.sample(ctx); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "fanout: how late a slice is cannot be known now", "slice", s.number, "error", err)
		}
		select {
		case <-next.C():
		case <-ctx.Done():
			next.Stop()
			return
		}
	}
}

func (s *Slice) end() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count()
	s.owing.Stopped, s.stands = "", ""
	s.showCause()
	s.v.show(s.number, ages{}, false)
}

func (v *Values) show(number int, a ages, known bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if known {
		v.ages[number] = a
	} else {
		delete(v.ages, number)
	}
}

func (s *Slice) sample(ctx context.Context) error {
	ctx, cancel := s.v.clock.WithTimeout(ctx, sampleEvery)
	defer cancel()
	a, err := s.judge(ctx)
	s.v.show(s.number, a, err == nil)
	return err
}

func (s *Slice) judge(ctx context.Context) (ages, error) {
	log, logErr := s.log.Info(ctx)
	owing, err := s.owes(ctx)
	if err = errors.Join(logErr, err); err != nil {
		return ages{}, err
	}
	if id, ok := look.ParseIdentity(owing.LogID); !ok || id.Stream != log.LogID {
		return ages{}, fmt.Errorf("metrics: the slice knows its place in log %q, and the log is %q", owing.LogID, log.LogID)
	}
	unread, err := s.unreadFor(ctx, log, owing)
	if err != nil {
		return ages{}, err
	}
	if unread == 0 && owing.Partial {
		return ages{}, errors.New("metrics: the slice's marks are not read yet")
	}
	owed, err := s.ageOf(ctx, log, owing.Owed)
	if err != nil {
		return ages{}, err
	}
	late, err := s.ageOf(ctx, log, owing.Late)
	if err != nil {
		return ages{}, err
	}
	late = max(late, unread, s.pass(log))
	return ages{lag: max(owed, late), late: late}, nil
}

func (s *Slice) owes(ctx context.Context) (slice.Owing, error) {
	s.mu.Lock()
	run := s.run
	s.mu.Unlock()
	var owing slice.Owing
	var err error
	if run != nil {
		ctx, cancel := s.v.clock.WithTimeout(ctx, answerLimit)
		defer cancel()
		owing, err = run.Owing(ctx)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count()
	switch {
	case run == nil:
	case err == nil:
		s.owing = owing
	case s.stands == "":
		return slice.Owing{}, fmt.Errorf("metrics: the slice gives no answer: %w", err)
	}
	s.showCause()
	owing = s.owing
	owing.Stopped = s.cause()
	return owing, nil
}

func (s *Slice) pass(log logread.Info) time.Duration {
	s.mu.Lock()
	passLate := s.passLate
	s.mu.Unlock()
	if passLate == nil {
		return 0
	}
	if since := passLate(); since != 0 {
		return ageAt(log, since)
	}
	return 0
}

func (s *Slice) unreadFor(ctx context.Context, log logread.Info, owing slice.Owing) (time.Duration, error) {
	isUnread := log.Last > owing.Read.Seq
	if !isUnread && owing.Stopped != "" && log.Last > 0 {
		last, err := s.log.Get(ctx, log.Last)
		if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
			return 0, err
		}
		isUnread = err == nil && last.StoredAt > owing.Read.StoredAt
	}
	if !isUnread {
		s.caughtUp = log.At.UnixNano()
		return 0, nil
	}
	since := owing.Read.StoredAt
	if owing.Begins || since == 0 {
		var err error
		if since, err = s.storedAtOrFirst(ctx, log, owing.Read.Seq+1); err != nil {
			return 0, err
		}
	}
	return ageAt(log, max(since, s.caughtUp)), nil
}

func ageAt(log logread.Info, since int64) time.Duration {
	return max(0, log.At.Sub(time.Unix(0, since)))
}

func (s *Slice) ageOf(ctx context.Context, log logread.Info, m look.Known) (time.Duration, error) {
	switch {
	case m.Seq == 0, m.StoredAt == 0 && m.Seq > log.Last:
		return 0, nil
	case m.StoredAt == 0:
		at, err := s.storedAtOrFirst(ctx, log, m.Seq)
		if err != nil {
			return 0, err
		}
		m.StoredAt = at
	}
	return ageAt(log, m.StoredAt), nil
}

func (s *Slice) storedAtOrFirst(ctx context.Context, log logread.Info, seq uint64) (int64, error) {
	m, err := s.log.Get(ctx, seq)
	if errors.Is(err, nats.ErrMsgNotFound) {
		m, err = s.log.Get(ctx, log.First)
	}
	return m.StoredAt, err
}
