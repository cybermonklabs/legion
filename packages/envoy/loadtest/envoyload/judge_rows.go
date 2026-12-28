package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
)

const (
	processStartRow   = "process_start"
	processSampleRow  = "process_sample"
	consumersRow      = "consumers"
	serviceReadersRow = "profile_service_readers"
	roleReleaseRow    = "profile_role_release"
	loadErrorRow      = "load_error"

	serviceReadersDrained = "drained"
)

const objectReads = 8

type objectSums interface {
	SumObject(ctx context.Context, object, generation string) (ObjectRef, error)
}

func (in *JudgeInput) sumIssue(ctx context.Context, ref ObjectRef) string {
	sums, sum := in.Attempt.(objectSums)
	if !sum {
		if _, err := in.citedObject(ctx, &ref); err != nil {
			return fmt.Sprintf("the stored object %s: %v", ref.Object, err)
		}
		return ""
	}
	held, err := sums.SumObject(ctx, ref.Object, ref.ObjectGeneration)
	if err == nil && held != ref {
		err = fmt.Errorf("it holds %d bytes of SHA-256 %s, and the record cites %d of %s", held.Bytes, held.SHA256, ref.Bytes, ref.SHA256)
	}
	if err != nil {
		return fmt.Sprintf("the stored object %s: %v", ref.Object, err)
	}
	return ""
}

func (in *JudgeInput) outputPartIssues(ctx context.Context) []string {
	var refs []ObjectRef
	for _, o := range in.Record.ProcessOutput {
		for _, s := range o.Streams {
			for _, part := range s.Parts {
				refs = append(refs, ObjectRef{Object: part.Object, Bytes: uint64(part.Length), SHA256: part.SHA256, ObjectGeneration: part.ObjectGeneration})
			}
		}
	}
	return cached(in.cache, "output parts", inputOf(refs), func() []string {
		said := readAtOnce(refs, func(ref ObjectRef) string { return in.sumIssue(ctx, ref) })
		return slices.DeleteFunc(said, func(issue string) bool { return issue == "" })
	})
}

func readAtOnce[T any](refs []ObjectRef, read func(ObjectRef) T) []T {
	out := make([]T, len(refs))
	var reads errgroup.Group
	reads.SetLimit(objectReads)
	for i, ref := range refs {
		reads.Go(func() error {
			out[i] = read(ref)
			return nil
		})
	}
	_ = reads.Wait()
	return out
}

type eventRows struct {
	issues    issueList
	starts    []jvProgram
	sampledAt time.Time
	sampled   []R3Process
	sightings map[serviceConsumerKey][]consumerSighting
	released  []roleRelease
	// unclaimed are the sessions whose claim of a role was not made, since its kept send was refused.
	unclaimed map[string]bool
}

type roleRelease struct {
	Role       string     `json:"role"`
	Holder     string     `json:"holder"`
	Complete   bool       `json:"complete"`
	SentAt     *time.Time `json:"sent_at"`
	AnsweredAt *time.Time `json:"answered_at"`
	Before     struct {
		AnsweredAt time.Time `json:"answered_at"`
	} `json:"before"`
}

type consumerSighting struct {
	from, until time.Time
	answers     int
	durable     string
	filters     []string
	delivered   uint64
	drained     bool
}

func (in *JudgeInput) eventRows(ctx context.Context) eventRows {
	refs := in.Record.EventParts
	return cached(in.cache, "event rows", inputOf(refs), func() eventRows {
		all := eventRows{sightings: map[serviceConsumerKey][]consumerSighting{}, unclaimed: map[string]bool{}}
		for _, part := range readAtOnce(refs, func(ref ObjectRef) eventRows {
			return cached(in.cache, "event part", inputOf(ref), func() eventRows { return in.readEventPart(ctx, ref) })
		}) {
			all.issues = append(all.issues, part.issues...)
			all.starts = append(all.starts, part.starts...)
			all.released = append(all.released, part.released...)
			maps.Copy(all.unclaimed, part.unclaimed)
			if part.sampledAt.After(all.sampledAt) {
				all.sampledAt, all.sampled = part.sampledAt, part.sampled
			}
			for key, seen := range part.sightings {
				all.sightings[key] = append(all.sightings[key], seen...)
			}
		}
		for _, seen := range all.sightings {
			slices.SortFunc(seen, func(a, b consumerSighting) int { return a.until.Compare(b.until) })
		}
		return all
	})
}

func (in *JudgeInput) readEventPart(ctx context.Context, ref ObjectRef) eventRows {
	rows := eventRows{sightings: map[serviceConsumerKey][]consumerSighting{}, unclaimed: map[string]bool{}}
	data, err := in.citedObject(ctx, &ref)
	if err != nil {
		rows.issues.addf("the event part %s: %v", ref.Object, err)
		return rows
	}
	for decoder := json.NewDecoder(bytes.NewReader(data)); ; {
		var line struct {
			At    time.Time       `json:"at"`
			Kind  string          `json:"kind"`
			Value json.RawMessage `json:"value"`
		}
		err := decoder.Decode(&line)
		if errors.Is(err, io.EOF) {
			return rows
		}
		if err == nil {
			err = rows.read(line.Kind, line.At, line.Value)
		}
		if err != nil {
			rows.issues.addf("the event part %s holds a line %q that does not read: %v", ref.Object, line.Kind, err)
			return rows
		}
	}
}

func (r *eventRows) read(kind string, at time.Time, value json.RawMessage) error {
	switch kind {
	case processStartRow:
		var start jvProgram
		if err := json.Unmarshal(value, &start); err != nil {
			return err
		}
		r.starts = append(r.starts, start)
	case processSampleRow:
		if !at.After(r.sampledAt) {
			return nil
		}
		r.sampledAt, r.sampled = at, nil
		return json.Unmarshal(value, &r.sampled)
	case consumersRow:
		var sample struct {
			StartedAt time.Time                 `json:"started_at"`
			At        time.Time                 `json:"at"`
			Error     string                    `json:"error"`
			Values    []*jetstream.ConsumerInfo `json:"values"`
			JszReads  []json.RawMessage         `json:"jsz_reads"`
		}
		if err := json.Unmarshal(value, &sample); err != nil || sample.Error != "" {
			return err
		}
		for _, info := range sample.Values {
			r.sight(info, consumerSighting{from: sample.StartedAt, until: sample.At, answers: max(1, len(sample.JszReads))})
		}
	case roleReleaseRow:
		var release roleRelease
		if err := json.Unmarshal(value, &release); err != nil {
			return err
		}
		r.released = append(r.released, release)
	case loadErrorRow:
		var failed LoadError
		if err := json.Unmarshal(value, &failed); err != nil {
			return err
		}
		if failed.Action == actionKeepClaim {
			r.unclaimed[deref(failed.SessionID)] = true
		}
	case serviceReadersRow:
		var event profileServiceEvent
		if err := json.Unmarshal(value, &event); err != nil {
			return err
		}
		for _, reader := range event.Readers {
			r.sight(reader.Info, consumerSighting{from: reader.ReadAt, until: reader.ReadAt, answers: 1, drained: event.Action == serviceReadersDrained && !reader.Real})
		}
	}
	return nil
}

func (r *eventRows) sight(info *jetstream.ConsumerInfo, seen consumerSighting) {
	if info == nil || info.Stream != bus.Stream || isSessionConsumer(info) {
		return
	}
	seen.durable, seen.filters, seen.delivered = info.Config.Durable, slices.Clone(info.Config.FilterSubjects), info.Delivered.Stream
	if info.Config.FilterSubject != "" {
		seen.filters = append(seen.filters, info.Config.FilterSubject)
	}
	key := serviceConsumerKey{info.Name, info.Created}
	r.sightings[key] = append(r.sightings[key], seen)
}

func isSessionConsumer(info *jetstream.ConsumerInfo) bool {
	return strings.HasPrefix(info.Name, consumernames.SessionFixedPrefix) || info.Config.Metadata[consumernames.SessionIDMetadataKey] != ""
}

func (in *JudgeInput) eventRowIssues(ctx context.Context, v *judgeView) []string {
	rows := in.eventRows(ctx)
	if len(rows.issues) > 0 {
		return rows.issues
	}
	return slices.Concat(v.startIssues(rows), v.sampledIssues(rows), v.censusIssues(rows), v.claimIssues(rows))
}

func (v *judgeView) startIssues(rows eventRows) []string {
	var issues issueList
	// A program's end and the names of its connections come after its process_start line.
	atStart := func(p jvProgram) jvProgram {
		p.EndedAt, p.ConnectionNames = nil, nil
		return p
	}
	for _, p := range v.programs {
		if !slices.ContainsFunc(rows.starts, func(start jvProgram) bool { return reflect.DeepEqual(atStart(start), atStart(p)) }) {
			issues.addf("the program %s is not the one whose start the run stored", p.InstanceID)
		}
	}
	if len(rows.starts) != len(v.programs) {
		issues.addf("the run stored the starts of %d programs, and the record holds %d", len(rows.starts), len(v.programs))
	}
	return issues
}

func (v *judgeView) sampledIssues(rows eventRows) []string {
	var issues issueList
	for _, p := range v.processes {
		if !slices.ContainsFunc(rows.sampled, func(last R3Process) bool { return reflect.DeepEqual(last, p) }) {
			issues.addf("the process %s is not as the run's last sample of it, at %s, shows it", p.Name, rows.sampledAt)
		}
	}
	return issues
}

func (v *judgeView) censusIssues(rows eventRows) []string {
	var issues issueList
	for _, p := range v.phases {
		s, counted := p.ServiceConsumers, map[serviceConsumerKey]bool{}
		for _, c := range s.Consumers {
			key := serviceConsumerKey{c.Name, c.Created}
			seen := windowOf(rows.sightings[key], s.From, s.Until)
			if counted[key] || !seen.shows(c) {
				issues.addf("phase %s says that %d reads from %s to %s show the consumer %s, made at %s as %q with the filters %v, up to message %d, and the run's stored reads show %s",
					p.Name, c.Samples, c.FirstReadAt, c.LastReadAt, c.Name, c.Created, c.Durable, c.FilterSubjects, c.MaxDeliveredStreamSeq, seen)
			}
			counted[key] = true
		}
		for key, all := range rows.sightings {
			if seen := windowOf(all, s.From, s.Until); seen.sure > 0 && !counted[key] {
				issues.addf("phase %s leaves out the consumer %s, which the run's stored reads show", p.Name, key.name)
			}
		}
	}
	return issues
}

// A stored read holds when it began and ended, and the census when each page of it was answered. So
// a read that crosses an edge of the window may be in it or not.
type sightedWindow struct {
	sure, most               int
	firstFrom, firstUntil    time.Time
	lastFrom, lastUntil      time.Time
	durable                  string
	filters, mayFilter       []string
	delivered, mostDelivered uint64
	drained                  bool
}

func windowOf(seen []consumerSighting, from, until time.Time) sightedWindow {
	var w sightedWindow
	for _, one := range seen {
		if one.until.Before(from) || one.from.After(until) {
			continue
		}
		if w.most == 0 {
			w.firstFrom, w.durable = one.from, one.durable
		}
		w.most += one.answers
		w.drained = w.drained || one.drained
		w.lastUntil, w.mostDelivered = one.until, max(w.mostDelivered, one.delivered)
		w.mayFilter = append(w.mayFilter, one.filters...)
		if one.from.Before(from) || one.until.After(until) {
			continue
		}
		if w.sure == 0 {
			w.firstUntil = one.until
		}
		w.sure++
		w.lastFrom, w.delivered = one.from, max(w.delivered, one.delivered)
		w.filters = append(w.filters, one.filters...)
	}
	return w
}

func (w sightedWindow) shows(c serviceConsumerComparison) bool {
	within := func(some, all []string) bool {
		return !slices.ContainsFunc(some, func(one string) bool { return !slices.Contains(all, one) })
	}
	// A drain reads its consumer until nothing waits there, and stores the last of its reads alone.
	return w.most > 0 && w.sure <= c.Samples && (c.Samples <= w.most || w.drained) && w.durable == c.Durable &&
		!c.FirstReadAt.Before(w.firstFrom) && (w.sure == 0 || !c.FirstReadAt.After(w.firstUntil) && !c.LastReadAt.Before(w.lastFrom)) && !c.LastReadAt.After(w.lastUntil) &&
		w.delivered <= c.MaxDeliveredStreamSeq && c.MaxDeliveredStreamSeq <= w.mostDelivered &&
		slices.IsSorted(c.FilterSubjects) && len(slices.Compact(slices.Clone(c.FilterSubjects))) == len(c.FilterSubjects) && within(w.filters, c.FilterSubjects) && within(c.FilterSubjects, w.mayFilter)
}

func (w sightedWindow) String() string {
	return fmt.Sprintf("%d to %d from %s to %s as %q with %v, up to %d", w.sure, w.most, w.firstFrom, w.lastUntil, w.durable, slices.Compact(slices.Sorted(slices.Values(w.mayFilter))), w.mostDelivered)
}
