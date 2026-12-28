package envoyload

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	duplicateInProcessText = "duplicate message id is in process"

	interestRowRead = "interest_record_after_deregister"

	// interestRecordFields is the most that an interest record holds beside its topics.
	interestRecordFields = 1024

	tcpEstablished = 1 // the kernel's state of an open connection
)

// The evidence that a drive's maker writes, and how often it changes the servers' authorization.
var (
	driveEvidence = map[string][]string{
		handbackDrive:                {"handback_proxy", "hold_lost"},
		failedRequestsDrive:          {failedRequestsEvidence},
		"undecodable_role_envelope":  {"publish"},
		"unreadable_role_frame_kept": {"publish"},
		noJSRequestsEvent:            {noJSRequestsEvent},
	}
	driveReloads = map[string]int{mentionDrive: 2, "role_lane_refused_revoked": 4, handbackDrive: 1, failedRequestsDrive: 2}

	dispatchComments = regexp.MustCompile(`^comment [0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
)

// driveSources holds one drive's record to what the run stored of the same moments elsewhere: its
// phase's transcripts, stored messages and calls, the role claims, and each program's output.
type driveSources struct {
	issueList
	v       *judgeView
	name    string
	at      string
	d       jvDrive
	phase   jvPhase
	frames  []FrameTranscript
	calls   []sentRequest
	outputs map[string]foundLines
}

// foundLines are the lines of one program's output that equal the lines a drive cites, by their words.
type foundLines struct {
	at  map[string][]int
	why string
}

// words is a line without its place, which counts from where the drive began to read.
func (l DriveLogLine) words() string {
	l.Log, l.Line = "", 0
	return string(workloadRaw(l))
}

func (f foundLines) issue(cited []DriveLogLine) string {
	if f.why != "" {
		return f.why
	}
	for _, line := range cited {
		if len(f.at[line.words()]) == 0 {
			return fmt.Sprintf("it holds no line %.300s", line.words())
		}
	}
	for _, first := range f.at[cited[0].words()] {
		if before := first - cited[0].Line; before >= 0 && !slices.ContainsFunc(cited, func(l DriveLogLine) bool { return l.Line < 1 || !slices.Contains(f.at[l.words()], before+l.Line) }) {
			return ""
		}
	}
	return "it holds its lines at other places from one another"
}

type lineFinder interface {
	FindLines(ctx context.Context, refs []ObjectRef, wanted func(DriveLogLine) bool) ([]DriveLogLine, error)
}

// outputLines finds the lines of one program's output that are wanted.
func (in *JudgeInput) outputLines(ctx context.Context, refs []ObjectRef, wanted func(DriveLogLine) bool) ([]DriveLogLine, error) {
	if kept, whole := in.Attempt.(lineFinder); whole {
		return kept.FindLines(ctx, refs, wanted)
	}
	return findLines(ctx, in.Attempt, refs, wanted)
}

func findLines(ctx context.Context, store ObjectReader, refs []ObjectRef, wanted func(DriveLogLine) bool) ([]DriveLogLine, error) {
	var found []DriveLogLine
	var rest []byte
	number := 0
	take := func(data []byte) {
		var lines []DriveLogLine
		lines, number = appendDriveLogLines(nil, number, data)
		for _, line := range lines {
			if line = line.cut(); wanted(line) {
				found = append(found, line)
			}
		}
	}
	for _, ref := range refs {
		data, err := store.ReadObject(ctx, ref.Object, ref.ObjectGeneration)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", ref.Object, err)
		}
		rest = append(rest, data...)
		end := bytes.LastIndexByte(rest, '\n') + 1
		take(rest[:end])
		rest = append([]byte(nil), rest[end:]...)
	}
	take(rest)
	return found, nil
}

func (in *JudgeInput) driveOutputs(ctx context.Context, v *judgeView) map[string]foundLines {
	cited := map[string]map[string]bool{}
	for _, drives := range v.drives {
		for _, d := range drives {
			for _, line := range d.citedLines() {
				if cited[line.Log] == nil {
					cited[line.Log] = map[string]bool{}
				}
				cited[line.Log][line.words()] = true
			}
		}
	}
	outputs := map[string]foundLines{}
	for instance, words := range cited {
		i := slices.IndexFunc(in.Record.ProcessOutput, func(o ProcessOutput) bool { return o.InstanceID == instance })
		if i < 0 {
			outputs[instance] = foundLines{why: "the record holds no output of it"}
			continue
		}
		refs := in.Record.ProcessOutput[i].refs()
		outputs[instance] = cached(in.cache, "output lines", inputOf(refs, slices.Sorted(maps.Keys(words))), func() foundLines {
			lines, err := in.outputLines(ctx, refs, func(line DriveLogLine) bool { return words[line.words()] })
			if err != nil {
				return foundLines{why: err.Error()}
			}
			at := map[string][]int{}
			for _, line := range lines {
				at[line.words()] = append(at[line.words()], line.Line)
			}
			return foundLines{at: at}
		})
	}
	return outputs
}

func (m DriveLogMatch) cited() []DriveLogLine {
	var lines []DriveLogLine
	for _, read := range slices.Sorted(maps.Keys(m.Lines)) {
		lines = append(lines, m.Lines[read]...)
	}
	for _, refused := range m.Refused {
		lines = append(lines, refused.Line)
	}
	slices.SortStableFunc(lines, func(a, b DriveLogLine) int { return cmp.Or(strings.Compare(a.Log, b.Log), a.Line-b.Line) })
	return slices.CompactFunc(lines, func(a, b DriveLogLine) bool { return a.Log == b.Log && a.Line == b.Line })
}

// citedLines are the log lines that a drive's reads hold, each with the program that wrote it. A read
// of another form holds none here: its own clause names it.
func (d jvDrive) citedLines() []DriveLogLine {
	log, _ := driveReadAs[DriveLogMatch](d, "log")
	lines := log.cited()
	severed, _ := driveReadAs[[]DriveLogLine](d, "severed_lines")
	handedBack, _ := driveReadAs[[]string](d, "handed_back")
	for _, line := range severed {
		if len(handedBack) > 0 {
			run, _, _ := strings.Cut(handedBack[0], "-waiting-")
			line.Log = run + "-" + handbackHolder
		}
		lines = append(lines, line)
	}
	requests, _ := driveReadAs[[]FailedRequest](d, "requests")
	for _, request := range requests {
		if request.LogLine != nil {
			lines = append(lines, *request.LogLine)
		}
	}
	return lines
}

// driveRecordIssues holds each drive's record to the other places of the run that show it again. The
// drives' own clauses hold what each drive had to show.
func (in *JudgeInput) driveRecordIssues(ctx context.Context, v *judgeView) []string {
	var issues []string
	outputs := in.driveOutputs(ctx, v)
	for _, name := range slices.Sorted(maps.Keys(v.drives)) {
		for i := range v.drives[name] {
			issues = append(issues, in.driveSourceIssues(ctx, v, outputs, name, i)...)
		}
	}
	return issues
}

func (in *JudgeInput) driveSourceIssues(ctx context.Context, v *judgeView, outputs map[string]foundLines, name string, index int) []string {
	d := v.drives[name][index]
	s := &driveSources{v: v, name: name, at: fmt.Sprintf("%s[%d]", name, index), d: d, outputs: outputs}
	i := slices.IndexFunc(v.phases, func(p jvPhase) bool { return p.Name == deref(d.Phase) })
	if i < 0 {
		s.addf("%s ran in the phase %q, which the record does not hold", s.at, deref(d.Phase))
		return s.issueList
	}
	s.phase = v.phases[i]
	answers := in.phaseAnswers(ctx, s.phase)
	s.calls = slices.Concat(answers.own, answers.sent)
	var err error
	if _, s.frames, err = s.phase.transcripts(); err != nil {
		s.addf("%s's phase has transcripts of another form: %v", s.at, err)
		return s.issueList
	}
	s.scheduled(v.drives[name][:index])
	s.loadErrors(in.eventRows(ctx).failed)
	s.read()
	s.logged()
	for _, rule := range []func() error{s.evidence, map[string]func() error{
		"interest_registration":      s.registration,
		mentionDrive:                 s.mention,
		"role_holder_kill":           s.holderKill,
		handbackDrive:                s.handback,
		"role_lane_refused_revoked":  s.laneGrants,
		failedRequestsDrive:          s.failedRequests,
		"resend_in_process":          s.resends,
		"webhook_replay_in_process":  s.webhookReplay,
		"undecodable_role_envelope":  s.roleFrame,
		"unreadable_role_frame_kept": s.keptFrame,
	}[name]} {
		if err := rule(); err != nil {
			s.addf("%s holds a read of another form: %v", s.at, err)
		}
	}
	return s.issueList
}

func (s *driveSources) within(what string, at, from, until time.Time) {
	if at.Before(from) || at.After(until) {
		s.addf("%s's %s is at %s, not between %s and %s", s.at, what, at.Format(time.RFC3339Nano), from.Format(time.RFC3339Nano), until.Format(time.RFC3339Nano))
	}
}

func (s *driveSources) same(what string, got, want any) {
	if got, want := sortedJSON(got), sortedJSON(want); !bytes.Equal(got, want) {
		s.addf("%s's %s is %.300s, and what the run stored of it shows %.300s", s.at, what, got, want)
	}
}

// sortedJSON writes a value read from the record and a typed one in the same order of fields.
func sortedJSON(value any) []byte {
	raw := workloadRaw(value)
	var fields any
	if json.Unmarshal(raw, &fields) != nil {
		return raw
	}
	return workloadRaw(fields)
}

func (s *driveSources) ended() time.Time { return deref(s.d.EndedAt) }

// loadErrors holds the errors of the load that the drive explains to the stored calls that name it.
// A drive explains what a reload of the servers' authorization cut off, and the revoked role lane
// also each send that was refused by it.
func (s *driveSources) loadErrors(all []LoadError) {
	counts := refusedCounts{}
	for _, failed := range all {
		during := func(from, until time.Time) bool {
			return !failed.EndedAt.Before(from) && !failed.StartedAt.After(until)
		}
		if deref(failed.Event) != s.name || !during(s.d.StartedAt, s.ended()) {
			continue
		}
		reloading := authReloading(failed) && slices.ContainsFunc(s.d.Reloads, func(r HarnessReload) bool { return during(r.StartedAt, r.EndedAt) })
		if failed.HandOver || !reloading && !(s.name == "role_lane_refused_revoked" && roleLaneRevoked(failed)) {
			s.addf("%s explains the %s of a %s at %s, which no reload of it made", s.at, failed.Status, failed.Action, failed.StartedAt.Format(time.RFC3339Nano))
		}
		counts.add(failed)
	}
	s.same("load_errors", nonNilMap(s.d.LoadErrors), counts)
}

func (s *driveSources) scheduled(before []jvDrive) {
	nth := 0
	for _, earlier := range before {
		if deref(earlier.Phase) == s.phase.Name {
			nth++
		}
	}
	var planned []ScheduledEvent
	for _, phase := range s.v.run.Phases {
		for _, event := range phase.Events {
			if phase.Name == s.phase.Name && event.Name == s.name {
				planned = append(planned, event)
			}
		}
	}
	slices.SortStableFunc(planned, func(a, b ScheduledEvent) int { return int(a.At - b.At) })
	if nth >= len(planned) {
		s.addf("%s is no event that the run file schedules in phase %s", s.at, s.phase.Name)
		return
	}
	due := s.phase.StartedAt.Add(planned[nth].At)
	latest := due
	for _, drives := range s.v.drives {
		for _, other := range drives {
			if deref(other.Phase) == s.phase.Name && other.StartedAt.Before(s.d.StartedAt) && deref(other.EndedAt).After(latest) {
				latest = *other.EndedAt
			}
		}
	}
	s.same("at_s", s.d.AtS, planned[nth].At.Seconds())
	s.same("params", s.d.fields["params"], nonNilMap(planned[nth].Params))
	s.within("start", s.d.StartedAt, due, latest.Add(eventStartSlack))
	s.within("end", s.ended(), s.d.StartedAt, s.phase.ComparisonCutAt)
	if s.d.Error != nil || s.d.NotRunRoute != nil {
		s.addf("%s holds the error %q and the route %q that its build lacks", s.at, deref(s.d.Error), deref(s.d.NotRunRoute))
	}
	reloads := driveReloads[s.name]
	if s.name == mentionDrive && slices.ContainsFunc(s.v.run.Builds, func(b BuildSpec) bool { return b.Drive == mentionDrive }) {
		reloads += 2 // the users of the drive's own programs, added and removed
	}
	if len(s.d.Reloads) != reloads {
		s.addf("%s reloaded the servers' authorization %d times, not %d", s.at, len(s.d.Reloads), reloads)
	}
	from := s.d.StartedAt
	for _, reload := range s.d.Reloads {
		s.within("reload", reload.StartedAt, from, s.ended())
		s.within("reload's end", reload.EndedAt, reload.StartedAt, s.ended())
		from = reload.EndedAt
	}
}

func (s *driveSources) read() {
	var known []string
	for _, clause := range driveClauses {
		if clause.drive == s.name {
			known = append(known, clause.reads...)
		}
	}
	from, seen := s.d.StartedAt, map[string]bool{}
	for _, read := range s.d.Reads {
		if seen[read.Name] || !slices.Contains(known, read.Name) {
			s.addf("%s holds a read %s that its maker does not write there", s.at, read.Name)
		}
		if read.Object != nil {
			s.addf("%s's read %s names an object %s", s.at, read.Name, *read.Object)
		}
		s.within("read "+read.Name, read.At, from, s.v.rec.Attempt.EndedAt)
		from, seen[read.Name] = read.At, true
	}
}

func (s *driveSources) evidence() error {
	kinds := []string{}
	for _, evidence := range s.d.Evidence {
		kinds = append(kinds, evidence.Kind)
		s.within("evidence "+evidence.Kind, evidence.At, s.d.StartedAt, s.ended())
		if evidence.Object != nil {
			s.addf("%s's evidence %s names an object %s", s.at, evidence.Kind, *evidence.Object)
		}
	}
	if want := driveEvidence[s.name]; !slices.Equal(kinds, want) {
		s.addf("%s holds the evidence %v, not %v", s.at, kinds, want)
	}
	return nil
}

func (s *driveSources) evidenceOf(kind string, detail any) error {
	i := slices.IndexFunc(s.d.Evidence, func(e EventEvidence) bool { return e.Kind == kind })
	if i < 0 {
		return nil
	}
	decoder := json.NewDecoder(strings.NewReader(s.d.Evidence[i].Detail))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(detail); err != nil {
		return fmt.Errorf("evidence %s: %w", kind, err)
	}
	var held, owed map[string]json.RawMessage
	if err := errors.Join(json.Unmarshal([]byte(s.d.Evidence[i].Detail), &held), json.Unmarshal(workloadRaw(detail), &owed)); err != nil {
		return fmt.Errorf("evidence %s: %w", kind, err)
	}
	for _, field := range slices.Sorted(maps.Keys(owed)) {
		if held[field] == nil {
			s.addf("%s's evidence %s holds no %s", s.at, kind, field)
		}
	}
	return nil
}

// answered finds the phase's own line of a call that the drive timed itself.
func (s *driveSources) answered(what, kind, target string, sentAt, at time.Time, status string) {
	if !slices.ContainsFunc(s.calls, func(c sentRequest) bool {
		return c.kind == kind && c.target == target && c.scheduled == nil && c.status == status && !c.started.Before(sentAt) && !c.answered.After(at) &&
			c.started.Sub(sentAt) <= callReadWithin && at.Sub(c.answered) <= callReadWithin
	}) {
		s.addf("%s's %s, sent at %s and answered %s at %s, is none of the calls that its phase's lines hold", s.at, what, sentAt.Format(time.RFC3339Nano), status, at.Format(time.RFC3339Nano))
	}
}

func (s *driveSources) stored(subject string) int {
	count := s.phase.UnfollowedStored[subject]
	for _, message := range s.phase.StoredMessages {
		if message.Subject == subject {
			count++
		}
	}
	return count
}

func (s *driveSources) storedAt(seq uint64) StoredMessage {
	i := slices.IndexFunc(s.phase.StoredMessages, func(m StoredMessage) bool { return m.StreamSeq == seq })
	if i < 0 {
		return StoredMessage{}
	}
	return s.phase.StoredMessages[i]
}

func (s *driveSources) copies(match func(StoredMessage) bool) []DriveMessage {
	return storedCopies(s.frames, s.phase.StoredMessages, match)
}

func (s *driveSources) logged() {
	log, err := driveReadAs[DriveLogMatch](s.d, "log")
	if _, read := driveRead(s.d, "log"); read && err == nil {
		for _, read := range slices.Sorted(maps.Keys(log.Lines)) {
			if value, held := driveRead(s.d, read); held && read != "log" {
				if _, lines := value.([]any); lines {
					s.same("read "+read, value, log.Lines[read])
				}
			}
		}
		if match, err := judgeDriveLog(s.name, log.cited()); err == nil {
			s.same("log", log, match)
		}
	}
	cited := map[string][]DriveLogLine{}
	for _, line := range s.d.citedLines() {
		cited[line.Log] = append(cited[line.Log], line)
	}
	for _, instance := range slices.Sorted(maps.Keys(cited)) {
		if why := s.outputs[instance].issue(cited[instance]); why != "" {
			s.addf("%s cites the output of %q: %s", s.at, instance, why)
		}
	}
}

func (s *driveSources) registration() error {
	record, err := driveReadAs[InterestRecordRead](s.d, "interest_record")
	if err != nil {
		return err
	}
	n, err := eventCount(s.v.eventParams(s.phase.Name, s.name), "topics", record.Topics)
	if err != nil {
		return err
	}
	size, err := eventCount(s.v.eventParams(s.phase.Name, s.name), "total_bytes", record.TopicsBytes)
	if err != nil {
		return err
	}
	topics, err := interestTopics(n, size)
	if err != nil {
		return err
	}
	want := recordOfTopics(topics)
	want.Generation, want.Chunks, want.RecordBytes = record.Generation, record.Chunks, record.RecordBytes
	s.same("interest_record", record, want)
	if fields := record.RecordBytes - record.TopicsBytes; fields <= 0 || fields > interestRecordFields {
		s.addf("%s's interest record is %d bytes, and its topics alone are %d", s.at, record.RecordBytes, record.TopicsBytes)
	}
	keysOf := func(generation string) []string {
		return slices.Sorted(slices.Values(append(kvchunk.Layout{Generation: generation, Chunks: record.Chunks}.Keys(), driveInterestSession)))
	}
	registered, err := driveReadAs[[]string](s.d, "interest_keys_after_register")
	if err != nil {
		return err
	}
	s.same("interest_keys_after_register", registered, keysOf(record.Generation))
	beat, err := driveReadAs[[]string](s.d, "interest_keys_after_heartbeat")
	if err != nil {
		return err
	}
	own := kvchunk.Layout{Generation: record.Generation, Chunks: record.Chunks}.Keys()
	renewed := slices.DeleteFunc(slices.Clone(beat), func(key string) bool { return slices.Contains(own, key) })
	if len(renewed) > 0 {
		first := strings.Split(renewed[0], ".")
		s.same("interest_keys_after_heartbeat", renewed, keysOf(first[min(1, len(first)-1)]))
	}
	second, err := driveReadAs[InterestCopyRead](s.d, "second_listener")
	if err != nil {
		return err
	}
	listeners := s.listeners()
	if i := slices.Index(listeners, second.Listener); i < 1 {
		s.addf("%s read its second copy from %q, which is no second listener of %v", s.at, second.Listener, listeners)
	}
	after, err := driveReadAs[InterestRowRead](s.d, interestRowRead)
	if err != nil {
		return err
	}
	if left, _ := driveReadAs[[]string](s.d, "interest_keys_after_deregister"); len(slices.Compact(slices.Sorted(slices.Values(left)))) != len(left) || after.Found != slices.Contains(left, driveInterestSession) || !after.Found && after.Topics != 0 {
		s.addf("%s's row after the deregistration reads %s, and the keys it left are %v", s.at, workloadRaw(after), left)
	}
	answers, err := driveReadAs[[]DriveAnswer](s.d, "answers")
	if err != nil {
		return err
	}
	reads := map[string]time.Time{}
	for _, read := range s.d.Reads {
		reads[read.Name] = read.At
	}
	s.answers(answers, []DriveAnswer{{Request: "register", Subject: subscribeRoute}, {Request: "heartbeat", Subject: subscribeRoute}, {Request: "remove_interest", Subject: unsubscribeRoute}})
	for i, span := range [][2]time.Time{
		{s.d.StartedAt, reads["interest_keys_after_register"]}, {reads["interest_record"], reads["interest_keys_after_heartbeat"]}, {reads["second_listener"], reads["answers"]},
	} {
		if i < len(answers) {
			s.within("time of sending "+answers[i].Request, answers[i].SentAt, span[0], span[1])
			s.within("answer to "+answers[i].Request, answers[i].At, answers[i].SentAt, span[1])
		}
	}
	return nil
}

func (s *driveSources) listeners() []string {
	var listeners []string
	for _, program := range s.v.programs {
		if program.Program == programListener && program.Drive == "" && !program.StartedAt.After(s.d.StartedAt) && (program.EndedAt == nil || program.EndedAt.After(s.d.StartedAt)) {
			listeners = append(listeners, program.InstanceID)
		}
	}
	slices.Sort(listeners)
	return listeners
}

// answers holds the drive's own answers to the requests that its maker sends, in their order.
func (s *driveSources) answers(answers, want []DriveAnswer) {
	named := func(answers []DriveAnswer) []string {
		names := []string{}
		for _, answer := range answers {
			names = append(names, answer.Request+" "+answer.Subject)
		}
		return names
	}
	s.same("list of answers", named(answers), named(want))
	for _, answer := range answers {
		ok := answer.Status == http.StatusOK
		if answer.Unanswered || ok && (answer.Code != "" || answer.Error != "" || answer.RetryAfter != "") || answer.Duplicate && !strings.HasSuffix(answer.Request, driveResendSuffix) {
			s.addf("%s's %s was answered %d and reads %s", s.at, answer.Request, answer.Status, workloadRaw(answer))
		}
	}
}

func (s *driveSources) mention() error {
	order, err := driveReadAs[[]HeldMentionMoment](s.d, "order")
	if err != nil {
		return err
	}
	steps := []string{}
	for _, moment := range order {
		steps = append(steps, moment.Step)
	}
	// A build that sends the mention ahead of its event shows no wait, which is its clause's to say.
	s.same("order", steps, slices.DeleteFunc(slices.Clone(heldMentionSteps), func(step string) bool { return !slices.Contains(steps, step) }))
	held, err := driveReadAs[[]DriveMessage](s.d, "held_delivery")
	if err != nil {
		return err
	}
	copies, err := driveReadAs[[]DriveMessage](s.d, "stored_mention")
	if err != nil {
		return err
	}
	log, err := driveReadAs[DriveLogMatch](s.d, "log")
	if err != nil {
		return err
	}
	refusal := slices.IndexFunc(log.Lines["held_event"], func(l DriveLogLine) bool { return l.Msg == outboxPublishFailed })
	if refusal < 0 && slices.Contains(steps, heldDeliveryRefused) {
		s.addf("%s says that its event's delivery was refused, and its log holds no such line", s.at)
	}
	if len(held) != 1 || len(copies) != 1 || refusal < 0 || len(order) == 0 {
		return nil
	}
	line := log.Lines["held_event"][refusal]
	refusedAt, err := line.at()
	if err != nil {
		return err
	}
	event := line.Attrs["event_id"]
	want := map[string]HeldMentionMoment{
		heldDeliveryRefused:  {At: refusedAt.UTC(), Detail: refusedDetail(line)},
		heldMentionWaiting:   {Detail: "delivery " + dispatchDeliveryPending},
		heldDeliveryReleased: {Detail: heldReleasedDetail},
		heldEventReceived:    {At: held[0].At, Detail: "dispatch-" + event},
		heldMentionReceived:  {At: copies[0].At, Detail: copies[0].EventID},
	}
	for _, moment := range order {
		shown, stated := want[moment.Step]
		if !stated {
			if !dispatchComments.MatchString(moment.Detail) {
				s.addf("%s's %s names no comment: %q", s.at, moment.Step, moment.Detail)
			}
			continue
		}
		if shown.Step = moment.Step; shown.At.IsZero() {
			shown.At = moment.At
		}
		s.same(moment.Step, moment, shown)
	}
	s.within("first moment", order[0].At, s.d.StartedAt, s.ended())
	target := copies[0].Receiver
	for _, read := range []struct {
		name, path string
		got        DriveMessage
	}{{"held_delivery", eventCopy, held[0]}, {"stored_mention", copies[0].Path, copies[0]}} {
		shown := s.copies(func(m StoredMessage) bool { return m.EventID == read.got.EventID && onAgentSubject(m.Subject, target) })
		for i := range shown {
			shown[i].Path = read.path
		}
		s.same(read.name, []DriveMessage{read.got}, shown)
	}
	programs, err := driveReadAs[[]DriveProgram](s.d, "programs")
	if err != nil {
		return err
	}
	if len(programs) != len(driveStarts[mentionDrive]) {
		s.addf("%s names %d programs that it acted on, not %d", s.at, len(programs), len(driveStarts[mentionDrive]))
	}
	for _, program := range programs {
		build, _ := buildFor(s.v.run.Builds, program.Program, map[bool]string{true: mentionDrive}[program.Own])
		started := slices.ContainsFunc(s.v.programs, func(p jvProgram) bool {
			return p.Program == program.Program && p.InstanceID == program.InstanceID && p.Drive == map[bool]string{true: mentionDrive}[program.Own]
		})
		if program.Build != build.revision() || !started || s.v.output(program.Program, program.InstanceID) == nil {
			s.addf("%s names a program that the run did not start for it at that build: %s", s.at, workloadRaw(program))
		}
	}
	return nil
}

func (s *driveSources) claims(role string) []RoleClaim {
	var claims []RoleClaim
	if s.v.changes != nil {
		for _, claim := range s.v.changes.Claims {
			if claim.Role == role && claim.Change == ChangeClaim && claim.AnsweredAt != nil {
				claims = append(claims, claim)
			}
		}
	}
	return claims
}

func (s *driveSources) holderKill() error {
	kill, err := driveReadAs[RoleHolderKillReads](s.d, "deliveries_to_next_holder")
	if err != nil {
		return err
	}
	kept, err := driveReadAs[KeptRoleMessage](s.d, "kept_role_message")
	if err != nil {
		return err
	}
	holders := []string{}
	for _, claim := range s.claims(kill.Role) {
		holders = append(holders, claim.SessionID)
	}
	s.same("holders", []string{kill.FormerHolder, kill.NextHolder}, holders)
	owed := []string{}
	for _, message := range s.phase.StoredMessages {
		if message.Role == kill.Role && onAgentSubject(message.Subject, kill.FormerHolder) {
			owed = append(owed, message.EventID)
		}
	}
	s.same("owed messages", kill.Owed, owed)
	s.same("copies of the owed messages", kill.Received, s.copies(func(m StoredMessage) bool { return slices.Contains(owed, m.EventID) }))
	claims := s.claims(kept.Role)
	if len(claims) != 1 || claims[0].SessionID != kept.NextHolder || kept.NextHolder != kill.NextHolder {
		s.addf("%s says that %s took the role %s, and the run's claims of it are %s", s.at, kept.NextHolder, kept.Role, workloadRaw(claims))
		return nil
	}
	s.within("claimed_at", kept.ClaimedAt, *claims[0].AnsweredAt, claims[0].AnsweredAt.Add(callReadWithin))
	stores, event := []RoleMessageStore{}, ""
	for _, message := range s.phase.StoredMessages {
		if message.Role == kept.Role && message.StoredAt.Before(claims[0].AskedAt) {
			event = message.EventID
			stores = append(stores, RoleMessageStore{StreamSeq: message.StreamSeq, Subject: message.Subject, At: message.StoredAt})
		}
	}
	s.same("kept message", kept.EventID, event)
	s.same("stores of the kept message", kept.Stored, stores)
	s.same("copies of the kept message", kept.Received, s.copies(func(m StoredMessage) bool { return m.EventID == event }))
	s.answered("message to a role that no session held", "send_role", contracts.RoleTopicPrefix+kept.Role, kept.SentAt, kept.SentAt.Add(callReadWithin), strconv.Itoa(http.StatusAccepted))
	return nil
}

func (s *driveSources) handback() error {
	sockets, err := driveReadAs[[]HandbackSocket](s.d, "client_send_queue")
	if err != nil {
		return err
	}
	handedBack, err := driveReadAs[[]string](s.d, "handed_back")
	if err != nil {
		return err
	}
	created, err := driveReadAs[[]HandbackConsumer](s.d, "durable_created")
	if err != nil {
		return err
	}
	deliveries, err := driveReadAs[[]DriveMessage](s.d, "deliveries")
	if err != nil {
		return err
	}
	var proxy struct {
		Proxy  string `json:"proxy"`
		Client string `json:"client"`
		Read   uint64 `json:"bytes_read_after_stall"`
		NAKs   int    `json:"naks_read_after_stall"`
		Bytes  uint64 `json:"nak_bytes"`
	}
	var lost struct {
		After  int64 `json:"after_stall_ms"`
		Window int64 `json:"window_ms"`
	}
	if err := s.evidenceOf("handback_proxy", &proxy); err != nil {
		return err
	}
	if err := s.evidenceOf("hold_lost", &lost); err != nil {
		return err
	}
	kind, stalls := "stalling", true
	if knob, set := s.v.run.Run.Knobs["handback_proxy"].(string); set {
		kind, stalls = knob, knob == "stalling"
	}
	moments, from, stalled := []string{}, s.d.StartedAt, s.d.StartedAt
	if len(sockets) > 0 {
		stalled = sockets[0].At
	}
	for _, socket := range sockets {
		moments = append(moments, socket.Moment)
		s.within("socket read "+socket.Moment, socket.At, from, s.ended())
		if from = socket.At; socket.Exists != (socket.TCPState != 0) || !socket.Exists && socket.TxQueue != 0 {
			s.addf("%s's socket read %s is of no socket: %s", s.at, socket.Moment, workloadRaw(socket))
		}
	}
	s.same("socket reads", moments, []string{handbackAcknowledged, handbackHandedBack, handbackTakenOver})
	if len(moments) == 3 {
		acknowledged, queued := sockets[0], sockets[1]
		if acknowledged.TCPState != tcpEstablished || queued.TCPState != tcpEstablished || stalls && queued.TxQueue < proxy.Bytes || proxy.Read+queued.TxQueue < acknowledged.TxQueue+proxy.Bytes {
			s.addf("%s's client had %d bytes in its send queue and then %d, with %d that the proxy read, and its naks take %d", s.at, acknowledged.TxQueue, queued.TxQueue, proxy.Read, proxy.Bytes)
		}
	}
	if _, err := netip.ParseAddrPort(proxy.Client); err != nil || s.d.HandbackProxy != kind || proxy.Proxy != kind || stalls != (proxy.NAKs == 0) || !stalls && proxy.NAKs < handbackWaiting {
		s.addf("%s ran behind the %q proxy, and its evidence of the %s proxy is %+v", s.at, s.d.HandbackProxy, kind, proxy)
	}
	if lost.Window != handbackWindow.Milliseconds() || lost.After <= 0 || lost.After > lost.Window {
		s.addf("%s's hold was lost %d ms after the stall, in a window of %d ms", s.at, lost.After, lost.Window)
	}
	if len(created) != 2 || created[0].Receiver != "holder" || created[1].Receiver != "standby" {
		s.addf("%s's durable was created by %s, not by the holder and then by the standby", s.at, workloadRaw(created))
		return nil
	}
	s.within("durable", created[0].CreatedAt, s.d.StartedAt, created[1].CreatedAt)
	s.within("second durable", created[1].CreatedAt, created[0].CreatedAt, s.ended())
	run := ""
	if len(handedBack) > 0 {
		run, _, _ = strings.Cut(handedBack[0], "-waiting-")
	}
	ids := handbackIDs(run)
	waiting := ids[len(ids)-handbackWaiting:]
	s.same("handed_back", handedBack, waiting)
	stored := map[string]sentRequest{}
	for _, call := range s.calls {
		if id, own := strings.CutPrefix(call.target, handbackSubject); own && call.kind == "publish" && call.status == answerPubAck {
			stored[strings.TrimSuffix(id, handbackSubjectEnd)] = call
		}
	}
	seen := map[string]int{}
	from = s.d.StartedAt
	least := uint64(0)
	for _, delivery := range deliveries {
		i := slices.IndexFunc(created, func(c HandbackConsumer) bool { return c.Consumer == delivery.Consumer })
		call := stored[delivery.EventID]
		if i < 0 || created[i].Receiver != delivery.Receiver || delivery.Path != "" || delivery.Count == 0 || delivery.StreamSeq != call.seq || delivery.At.Before(call.started) || !slices.Contains(ids, delivery.EventID) {
			s.addf("%s holds a delivery that no publish and no durable of it shows: %s", s.at, workloadRaw(delivery))
			continue
		}
		s.within("delivery of "+delivery.EventID, delivery.At, later(from, created[i].CreatedAt), s.ended())
		from = delivery.At
		if seen[delivery.EventID]++; i == 0 && slices.Contains(waiting, delivery.EventID) {
			least += uint64(len(handbackNAK(delivery, len(seen))))
		}
	}
	for _, id := range ids {
		if seen[id] == 0 {
			s.addf("%s holds no delivery of %s", s.at, id)
		}
	}
	if proxy.Bytes < least-uint64(len(waiting)) || proxy.Bytes > least+uint64(8*len(waiting)) {
		s.addf("%s's naks of %d messages take %d bytes, not about %d", s.at, len(waiting), proxy.Bytes, least)
	}
	naks, err := driveReadAs[[]DriveMessage](s.d, "naks")
	if err != nil {
		return err
	}
	s.redelivered(ids, created[1].Consumer, deliveries, naks)
	severed, err := driveReadAs[[]DriveLogLine](s.d, "severed_lines")
	if err != nil {
		return err
	}
	for i, line := range severed {
		if slices.ContainsFunc(severed[:i], func(earlier DriveLogLine) bool { return earlier.Line == line.Line }) {
			s.addf("%s holds line %d of the lines that severed the connection twice", s.at, line.Line)
		}
	}
	for _, nak := range naks {
		s.within("nak of "+nak.EventID, nak.At, stalled, s.ended())
		if nak.StreamSeq != stored[nak.EventID].seq {
			s.addf("%s holds a nak of no message of it: %s", s.at, workloadRaw(nak))
		}
	}
	return nil
}

// handbackIDs are the event ids of the messages that the drive stores, in their order.
func handbackIDs(run string) []string {
	var ids []string
	for _, kind := range []struct {
		name  string
		count int
	}{{"first", 1}, {"acknowledged", handbackAcks}, {"second", 1}, {"waiting", handbackWaiting}} {
		for n := range kind.count {
			ids = append(ids, fmt.Sprintf("%s-%s-%d", run, kind.name, n+1))
		}
	}
	return ids
}

// redelivered holds the deliveries of each durable to the order in which a durable makes them: each
// message from where it resumed, each delivery of one numbered after the last, and none made again
// without the hand-back of the one before.
func (s *driveSources) redelivered(ids []string, standby string, deliveries, naks []DriveMessage) {
	type numbered struct {
		id    string
		count uint64
	}
	type delivered struct{ consumer, id string }
	counted, handedBack, resumed := map[delivered]uint64{}, map[numbered]bool{}, len(ids)
	for _, nak := range naks {
		key := numbered{nak.EventID, nak.Count}
		if handedBack[key] {
			s.addf("%s hands delivery %d of %s back twice", s.at, nak.Count, nak.EventID)
		}
		handedBack[key] = true
	}
	for _, delivery := range deliveries {
		key := delivered{delivery.Consumer, delivery.EventID}
		if counted[key]++; delivery.Count != counted[key] {
			s.addf("%s holds delivery %d of %s to the %s as number %d", s.at, counted[key], delivery.EventID, delivery.Receiver, delivery.Count)
		}
		if delivery.Count > 1 && !handedBack[numbered{delivery.EventID, delivery.Count - 1}] {
			s.addf("%s holds delivery %d of %s, and no hand-back of the one before", s.at, delivery.Count, delivery.EventID)
		}
		if i := slices.Index(ids, delivery.EventID); delivery.Consumer == standby && i >= 0 {
			resumed = min(resumed, i)
		}
	}
	for _, id := range ids[resumed:] {
		if counted[delivered{standby, id}] == 0 {
			s.addf("%s's standby resumed at %s, and holds no delivery of %s", s.at, ids[resumed], id)
		}
	}
}

// handbackNAK is what a client writes to NATS to hand back the nth message of its consumer.
func handbackNAK(delivery DriveMessage, nth int) string {
	return fmt.Sprintf("PUB $JS.ACK.%s.%s.%d.%d.%d.%d.0 4\r\n-NAK\r\n", bus.Stream, bus.DispatchJobDurable, delivery.Count, delivery.StreamSeq, nth, delivery.At.UnixNano())
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func (s *driveSources) laneGrants() error {
	changes, err := driveReadAs[[]RoleLaneChange](s.d, "grant_changes")
	if err != nil {
		return err
	}
	names := []string{}
	for i, change := range changes {
		names = append(names, change.Change)
		if i < len(s.d.Reloads) {
			s.within("grant change "+change.Change, change.At, s.d.Reloads[i].StartedAt.Add(-callReadWithin), s.d.Reloads[i].StartedAt)
		}
	}
	s.same("grant_changes", names, []string{laneGrantRevoked, laneGrantRestored, laneGrantRefused, laneGrantRestored})
	return nil
}

func (s *driveSources) failedRequests() error {
	requests, err := driveReadAs[[]FailedRequest](s.d, "requests")
	if err != nil {
		return err
	}
	var tried struct {
		Tries     int      `json:"tries"`
		Discarded []string `json:"discarded"`
	}
	if err := s.evidenceOf(failedRequestsEvidence, &tried); err != nil {
		return err
	}
	if tried.Tries < 1 || tried.Tries > failedRequestTries || len(tried.Discarded) != tried.Tries-1 || slices.Contains(tried.Discarded, "") {
		s.addf("%s made its two requests at try %d of %d, with %d tries that do not count", s.at, tried.Tries, failedRequestTries, len(tried.Discarded))
	}
	if len(requests) != 2 || requests[0].Outcome != requestUnanswered || requests[1].Outcome != requestRefused || requests[1].RefusedAt == nil {
		return nil
	}
	unanswered, refused := requests[0], requests[1]
	wantUnanswered, wantRefused := unanswered, refused
	session, _ := strings.CutPrefix(unanswered.Route, "GET "+registryRoute)
	wantUnanswered.Subject, wantUnanswered.RefusedAt, wantUnanswered.AnswerFrom, wantUnanswered.LogLine = directReadSubject(session), nil, answeredInHTTP, nil
	wantUnanswered.EndedAt = unanswered.SeenAt.Add(directReadWait)
	wantRefused.Subject, wantRefused.EndedAt = SessionLeaderReadSubjects()[0], refused.AnsweredAt
	if gone, own := strings.CutPrefix(refused.Route, "DELETE "+sessionsRoute); !own || gone == "" || gone == session {
		s.addf("%s's refused request is on the route %q", s.at, refused.Route)
	}
	if wantRefused.AnswerFrom, wantRefused.LogLine = answeredInHTTP, nil; refused.Status == http.StatusOK && refused.LogLine != nil {
		wantRefused.AnswerFrom, wantRefused.LogLine = answeredInLog, refused.LogLine
		if wantRefused.EndedAt, err = refused.LogLine.at(); err != nil {
			return err
		}
	}
	wantUnanswered.Names, wantRefused.Names = deniedSubjects(unanswered.answer()), deniedSubjects(refused.answer())
	wantUnanswered.AnsweredAfterRefusal = !unanswered.AnsweredAt.Before(*refused.RefusedAt)
	wantRefused.AnsweredAfterRefusal = !wantRefused.EndedAt.Before(*refused.RefusedAt)
	s.same("unanswered request", unanswered, wantUnanswered)
	s.same("refused request", refused, wantRefused)
	for _, request := range requests {
		// Before its delete answered with what its read met, the listener answered first and read then.
		first, body := request.SeenAt, json.Valid([]byte(request.Body))
		if request.AnswerFrom == answeredInLog {
			first, body = request.SeenAt.Add(-callReadWithin), request.Body == ""
		}
		s.within("read of the "+request.Outcome+" request", request.SeenAt, s.d.StartedAt, request.EndedAt)
		s.within("answer to the "+request.Outcome+" request", request.AnsweredAt, first, s.ended())
		if !body {
			s.addf("%s's %s request was answered %d in the %s with the body %.200q", s.at, request.Outcome, request.Status, request.AnswerFrom, request.Body)
		}
	}
	return nil
}

func (s *driveSources) resends() error {
	answers, err := driveReadAs[[]DriveAnswer](s.d, "answers")
	if err != nil {
		return err
	}
	carried, err := driveReadAs[[]InProcessPublish](s.d, "in_process")
	if err != nil {
		return err
	}
	if len(carried) == 0 {
		return nil
	}
	mark := carried[0].Subject[strings.LastIndexByte(carried[0].Subject, '.')+1:]
	var want []DriveAnswer
	publishes := resendPublishes(mark)
	for _, suffix := range []string{"", driveResendSuffix} {
		for _, publish := range publishes {
			want = append(want, DriveAnswer{Request: publish.Request + suffix, Subject: publish.Subject})
		}
	}
	s.answers(answers, want)
	if len(carried) != len(publishes) || len(answers) != len(want) {
		s.addf("%s holds %d publishes that were in process, not %d", s.at, len(carried), len(publishes))
		return nil
	}
	for i, publish := range carried {
		first, again := answers[i], answers[len(publishes)+i]
		s.same("publish", []string{publish.Request, publish.Subject}, []string{publishes[i].Request, publishes[i].Subject})
		s.within("sight of "+publish.Request, publish.SeenAt, first.SentAt, again.SentAt)
		s.within("refusal of "+publish.Request, publish.RefusedAt, again.SentAt, again.At)
		if !slices.Contains(jobServers, publish.Server) || !strings.HasSuffix(publish.MessageID, fmt.Sprintf(".%s-%d:%s", mark, i, publish.Subject)) || !strings.Contains(publish.Refusal, duplicateInProcessText) {
			s.addf("%s's %s does not name its server, its message id and the stream's refusal: %s", s.at, publish.Request, workloadRaw(publish))
		}
		for _, answer := range []DriveAnswer{first, again} {
			if answer.Status == http.StatusServiceUnavailable && (answer.Code != listenerwire.CodeMaybeStored || answer.RetryAfter != "1") || answer.Status == http.StatusOK && answer.EventID == "" {
				s.addf("%s's %s was answered %s", s.at, answer.Request, workloadRaw(answer))
			}
			s.same("count of stored copies of "+answer.Request, answer.Stored, s.stored(answer.Subject) == 1)
			s.answered(answer.Request, "publish", answer.Subject, answer.SentAt, answer.At, strconv.Itoa(answer.Status))
		}
	}
	return nil
}

func (s *driveSources) webhookReplay() error {
	answers, err := driveReadAs[[]DriveAnswer](s.d, "answers")
	if err != nil {
		return err
	}
	if len(answers) == 0 {
		return nil
	}
	exception := answers[len(answers)-1]
	topic, own := strings.CutPrefix(exception.Subject, bus.ExceptionTopicPrefix+"notifications.team.")
	if !own || topic == "" {
		s.addf("%s's delivery exception is on %q", s.at, exception.Subject)
	}
	webhook := "/webhook/github"
	s.answers(answers, []DriveAnswer{{Request: "webhook_delivery", Subject: webhook}, {Request: "webhook_replay", Subject: webhook}, {Request: "delivery_exception", Subject: exception.Subject}})
	for _, answer := range answers[:len(answers)-1] {
		if answer.EventID != "" || answer.Stored {
			s.addf("%s's %s names an event, and no answer to a webhook does: %s", s.at, answer.Request, workloadRaw(answer))
		}
		s.answered(answer.Request, "webhook", "", answer.SentAt, answer.At, strconv.Itoa(answer.Status))
	}
	s.same("store of the delivery exception", exception, DriveAnswer{Request: exception.Request, Subject: exception.Subject, Stored: s.stored(exception.Subject) > 0, At: exception.At})
	s.within("message of the delivery exception", exception.At, s.d.StartedAt, answers[0].SentAt)
	return nil
}

func (s *driveSources) roleFrame() error {
	stored, err := driveReadAs[RoleFrameStores](s.d, "stored_frames")
	if err != nil {
		return err
	}
	session, err := driveReadAs[[]DriveMessage](s.d, "session_copies")
	if err != nil {
		return err
	}
	holder, err := driveReadAs[[]DriveMessage](s.d, "kept_lane_copy")
	if err != nil {
		return err
	}
	var publish struct {
		Subject string `json:"subject"`
		EventID int64  `json:"event_id"`
		Seq     uint64 `json:"stream_seq"`
		Bytes   int    `json:"bytes"`
	}
	if err := s.evidenceOf("publish", &publish); err != nil {
		return err
	}
	frame := s.storedAt(stored.Original)
	s.same("published frame", []any{publish.Subject, publish.Seq, publish.Bytes}, []any{frame.Subject, frame.StreamSeq, frame.Bytes})
	s.within("id of the frame", time.Unix(0, publish.EventID), s.d.StartedAt, s.ended())
	log, err := driveReadAs[DriveLogMatch](s.d, "log")
	if err != nil {
		return err
	}
	for _, read := range slices.Sorted(maps.Keys(log.Lines)) {
		for _, line := range log.Lines[read] {
			s.same("frame that the log names", []string{line.Attrs["stream_seq"], line.Attrs["role"]}, []string{strconv.FormatUint(stored.Original, 10), frame.Role})
		}
	}
	want, places := RoleFrameStores{Original: stored.Original, Kept: []uint64{}, Forwarded: []uint64{}}, map[uint64]string{stored.Original: copyOriginal}
	for _, message := range s.phase.StoredMessages {
		if message.CopyOf == stored.Original && stored.Original != 0 {
			want.Kept, places[message.StreamSeq] = append(want.Kept, message.StreamSeq), copyKeptLane
		}
	}
	if frame.RoleForwards != nil {
		want.Forwarded, places[frame.RoleForwards.StreamSeq] = append(want.Forwarded, frame.RoleForwards.StreamSeq), copyForwarded
	}
	s.same("stored_frames", stored, want)
	shown := s.copies(func(m StoredMessage) bool { return places[m.StreamSeq] != "" })
	for i := range shown {
		shown[i].EventID, shown[i].Path = driveFrameMark(publish.EventID), places[shown[i].StreamSeq]
	}
	s.same("copies of the frame", slices.Concat(session, holder), shown)
	return nil
}

func (s *driveSources) keptFrame() error {
	var publish struct {
		Subject string `json:"subject"`
		EventID string `json:"event_id"`
		Seq     uint64 `json:"stream_seq"`
		Bytes   int    `json:"bytes"`
	}
	if err := s.evidenceOf("publish", &publish); err != nil {
		return err
	}
	lines, err := driveReadAs[[]DriveLogLine](s.d, "kept_lane_error_line")
	if err != nil {
		return err
	}
	frame := s.storedAt(publish.Seq)
	s.same("published frame", []any{publish.Subject, publish.Bytes}, []any{frame.Subject, frame.Bytes})
	if made, err := strconv.ParseInt(strings.TrimPrefix(publish.EventID, driveFrameMarkPrefix), 10, 64); err != nil {
		s.addf("%s's frame has the id %q, not its mark", s.at, publish.EventID)
	} else {
		s.within("id of the frame", time.Unix(0, made), s.d.StartedAt, s.ended())
	}
	for _, line := range lines {
		s.same("frame that the log names", []string{line.Attrs["sequence"], bus.KeptRoleSubject(line.Attrs["role"])}, []string{strconv.FormatUint(publish.Seq, 10), publish.Subject})
	}
	return nil
}

func mentionProgramIssues(at string, d jvDrive, builds []BuildSpec) []string {
	var issues issueList
	programs, programsErr := driveReadAs[[]DriveProgram](d, "programs")
	copies, copiesErr := driveReadAs[[]DriveMessage](d, "stored_mention")
	if err := errors.Join(programsErr, copiesErr); err != nil {
		issues.addf("%s holds a read of another form: %v", at, err)
		return issues
	}
	for _, name := range driveStarts[mentionDrive] {
		i := slices.IndexFunc(programs, func(p DriveProgram) bool { return p.Program == name })
		if i < 0 || programs[i].InstanceID == "" || programs[i].Build == "" {
			issues.addf("%s names no %s that it acted on, with its build", at, name)
			continue
		}
		program := programs[i]
		for _, build := range builds {
			if own := build.revision(); build.Drive == mentionDrive && build.Program == name && (!program.Own || program.Build != own) {
				issues.addf("%s acted on %s %s at %s, not on one of its own at %s, which its run gives it", at, name, program.InstanceID, program.Build, own)
			}
		}
		if name != programDispatch {
			continue
		}
		if program.Build != d.Build {
			issues.addf("%s names build %s, and the Dispatch it acted on ran at %s", at, d.Build, program.Build)
		}
		for _, copy := range copies {
			if copy.Path != mentionSend {
				issues.addf("%s's session received the mention as %q, not by Dispatch's own send of it (%s)", at, copy.Path, mentionSend)
			}
		}
	}
	return issues
}

func failedRequestIssues(at string, d jvDrive, wait time.Duration) []string {
	var issues issueList
	requests, err := driveReadAs[[]FailedRequest](d, "requests")
	if err != nil {
		issues.addf("%s holds a read of another form: %v", at, err)
		return issues
	}
	outcome := func(want string) int {
		return slices.IndexFunc(requests, func(r FailedRequest) bool { return r.Outcome == want })
	}
	i, j := outcome(requestUnanswered), outcome(requestRefused)
	if len(requests) != 2 || i < 0 || j < 0 {
		issues.addf("%s holds %d requests, not one that got no answer and one that NATS refused", at, len(requests))
		return issues
	}
	unanswered, refused := requests[i], requests[j]
	if unanswered.Subject == "" || refused.Subject == "" || unanswered.Subject == refused.Subject {
		issues.addf("%s's two requests are on %q and %q, not on two subjects", at, unanswered.Subject, refused.Subject)
	}
	if why := overlapIssue(unanswered, refused, wait); why != "" {
		issues.addf("%s's two requests did not fail at the same time: %s", at, why)
	}
	if text := unanswered.answer(); unanswered.Status < http.StatusBadRequest || text == "" {
		issues.addf("%s's unanswered request was answered %d %q, not with an error", at, unanswered.Status, text)
	}
	if text := refused.answer(); !slices.Equal(deniedSubjects(text), []string{refused.Subject}) {
		issues.addf("%s's refused request does not name the refusal of its own subject %s alone, in its %s answer: %d %q", at, refused.Subject, refused.AnswerFrom, refused.Status, text)
	}
	return issues
}
