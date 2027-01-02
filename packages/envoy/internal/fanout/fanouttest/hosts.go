package fanouttest

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// RightsWithin is how long before and after the time in which a session stood signed in with some rights its
// copies may be stored under them: fan-out learns of a change only from the list that the session stores after
// it, and a whole return may take this long.
const RightsWithin = LostAfter

// The files of a load driver's record that the judge asks for. Each but HostsMachine is a table with a line of names
// first, and each time in one is nanoseconds since 1970, or empty for one that never came. The driver writes
// HostsMachine once the others are whole.
const (
	HostsSignIns  = "sign-ins.tsv"
	HostsMessages = "messages.tsv"
	HostsReturns  = "returns.tsv"
	HostsMachine  = "machine.json"
)

// ReturnWithin is how long a session may take to have all its mail after its return, or after fan-out's last copy
// for it where that came later.
const ReturnWithin = 5 * time.Minute

// Hosts is what the record of a load driver says of the sessions that it plays: with which rights each signed
// in and when, when its host got each message, and when it began to come back. All times are by the clock of the
// driver's machine.
type Hosts struct {
	signIns map[string][]signIn
	got     map[string][]hosted
	returns map[string][]int64
}

// hosted is a message, by its number in the log, and when the session's host got it.
type hosted struct {
	seq uint64
	at  int64
}

type signIn struct {
	at     int64
	rights string
}

// ReadHosts reads the records in dirs, one for each driver of a play that shared its sessions out.
func ReadHosts(dirs []string) (*Hosts, error) {
	h := &Hosts{signIns: map[string][]signIn{}, got: map[string][]hosted{}, returns: map[string][]int64{}}
	for _, dir := range dirs {
		if _, err := os.Stat(filepath.Join(dir, HostsMachine)); err != nil {
			return nil, fmt.Errorf("the driver has not ended: %w", err)
		}
		err := readTable(filepath.Join(dir, HostsSignIns), []string{"session", "at_ns", "rights"}, func(row []string) error {
			at, err := strconv.ParseInt(row[1], 10, 64)
			h.signIns[row[0]] = append(h.signIns[row[0]], signIn{at, row[2]})
			return err
		})
		if err != nil {
			return nil, err
		}
		err = readTable(filepath.Join(dir, HostsMessages), []string{"session", "log_seq", "got_ns"}, func(row []string) error {
			if row[2] == "" {
				return nil
			}
			seq, seqErr := strconv.ParseUint(row[1], 10, 64)
			at, err := strconv.ParseInt(row[2], 10, 64)
			h.got[row[0]] = append(h.got[row[0]], hosted{seq, at})
			return errors.Join(seqErr, err)
		})
		if err != nil {
			return nil, err
		}
		err = readTable(filepath.Join(dir, HostsReturns), []string{"session", "asked_ns"}, func(row []string) error {
			at, err := strconv.ParseInt(row[1], 10, 64)
			h.returns[row[0]] = append(h.returns[row[0]], at)
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	for _, signIns := range h.signIns {
		slices.SortFunc(signIns, func(a, b signIn) int { return cmp.Compare(a.at, b.at) })
	}
	for _, got := range h.got {
		slices.SortFunc(got, func(a, b hosted) int { return cmp.Or(cmp.Compare(a.seq, b.seq), cmp.Compare(a.at, b.at)) })
	}
	for _, returns := range h.returns {
		slices.Sort(returns)
	}
	return h, nil
}

// readTable gives take the values under names of each line of the table at path, whose first line names its columns.
func readTable(path string, names []string, take func(row []string) error) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	lines, columns, places := bufio.NewReaderSize(file, 1<<20), 0, make([]int, len(names))
	for n := 1; ; n++ {
		line, err := lines.ReadString('\n')
		if errors.Is(err, io.EOF) && line == "" && n > 1 {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s ends within line %d, so its driver had not written it out: %w", path, n, err)
		}
		row := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if n == 1 {
			columns = len(row)
			for i, name := range names {
				if places[i] = slices.Index(row, name); places[i] < 0 {
					return fmt.Errorf("%s has the columns %q, and none is %s", path, row, name)
				}
			}
			continue
		}
		if len(row) != columns {
			return fmt.Errorf("line %d of %s has %d columns, want %d", n, path, len(row), columns)
		}
		values := make([]string, len(places))
		for i, place := range places {
			values[i] = row[place]
		}
		if err := take(values); err != nil {
			return fmt.Errorf("line %d of %s: %w", n, path, err)
		}
	}
}

func (h *Hosts) ownContext(c StoredCopy) (own, known bool) {
	signIns := h.signIns[c.Session]
	for i, s := range signIns {
		from, until := int64(math.MinInt64), int64(math.MaxInt64)
		if i > 0 {
			from = s.at - RightsWithin.Nanoseconds()
		}
		if i+1 < len(signIns) {
			until = signIns[i+1].at + RightsWithin.Nanoseconds()
		}
		for _, at := range []int64{c.LogTime, c.StoredAt} {
			own = own || s.rights == c.Context && from <= at && at <= until
		}
	}
	return own, len(signIns) > 0
}

// hadAt is when the session's host first got the copy's message, and 0 where it never did.
func (h *Hosts) hadAt(c StoredCopy) int64 {
	got := h.got[c.Session]
	if i, isHad := slices.BinarySearchFunc(got, c.LogSeq, func(m hosted, seq uint64) int { return cmp.Compare(m.seq, seq) }); isHad {
		return got[i].at
	}
	return 0
}

// HostsJudged are the mailboxes' copies that the load owes, those of the time before the window too. Unreached are
// those that no host got by the driver's record, and Gone those of them that miss nothing, since their session had
// ended by the day's lists, or had left and did not come back. Soonest is the shortest time from when a mailbox
// stored a copy to when its host had it. OtherClock says that it is further below zero than the clocks of the
// servers and of the program that read them can make it, so the driver's times are by yet another clock.
type HostsJudged struct {
	Copies     int64    `json:"copies"`
	Unreached  int64    `json:"unreached"`
	Gone       int64    `json:"gone"`
	Soonest    float64  `json:"soonest_seconds"`
	OtherClock bool     `json:"other_clock,omitempty"`
	Examples   []string `json:"examples,omitempty"`
}

// HostTimes are how long the window's messages took from when the log stored each to when its session's host had it,
// for the sessions that were there: signed in when the log stored the message, and by the day's lists still there
// CopyWithin later. Never are those of its Late copies that no host got, so Median, P99 and Most are without them.
// NotThere are the copies of sessions that were not there, and Behind those of sessions that still got mail from
// before their sign-in.
type HostTimes struct {
	Lateness
	Never    int64 `json:"never"`
	NotThere int64 `json:"not_there"`
	Behind   int64 `json:"behind"`
}

// Returns are how long the sessions for which mail waited took to have all of it, from their return or from when the
// mailbox stored the last of it, whichever was later. Never are those of its Late ones that did not get all, so
// Median and Most are without them. NotBack have no return in the driver's record, and are no part of Sessions. Nor are
// NotAway, which have none though their hosts got mail of the load. Early came back before the load's end.
type Returns struct {
	Sessions int64    `json:"sessions"`
	Late     int64    `json:"late"`
	Never    int64    `json:"never"`
	NotBack  int64    `json:"not_back"`
	NotAway  int64    `json:"not_away"`
	Early    int64    `json:"early"`
	Median   float64  `json:"median"`
	Most     float64  `json:"most"`
	Examples []string `json:"examples,omitempty"`
}

const hostExamples = 20

// stay is a time in which a session was there by the day's lists, in the play's time. It signed in for it at in,
// which is never where it did not, and had the mail from before that by current, at most ReturnWithin later.
type stay struct{ from, to, in, current int64 }

const never = math.MaxInt64

func (j *judge) stays() map[string][]stay {
	all := map[string][]stay{}
	take := func(l ReplayList, at int64) {
		of := all[l.Session]
		switch isThere := len(of) > 0 && of[len(of)-1].to == never; {
		case l.Kind == OwnEndKind && isThere:
			of[len(of)-1].to = at
		case l.Kind != OwnEndKind && !isThere:
			all[l.Session] = append(of, stay{from: at, to: never})
		}
	}
	for _, l := range j.w.Standing {
		take(l, math.MinInt64)
	}
	for _, r := range j.w.Records {
		if r.List != nil {
			take(*r.List, j.l.Began.Add(r.List.Time.Sub(j.w.Start)).UnixNano())
		}
	}
	sets := map[string][]stay{}
	for session, of := range all {
		for set := range j.w.Arrangement.Sets {
			sets[SetName(session, set, j.w.Arrangement.Sets)] = slices.Clone(of)
		}
	}
	return sets
}

func (h *Hosts) signedIn(session string, stays []stay, copies []*JudgedCopy) {
	ended := int64(math.MinInt64)
	for i := range stays {
		s := &stays[i]
		s.in = never
		if first := slices.IndexFunc(h.signIns[session], func(in signIn) bool { return in.at > ended }); first >= 0 {
			s.in = h.signIns[session][first].at
			s.current = s.in
			for _, c := range copies {
				if c.StoredAt < s.in {
					s.current = max(s.current, min(c.HostAt, s.in+ReturnWithin.Nanoseconds()))
				}
			}
		}
		ended = s.to
	}
}

// judgeHosts judges by the driver's record which copies reached their host, and how long that took.
func (j *judge) judgeHosts() {
	h := j.terms.Hosts
	if h == nil || h.got == nil {
		return
	}
	copies, hosts, soonest := map[string][]*JudgedCopy{}, &j.out.Hosts, math.Inf(1)
	for i := range j.by {
		for k := range j.by[i].stored {
			c := &j.by[i].stored[k]
			if c.HostAt = h.hadAt(c.StoredCopy); c.HostAt != 0 {
				soonest = min(soonest, time.Duration(c.HostAt-c.StoredAt).Seconds())
			}
			copies[c.Session] = append(copies[c.Session], c)
			hosts.Copies++
		}
	}
	if !math.IsInf(soonest, 1) {
		hosts.Soonest, hosts.OtherClock = soonest, !j.terms.NoClocks && soonest < -j.terms.Apart.Seconds()
	}
	times, returns, stays := &HostTimes{}, &Returns{}, j.stays()
	var took, after []float64
	for _, session := range slices.Sorted(maps.Keys(copies)) {
		of, there := copies[session], stays[session]
		h.signedIn(session, there, of)
		if !j.w.Arrangement.Away {
			j.reached(of, func(c *JudgedCopy) bool {
				return !slices.ContainsFunc(there, func(s stay) bool { return s.to > max(s.from, c.StoredAt)+CopyWithin.Nanoseconds() })
			})
			took = append(took, j.hostTimes(times, there, of)...)
			continue
		}
		back, isBack := h.returnFrom(session, j.l.Began.UnixNano())
		hadNone := !slices.ContainsFunc(of, func(c *JudgedCopy) bool { return c.HostAt != 0 })
		j.reached(of, func(*JudgedCopy) bool { return len(there) == 0 || !isBack && hadNone })
		if len(there) != 0 && isBack && back < j.l.Ended.UnixNano() {
			returns.Early++
		}
		switch seconds, hasAll := sinceReturn(of, back); {
		case len(there) == 0:
		case !isBack && !hadNone:
			returns.NotAway++
		case !isBack:
			returns.NotBack++
		case hasAll:
			after = append(after, seconds)
			if seconds-ReturnWithin.Seconds() > -j.hostSlack().Seconds() {
				returns.example("%s had all its mail after %.1f s", session, seconds)
			}
		default:
			returns.Never++
			returns.example("%s never had all its mail", session)
		}
	}
	if missed := hosts.Unreached - hosts.Gone; missed > 0 {
		j.out.Lost = append(j.out.Lost, fmt.Sprintf("%d of %d stored copies never reached their host", missed, hosts.Copies))
	}
	if j.w.Arrangement.Away {
		l := latenessOf(after, ReturnWithin, j.hostSlack())
		returns.Sessions, returns.Late, returns.Median, returns.Most = l.Copies+returns.Never, l.Late+returns.Never, l.Median, l.Most
		if j.out.Returns = returns; returns.Late > 0 {
			j.out.Failures = append(j.out.Failures, fmt.Sprintf("%d of %d sessions did not have all their mail within %s of their return or of fan-out's last copy for them, want none", returns.Late, returns.Sessions, ReturnWithin))
		}
		return
	}
	sessions := times.Sessions
	times.Lateness = latenessOf(took, CopyWithin, j.hostSlack())
	times.Sessions, times.Copies, times.Late = sessions, times.Copies+times.Never, times.Late+times.Never
	bars := j.w.Arrangement.Bars
	if j.out.HostTimes = times; (bars == CopyBars || bars == BurstBars) && times.Share() > LateShare {
		j.out.Failures = append(j.out.Failures, fmt.Sprintf("%d of %d copies were not at their host within %s of when the log stored their messages, though their session was there, want at most %.0f%%", times.Late, times.Copies, CopyWithin, 100*LateShare))
	}
}

// hostSlack is how much the clocks count against a time that a server's clock began and the driver's ended.
func (j *judge) hostSlack() time.Duration {
	if j.out.Hosts.OtherClock {
		return -noClocks
	}
	return j.terms.slack(false)
}

func (j *judge) reached(copies []*JudgedCopy, gone func(*JudgedCopy) bool) {
	hosts := &j.out.Hosts
	for _, c := range copies {
		if c.HostAt != 0 {
			continue
		}
		hosts.Unreached++
		if c.Gone = gone(c); c.Gone {
			hosts.Gone++
		} else if len(hosts.Examples) < hostExamples {
			hosts.Examples = append(hosts.Examples, fmt.Sprintf("the copy of %d at %d in the mailbox of %s", c.LogSeq, c.Seq, c.Session))
		}
	}
}

// hostTimes counts the window's copies of one session in times, and gives the seconds of those that count and came.
func (j *judge) hostTimes(times *HostTimes, stays []stay, copies []*JudgedCopy) (took []float64) {
	counted := false
	for _, c := range copies {
		if c.Lead || j.outside(*c) {
			continue
		}
		at := slices.IndexFunc(stays, func(s stay) bool { return s.in <= c.LogTime && c.LogTime+CopyWithin.Nanoseconds() < s.to })
		switch {
		case at < 0:
			times.NotThere++
			continue
		case c.LogTime < stays[at].current:
			times.Behind++
			continue
		case c.HostAt == 0:
			times.Never++
		default:
			took = append(took, time.Duration(c.HostAt-c.LogTime).Seconds())
		}
		counted = true
	}
	if counted {
		times.Sessions++
	}
	return took
}

func (r *Returns) example(format string, args ...any) {
	if len(r.Examples) < hostExamples {
		r.Examples = append(r.Examples, fmt.Sprintf(format, args...))
	}
}

func (h *Hosts) returnFrom(session string, from int64) (at int64, isBack bool) {
	i, _ := slices.BinarySearch(h.returns[session], from)
	if i == len(h.returns[session]) {
		return 0, false
	}
	return h.returns[session][i], true
}

// sinceReturn is how long after its return at back, or after the store of the last of them, a session had all the
// copies whose messages the log held at its return.
func sinceReturn(copies []*JudgedCopy, back int64) (seconds float64, hasAll bool) {
	from, had := back, back
	for _, c := range copies {
		if c.LogTime >= back {
			continue
		}
		if c.HostAt == 0 {
			return 0, false
		}
		from, had = max(from, c.StoredAt), max(had, c.HostAt)
	}
	return max(0, time.Duration(had-from).Seconds()), true
}
