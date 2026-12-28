package envoyload

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"
)

type eventPlan struct {
	event ScheduledEvent
	live  int
}

func sameStep(a, b jvEvent) bool {
	return a.Phase != nil && b.Phase != nil && *a.Phase == *b.Phase && a.Step != nil && b.Step != nil && *a.Step == *b.Step
}

func (v *judgeView) planOf(name string, index int) (eventPlan, bool) {
	record := v.events[name][index]
	nth := 0
	for _, earlier := range v.events[name][:index] {
		if sameStep(earlier, record) {
			nth++
		}
	}
	for _, phase := range v.run.Phases {
		if phase.Name != deref(record.Phase) || record.Step == nil || *record.Step < 0 || *record.Step >= len(phase.Profiles) {
			continue
		}
		live := peakNear(phase.Profiles[*record.Step].Axes.LiveSessions.Value)
		for _, event := range slices.SortedStableFunc(slices.Values(phase.Events), func(a, b ScheduledEvent) int { return cmp.Compare(a.At, b.At) }) {
			if event.Name == name {
				if nth == 0 {
					return eventPlan{event: event, live: live}, true
				}
				nth--
			}
			count, err := eventSessions(event)
			switch {
			case err != nil:
			case event.Name == "register":
				live += count
			case event.Name == "clean_stop":
				live -= count
			}
		}
	}
	return eventPlan{}, false
}

const (
	eventStartSlack  = 5 * time.Second
	downForSlack     = 10 * time.Second
	revokeResolution = time.Second
)

func eventPlanIssues(v *judgeView, history []timingPhaseHistory) []string {
	var issues issueList
	for _, maker := range sideAEvents {
		for i, record := range v.events[maker.name] {
			plan, scheduled := v.planOf(maker.name, i)
			if !scheduled {
				continue
			}
			for _, issue := range append(v.planTimeIssues(plan, record, history), v.planSizeIssues(plan, record)...) {
				issues.addf("%s[%d] %s", maker.name, i, issue)
			}
		}
	}
	return issues
}

func (v *judgeView) planTimeIssues(plan eventPlan, record jvEvent, history []timingPhaseHistory) []string {
	var issues issueList
	h := phaseHistoryOf(history, record)
	if h < 0 {
		return nil
	}
	due := history[h].phase.StartedAt.Add(plan.event.At)
	latest := due
	for _, records := range v.events {
		for _, other := range records {
			if sameStep(other, record) && other.StartedAt.Before(record.StartedAt) && other.EndedAt != nil && other.EndedAt.After(latest) {
				latest = *other.EndedAt
			}
		}
	}
	if at := plan.event.At.Seconds(); record.AtS == nil || *record.AtS != at {
		issues.addf("says it was due at %s s, and its run file has it at %g s", workloadRaw(record.AtS), at)
	}
	if cut := history[h].phase.ComparisonCutAt; record.EndedAt == nil || record.EndedAt.Before(record.StartedAt) || record.EndedAt.After(cut) {
		issues.addf("ended at %s, not between its start and its phase's comparison cut at %s", workloadRaw(record.EndedAt), cut.Format(time.RFC3339Nano))
	}
	if record.StartedAt.Before(due) || record.StartedAt.After(latest.Add(eventStartSlack)) {
		issues.addf("began at %s, and its run file has it at %s, %s after its phase's start", record.StartedAt.Format(time.RFC3339Nano), due.Format(time.RFC3339Nano), plan.event.At)
	}
	return issues
}

func shareOf(sessions int, share float64) int { return int(math.Ceil(float64(sessions) * share)) }

func (v *judgeView) planSizeIssues(plan eventPlan, record jvEvent) []string {
	var issues issueList
	params := plan.event.Params
	sessions, want := -1, 0
	var err error
	switch plan.event.Name {
	case "reconnect_all":
		want = plan.live
		_ = json.Unmarshal(record.Sessions, &sessions)
	case "slow_recipients", "absent_recipients":
		var share float64
		share, err = eventNumber(params, "share", 0)
		want = shareOf(plan.live, share)
		_ = json.Unmarshal(record.Sessions, &sessions)
	case "register", "clean_stop", "new_delivery_epoch", "reconnect":
		want, err = eventSessions(plan.event)
		_ = json.Unmarshal(record.Sessions, &sessions)
	case "revoke_credential":
		want, err = eventSessions(plan.event)
		var revoked []R3RevokedSession
		_ = json.Unmarshal(record.Sessions, &revoked)
		sessions = len(revoked)
	case "kill_nats_server":
		return serverPlanIssues(params, record)
	case "rolling_restart", "kill_delivering_replica":
		return v.replicaPlanIssues(params, record)
	default:
		return nil
	}
	if err != nil {
		issues.addf("has a run file that does not size it: %v", err)
	} else if sessions != want {
		issues.addf("acted on %d sessions, and its run file asks for %d with %d live", sessions, want, plan.live)
	}
	return issues
}

func serverPlanIssues(params map[string]any, record jvEvent) []string {
	var issues issueList
	if server := eventString(params, "server"); record.Server != server {
		issues.addf("killed %q, and its run file names %q", record.Server, server)
	}
	down, err := time.ParseDuration(eventString(params, "down_for"))
	if err != nil {
		issues.addf("has a run file that does not say how long its server is down: %v", err)
	} else if record.KilledAt != nil && record.RestartedAt != nil {
		if was := record.RestartedAt.Sub(*record.KilledAt); was < down || was > down+downForSlack {
			issues.addf("had its server down for %s, and its run file asks for %s", was, down)
		}
	}
	return issues
}

func (v *judgeView) replicaPlanIssues(params map[string]any, record jvEvent) []string {
	var issues issueList
	machine := eventString(params, "machine_id")
	ended := cmp.Or(record.InstanceID, record.OldInstanceID)
	if !slices.ContainsFunc(v.run.Run.Programs, func(p RunProgram) bool {
		return p.MachineID == machine && slices.ContainsFunc(p.Generations, func(g RunGeneration) bool { return g.InstanceID == ended })
	}) {
		issues.addf("ended the listener %q, and its run file names machine %s", ended, machine)
	}
	if record.MachineID != machine {
		issues.addf("names machine %q, and its run file names %q", record.MachineID, machine)
	}
	if next := eventString(params, "new_instance_id"); record.NewInstanceID != next {
		issues.addf("started the listener %q, and its run file names %q", record.NewInstanceID, next)
	}
	messages, err := eventCount(params, "messages_after_move", 0)
	var stored []MovedMessage
	if err == nil && messages > 0 {
		err = record.Evidence.read("post_move_stored", &stored)
	}
	if err != nil {
		issues.addf("does not show the messages of its move: %v", err)
	} else if len(stored) != messages || record.MessagesAfterMove != messages {
		issues.addf("stored %d messages after its move and records %d, and its run file asks for %d", len(stored), record.MessagesAfterMove, messages)
	}
	return issues
}

func ownMessageIssues(v *judgeView, history []timingPhaseHistory) []string {
	var issues issueList
	for _, maker := range sideAEvents {
		for i, record := range v.events[maker.name] {
			h := phaseHistoryOf(history, record)
			if h < 0 {
				continue
			}
			frames := make([]FrameTranscript, len(history[h].frames))
			for j, frame := range history[h].frames {
				frames[j] = frame.transcript()
			}
			own, err := ownMessages(record.Evidence, frames)
			switch {
			case err != nil:
				issues.addf("%s[%d] %v", maker.name, i, err)
			case own == nil && record.OwnMessages == nil:
			case own == nil || record.OwnMessages == nil || own.Stored != record.OwnMessages.Stored || own.Received != record.OwnMessages.Received ||
				!sameLatency(own.StorageToReceipt, record.OwnMessages.StorageToReceipt):
				issues.addf("%s[%d] does not sum up its own messages as its evidence and its phase's frames show them", maker.name, i)
			}
		}
	}
	return issues
}

func (v *judgeView) unreadBefore(at time.Time) map[string]bool {
	unread := map[string]bool{}
	for _, name := range []string{"slow_recipients", "absent_recipients"} {
		for _, record := range v.events[name] {
			var stored []MovedMessage
			if record.StartedAt.Before(at) && record.Evidence.read("messages_stored", &stored) == nil {
				for _, message := range stored {
					unread[message.SessionID] = true
				}
			}
		}
	}
	for _, record := range v.events["revoke_credential"] {
		var revoked []R3RevokedSession
		if record.StartedAt.Before(at) && json.Unmarshal(record.Sessions, &revoked) == nil {
			for _, session := range revoked {
				unread[session.SessionID] = true
			}
		}
	}
	for _, record := range v.faults["count_at_send"] {
		var absent []string
		if record.Evidence.read("absent_sessions", &absent) == nil {
			for _, session := range absent {
				unread[session] = true
			}
		}
	}
	return unread
}

func restartDeliveryIssues(event jvEvent, frames []FrameTranscript) []string {
	var stored []MovedMessage
	if err := event.Evidence.read("post_move_stored", &stored); err != nil {
		if event.NextDelivery != nil {
			return []string{fmt.Sprintf("times deliveries, and does not show their messages: %v", err)}
		}
		return nil
	}
	first := map[faultDeliveryKey]time.Time{}
	for i := range frames {
		key := faultDeliveryKey{frames[i].SessionID, frames[i].StreamSeq}
		if at, seen := first[key]; frames[i].ListenerInstance == event.NewInstanceID && (!seen || frames[i].ReceivedAt.Before(at)) {
			first[key] = frames[i].ReceivedAt
		}
	}
	var issues issueList
	var took []float64
	missing := 0
	for _, message := range stored {
		if event.SigtermAt == nil || message.Stored.StoredAt.Before(*event.SigtermAt) {
			issues.addf("stored message %d before its old process was told to stop", message.Stored.StreamSeq)
		}
		if at, received := first[faultDeliveryKey{message.SessionID, message.Stored.StreamSeq}]; received {
			took = append(took, float64(at.Sub(message.Stored.StoredAt))/float64(time.Millisecond))
		} else {
			missing++
		}
	}
	if event.NextDelivery == nil || !sameLatency(latencySummary(took), *event.NextDelivery) || event.NoDelivery == nil || missing != *event.NoDelivery {
		issues.addf("times other deliveries of the messages stored during its move than its sessions' frames show")
	}
	return issues
}

func restartMoveIssues(history []timingPhaseHistory, event jvEvent) []string {
	var issues issueList
	if event.NewReadyAt == nil || event.SigtermAt == nil || event.NewReadyAt.Before(event.StartedAt) || event.NewReadyAt.After(*event.SigtermAt) {
		issues.addf("does not show its new process ready before the old one was told to stop")
	}
	if event.UnansweredWithinBound != 0 {
		issues.addf("is made with %d moved sessions unanswered", event.UnansweredWithinBound)
	}
	before, current := sessionsBefore(history, event)
	var moved []SessionSpec
	for id, registration := range before {
		if registration.ListenerInstance == event.OldInstanceID {
			moved = append(moved, SessionSpec{ID: id, Listener: event.NewInstanceID})
		}
	}
	if len(moved) != event.MovedSessions {
		issues.addf("records %d moved sessions, and registration and successful-stop history requires %d", event.MovedSessions, len(moved))
	}
	if current != nil {
		issues = append(issues, inFlightIssues("rolling_restart", event, current.registrations, moved, event.SigtermAt)...)
	}
	return issues
}

func sessionsBefore(history []timingPhaseHistory, event jvEvent) (map[string]*timingRegistration, *timingPhaseHistory) {
	latest := map[string]*timingRegistration{}
	stopped := map[string]time.Time{}
	var current *timingPhaseHistory
	for i := range history {
		h := &history[i]
		for j := range h.registrations {
			answer := &h.registrations[j]
			if answer.At.After(event.StartedAt) || answer.Status/100 != 2 || answer.Err != "" {
				continue
			}
			if prior := latest[answer.SessionID]; prior == nil || !answer.At.Before(prior.At) {
				latest[answer.SessionID] = answer
			}
		}
		for _, stop := range h.stops {
			if stop.Delete.Status/100 == 2 && stop.Delete.Err == "" && !stop.Delete.AnsweredAt.After(event.StartedAt) &&
				stop.Delete.AnsweredAt.After(stopped[stop.SessionID]) {
				stopped[stop.SessionID] = stop.Delete.AnsweredAt
			}
		}
		p := h.phase
		if event.Phase != nil && event.Step != nil && p.Step != nil && p.Name == *event.Phase && *p.Step == *event.Step {
			current = h
			break
		}
	}
	maps.DeleteFunc(latest, func(id string, registration *timingRegistration) bool { return !stopped[id].Before(registration.At) })
	return latest, current
}

func waitingMessages(kind string, event jvEvent) (map[string]StoredMessage, []string) {
	var issues issueList
	var stored []MovedMessage
	if err := event.Evidence.read("messages_waiting", &stored); err != nil {
		issues.addf("%s does not show a message that waited for its sessions: %v", kind, err)
	}
	from, until := event.KilledAt, (*time.Time)(nil)
	if kind == "current_again" {
		from, until = event.AllClosedAt, event.ReconnectAt
	}
	waiting := make(map[string]StoredMessage, len(stored))
	for _, message := range stored {
		if _, twice := waiting[message.SessionID]; twice || message.Stored.StreamSeq == 0 {
			issues.addf("%s has two waiting messages for session %s, or one that no stream stored", kind, message.SessionID)
		}
		if at := message.Stored.StoredAt; from == nil || at.Before(*from) || until != nil && at.After(*until) {
			issues.addf("%s stored the message of session %s at %s, when it could be delivered at once", kind, message.SessionID, at.Format(time.RFC3339Nano))
		}
		waiting[message.SessionID] = message.Stored
	}
	if len(waiting) == 0 || event.MessagesWaiting != len(waiting) {
		issues.addf("%s had %d messages waiting and records %d", kind, len(waiting), event.MessagesWaiting)
	}
	if kind == "next_delivery" && event.KilledAt != nil {
		took := make([]float64, len(stored))
		for i, message := range stored {
			took[i] = float64(message.Stored.StoredAt.Sub(*event.KilledAt)) / float64(time.Millisecond)
		}
		if event.StoredAfterKill == nil || !sameLatency(latencySummary(took), *event.StoredAfterKill) {
			issues.addf("%s records another time to store its messages than they show", kind)
		}
	}
	return waiting, issues
}

func firstReceipts(frames []timingFrame, from *time.Time) map[faultDeliveryKey]time.Time {
	first := map[faultDeliveryKey]time.Time{}
	for i := range frames {
		frame := &frames[i]
		key := faultDeliveryKey{frame.SessionID, frame.StreamSeq}
		if at, seen := first[key]; from != nil && !frame.ReceivedAt.Before(*from) && (!seen || frame.ReceivedAt.Before(at)) {
			first[key] = frame.ReceivedAt
		}
	}
	return first
}

func inFlightIssues(kind string, event jvEvent, registrations []timingRegistration, moved []SessionSpec, since *time.Time) []string {
	if since == nil || event.EndedAt == nil {
		return nil
	}
	var answered []RegistrationTranscript
	for _, r := range registrations {
		if !r.At.After(*event.EndedAt) {
			answered = append(answered, RegistrationTranscript{SessionID: r.SessionID, ListenerInstance: r.ListenerInstance, SentAt: r.SentAt, At: r.At})
		}
	}
	var issues issueList
	most := mostInFlight(answered, moved, *since)
	if most != event.MostInFlight {
		issues.addf("%s records %d registrations in flight at once, and its sessions' registrations show %d", kind, event.MostInFlight, most)
	}
	if 2*most < len(moved) {
		issues.addf("%s had at most %d of its %d sessions registering at once, fewer than half", kind, most, len(moved))
	}
	return issues
}

func leadershipIssues(event jvEvent) []string {
	var issues issueList
	if deref(event.StreamLeaderAtKill) == "" || deref(event.StreamLeaderAtKill) != event.Server {
		issues.addf("killed %s while the stream was led by %q, so its loss did not stop the stream", event.Server, deref(event.StreamLeaderAtKill))
	}
	if !slices.Contains(jobServers, deref(event.StreamLeaderBefore)) || !slices.Contains(jobServers, deref(event.StreamLeaderAfter)) || event.LedMetaGroup == nil {
		issues.addf("does not name the servers that led the stream before its move and after its kill, and whether its server led the meta group")
	}
	var back struct {
		ServedAt time.Time `json:"served_at"`
	}
	if err := event.Evidence.read("nats_back", &back); err != nil {
		issues.addf("does not show when its server served again: %v", err)
	} else if event.KilledAt == nil || event.ServerServesAgainMS == nil ||
		math.Abs(*event.ServerServesAgainMS-float64(back.ServedAt.Sub(*event.KilledAt))/float64(time.Millisecond)) > 0.001 {
		issues.addf("records %s ms until its server serves again, and its evidence shows another time", workloadRaw(event.ServerServesAgainMS))
	}
	var accepted StreamAcceptance
	if err := event.Evidence.read("stream_publish_accepted", &accepted); err != nil {
		issues.addf("does not show the first publish that the stream accepted: %v", err)
	} else if event.KilledAt != nil && event.StreamAcceptsAgainMS != nil && (accepted.SentAt.Before(*event.KilledAt) ||
		math.Abs(*event.StreamAcceptsAgainMS-float64(accepted.AcceptedAt.Sub(*event.KilledAt))/float64(time.Millisecond)) > 0.001) {
		issues.addf("records %g ms until the stream accepts again, and its first accepted publish shows another time", *event.StreamAcceptsAgainMS)
	}
	return issues
}

func cutOffIssues(event jvEvent, sessions []R3RevokedSession, frames []FrameTranscript) []string {
	var sent []PathMessage
	if err := event.Evidence.read("sent_on_paths", &sent); err != nil {
		return []string{fmt.Sprintf("does not show what it sent on each path around each revocation: %v", err)}
	}
	var issues issueList
	had := map[string]map[uint64]bool{}
	for _, session := range sessions {
		had[session.SessionID] = map[uint64]bool{}
	}
	for i := range frames {
		if received := had[frames[i].SessionID]; received != nil {
			received[frames[i].StreamSeq] = true
		}
	}
	for _, session := range sessions {
		received := had[session.SessionID]
		recorded := map[string]*time.Time{pathDirect: session.FirstMissedByPath.Direct, pathRole: session.FirstMissedByPath.Role, pathTopic: session.FirstMissedByPath.Topic}
		for _, path := range sessionPathNames {
			on := slices.DeleteFunc(slices.Clone(sent), func(m PathMessage) bool { return m.SessionID != session.SessionID || m.Path != path })
			slices.SortFunc(on, func(a, b PathMessage) int { return cmp.Compare(a.Stored.StreamSeq, b.Stored.StreamSeq) })
			if len(on) == 0 || on[0].Stored.StoredAt.After(session.RevokedAt.Add(pathInterval-revokeLead)) ||
				on[len(on)-1].Stored.StoredAt.Before(session.RevokedAt.Add(revokedWatch-revokeResolution)) {
				issues.addf("did not send session %s messages on its %s path from %s before its revocation to %s after it", session.SessionID, path, revokeLead, revokedWatch)
				continue
			}
			missed := len(on)
			for missed > 0 && !received[on[missed-1].Stored.StreamSeq] {
				missed--
			}
			if missed == len(on) {
				issues.addf("session %s received its last message on its %s path, so nothing cut it off", session.SessionID, path)
				continue
			}
			cut := on[missed].Stored.StoredAt
			if at := recorded[path]; at == nil || !at.Equal(cut) {
				issues.addf("session %s records another first missed message on its %s path than its frames show", session.SessionID, path)
			}
			var last time.Time
			if missed > 0 {
				last = on[missed-1].Stored.StoredAt
			}
			if last.IsZero() || cut.Sub(last) > revokeResolution {
				issues.addf("session %s has %s between the last message it received on its %s path and the first it missed, too long to say when it was cut off", session.SessionID, cut.Sub(last), path)
			}
		}
	}
	return issues
}

func (v *judgeView) absentShareIssue(p *jvPhase, r jvFault, frames []FrameTranscript) error {
	var absent []string
	if err := r.Evidence.read("absent_sessions", &absent); err != nil {
		return fmt.Errorf("does not name its absent sessions: %w", err)
	}
	i := slices.IndexFunc(v.run.Phases, func(e EffectivePhase) bool { return e.Name == p.Name })
	if i < 0 || p.Step == nil || *p.Step < 0 || *p.Step >= len(v.run.Phases[i].Profiles) {
		return errors.New("ran in no step of its run file")
	}
	share, err := eventNumber(v.faultParams(p.Name), "absent_share", 0.1)
	if err != nil {
		return err
	}
	away := map[string]bool{}
	for _, session := range absent {
		away[session] = true
	}
	if live := peakNear(v.run.Phases[i].Profiles[*p.Step].Axes.LiveSessions.Value); len(away) != shareOf(live, share) {
		return fmt.Errorf("made %d sessions absent, and its run file asks for the share %g of %d", len(away), share, live)
	}
	for _, frame := range frames {
		if away[frame.SessionID] && !frame.ReceivedAt.Before(p.StartedAt) {
			return fmt.Errorf("names session %s absent, and it received message %d", frame.SessionID, frame.StreamSeq)
		}
	}
	return nil
}
