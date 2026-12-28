package envoyload

import (
	"context"
	"encoding/json"
	"maps"
	"net"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestOnePublicationReachesEachFollowerAndEachFilteredReader(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	const followed = "notifications.github.example.load.push.branch.main"
	const unfollowed = "notifications.github.example.load.push.branch.unfollowed"
	schedule := Schedule{
		Version: "same-message-fixture", Scale: "1", Seed: 7, Duration: time.Second,
		Sessions: []ProfileSession{
			{ID: 0, Topics: 1, RegistrationInterval: time.Hour},
			{ID: 1, Topics: 1, RegistrationInterval: time.Hour},
			{ID: 2, Topics: 0, RegistrationInterval: time.Hour},
		},
		Messages: []ProfileMessage{
			{At: 100 * time.Millisecond, Family: "github", Recipients: []ProfileRecipients{
				{Kind: RecipientSession, IDs: []int{0, 1}},
				{Kind: RecipientServiceDurable, IDs: []int{0, 1}},
			}},
			{At: 200 * time.Millisecond, Family: "github"},
		},
		resolved: &resolvedSchedule{
			messages: []resolvedPublication{{subject: followed, identity: "followed"}, {subject: unfollowed, identity: "unfollowed"}},
			sessionTopics: map[int][]string{
				0: {followed},
				1: {followed},
				2: {},
			},
			serviceFilters: map[int][]string{
				0: {followed},
				1: {followed},
			},
		},
	}
	schedule.resolved.profile = quietProfile(schedule.Messages, schedule.resolved.serviceFilters)
	profile := ResolvedProfile{
		Version: schedule.Version, Scale: schedule.Scale,
		Axes: ProfileAxes{LiveSessions: ScalarAxis{Value: 3}},
	}
	phase := EffectivePhase{Name: "same-message", Duration: schedule.Duration, Profiles: []ResolvedProfile{profile}}
	run.effective.Phases = []EffectivePhase{phase}
	run.effective.Run.Phases = []RunPhase{{Name: phase.Name, Profile: profile.Version, Scale: profile.Scale}}
	run.effective.Builds[0].Settings = map[string]string{consumernames.ModeEnvVar: string(consumernames.ModeFixed)}
	run.options.ProgressBound = progressBound
	host, ports, err := testport.LoopbackPorts(1)
	if err != nil {
		t.Fatal(err)
	}
	program := run.effective.Run.Programs[0]
	program.Generations[0].Address = net.JoinHostPort(host, strconv.Itoa(ports[0]))
	run.effective.Run.Programs = []RunProgram{program}
	run.effective.Run.Sessions = []SessionShare{{MachineID: program.MachineID, Share: 1}}
	w, _ := startWorkloadTestListeners(ctx, t, run, "load-same-message", program)
	t.Cleanup(w.abandonSessions)
	before, err := run.rig.js.StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.runStep(ctx, phase, 0, profile, withAnswerRoom(schedule), true); err != nil {
		t.Fatal(err)
	}
	after, err := run.rig.js.StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if stores := after.State.Msgs - before.State.Msgs; stores != 2 {
		t.Errorf("the schedule added %d physical stores, want exactly two", stores)
	}
	stored := w.tracker.StoredAfter(before.State.LastSeq)
	if len(stored) != 2 {
		t.Errorf("the ordered observer recorded %d stores, want exactly two: %+v", len(stored), stored)
	}
	bySubject := map[string][]StoredMessage{}
	for _, message := range stored {
		bySubject[message.Subject] = append(bySubject[message.Subject], message)
		if message.Family != "github" {
			t.Errorf("store %d on %s belongs to %s, want github", message.StreamSeq, message.Subject, message.Family)
		}
	}
	for _, subject := range []string{followed, unfollowed} {
		if got := len(bySubject[subject]); got != 1 {
			t.Errorf("the stream stored %d publications on %s, want one", got, subject)
		}
	}
	frames := map[string][]FrameTranscript{}
	for _, frame := range w.sessions.Transcripts() {
		if frame.StreamSeq > before.State.LastSeq {
			frames[frame.SessionID] = append(frames[frame.SessionID], frame)
		}
	}
	for _, id := range []int{0, 1} {
		session := scheduleSessionID(id)
		got := frames[session]
		if len(got) != 1 {
			t.Errorf("%s received %d frames, want one: %+v", session, len(got), got)
			continue
		}
		if got[0].Subject != followed || got[0].ReceiptAt == nil || got[0].AnswerErr != "" {
			t.Errorf("%s received %+v, want an acknowledged frame on %s", session, got[0], followed)
		}
		if publications := bySubject[followed]; len(publications) == 1 && got[0].StreamSeq != publications[0].StreamSeq {
			t.Errorf("%s received sequence %d, want publication sequence %d", session, got[0].StreamSeq, publications[0].StreamSeq)
		}
	}
	first, second := frames[scheduleSessionID(0)], frames[scheduleSessionID(1)]
	if len(first) == 1 && len(second) == 1 && (first[0].StreamSeq != second[0].StreamSeq || first[0].StreamID == "" || first[0].StreamID != second[0].StreamID) {
		t.Errorf("followers received stream/sequence %s/%d and %s/%d, want the same stored publication", first[0].StreamID, first[0].StreamSeq, second[0].StreamID, second[0].StreamSeq)
	}
	if got := frames[scheduleSessionID(2)]; len(got) != 0 {
		t.Errorf("the nonfollowing session received %d frames, want none: %+v", len(got), got)
	}
	var phases []struct {
		Offered          OfferedMeasures         `json:"offered"`
		Counts           StorageToReceiptSummary `json:"counts"`
		ServiceConsumers serviceConsumerPhase    `json:"service_consumers"`
	}
	if err := json.Unmarshal(workloadRaw(w.phases), &phases); err != nil || len(phases) != 1 {
		t.Fatalf("phase record = %s (%v), want one phase", workloadRaw(w.phases), err)
	}
	record := phases[0]
	if counts := record.Counts; counts.Stored != 2 || counts.Eligible != 2 || counts.Delivered != 2 || counts.Lost != 0 || counts.DeliveredTwice != 0 || counts.Absent != 0 {
		t.Errorf("session delivery counts = %+v, want two stores, two eligible deliveries, two receipts, no loss or duplication", counts)
	}
	wantReaders := map[string]int{
		bus.ListenerDurable(program.MachineID): 2,
		serviceDurableName(0):                  1,
		serviceDurableName(1):                  1,
	}
	readers := map[string]int{}
	for _, reader := range record.ServiceConsumers.Consumers {
		id := standInReader(reader.Name)
		if reader.Eligible > 0 && id < 0 {
			readers[reader.Name] = reader.Eligible
		}
		if id < 0 {
			continue
		}
		readers[serviceDurableName(id)] += reader.Eligible
		if !slices.Equal(reader.FilterSubjects, []string{followed}) || reader.Eligible != 1 || !maps.Equal(reader.Excluded, map[string]int{"filter_mismatch": 1}) {
			t.Errorf("filtered reader = %+v, want one matching publication and one filter mismatch", reader)
		}
		if publications := bySubject[followed]; len(publications) == 1 && reader.MaxDeliveredStreamSeq < publications[0].StreamSeq {
			t.Errorf("%s reached sequence %d, not publication sequence %d", reader.Name, reader.MaxDeliveredStreamSeq, publications[0].StreamSeq)
		}
	}
	if !maps.Equal(readers, wantReaders) {
		t.Errorf("qualifying service readers and their store counts = %v, want %v; census: %+v", readers, wantReaders, record.ServiceConsumers)
	}
	if record.ServiceConsumers.Stored != 2 {
		t.Errorf("service census denominator = %d stores, want two", record.ServiceConsumers.Stored)
	}
	for kind, want := range map[string]float64{RecipientSession: 1, RecipientServiceDurable: 2, RecipientRole: 0} {
		if got := record.Offered.RecipientsPerMessageByKind[kind]; got != want {
			t.Errorf("%s recipient mean = %v, want %v across both physical stores", kind, got, want)
		}
	}
}
