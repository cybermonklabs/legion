package envoyload

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

func physicalFamilySubject(family, identity string) string {
	switch family {
	case "envoy_exceptions":
		return bus.ExceptionTopicPrefix + contracts.AgentTopicPrefix + "load." + identity
	case "envoy_kept":
		return bus.KeptTopicPrefix + "load." + identity
	case "envoy_resume":
		return bus.SessionResumeSubjectPrefix + "load." + identity
	case "envoy_takeover":
		return bus.TakeoverSubjectPrefix + "load." + identity
	case "envoy_direct_send":
		return bus.DirectSendReceiptPrefix + "load." + identity
	case "envoy_github_rate":
		return contracts.GithubRateTopicPrefix + "load." + identity
	case "agent":
		return contracts.AgentTopicPrefix + "load-" + identity
	case "other":
		return "notifications.load.other." + identity
	default:
		return "notifications." + family + ".load." + identity
	}
}

func physicalGroupKey(message ProfileMessage) string {
	var key strings.Builder
	key.WriteString(message.Family)
	for _, kind := range recipientKinds {
		key.WriteByte('-')
		for _, id := range physicalRecipientIDs(message, kind) {
			key.WriteString(strconv.Itoa(id))
			key.WriteByte('_')
		}
	}
	return key.String()
}

func physicalRoleSender(sessions []ProfileSession, holder int) (string, error) {
	for _, session := range sessions {
		if session.ID != holder {
			return scheduleSessionID(session.ID), nil
		}
	}
	return "", fmt.Errorf("physical schedule: a role send needs a sender other than its holder, session %d", holder)
}

func resolvePhysicalSchedule(schedule Schedule) (Schedule, error) {
	r := &resolvedSchedule{
		messages: make([]resolvedPublication, len(schedule.Messages)), sessionTopics: map[int][]string{},
		registrationTopics: make([][]string, len(schedule.Registrations)), serviceFilters: map[int][]string{},
		roleSends: make([]resolvedPublication, len(schedule.RoleSends)),
	}
	roles := make(map[int]int, len(schedule.Roles))
	for _, role := range schedule.Roles {
		roles[role.ID] = role.Session
	}
	for _, session := range schedule.Sessions {
		r.sessionTopics[session.ID] = []string{}
	}
	for i, message := range schedule.Messages {
		sessions := physicalRecipientIDs(message, RecipientSession)
		roleIDs := physicalRecipientIDs(message, RecipientRole)
		publication := resolvedPublication{subject: physicalFamilySubject(message.Family, physicalGroupKey(message))}
		if len(schedule.Sessions) > 0 && !bus.OverlapsPrivateStreamSubject(publication.subject) && bus.ListenerOwnLaneOf(publication.subject) == "" {
			publication.sender = scheduleSessionID(schedule.Sessions[0].ID)
		}
		switch {
		case len(roleIDs) > 0:
			if message.Family != "agent" || len(roleIDs) != 1 || len(sessions) != 0 {
				return Schedule{}, fmt.Errorf("physical schedule: message %d family %s asks for %d role and %d session recipients; one role API action stores one agent-family copy for its holder", i, message.Family, len(roleIDs), len(sessions))
			}
			holder, found := roles[roleIDs[0]]
			if !found {
				return Schedule{}, fmt.Errorf("physical schedule: role %d has no scheduled holder", roleIDs[0])
			}
			publication = resolvedPublication{path: publicationRole, target: scheduleRoleID(roleIDs[0]), subject: contracts.LegacyAgentSubject(scheduleSessionID(holder))}
			publication.sender, _ = physicalRoleSender(schedule.Sessions, holder)
		case message.Family == "agent" && len(sessions) > 0:
			if len(sessions) != 1 {
				return Schedule{}, fmt.Errorf("physical schedule: agent message %d needs %d session recipients; one direct API action targets one session", i, len(sessions))
			}
			publication.path, publication.target = publicationDirect, scheduleSessionID(sessions[0])
			if len(schedule.Sessions) > 0 {
				publication.sender = scheduleSessionID(schedule.Sessions[0].ID)
			}
			publication.subject = contracts.LegacyAgentSubject(publication.target)
		default:
			for _, id := range sessions {
				if bus.ReachesPrivateStreamSubject(scheduleSessionID(id), publication.subject, nil) || bus.ListenerOwnLaneOf(publication.subject) != "" {
					return Schedule{}, fmt.Errorf("physical schedule: session %d cannot follow message %d subject %s", id, i, publication.subject)
				}
				r.sessionTopics[id] = append(r.sessionTopics[id], publication.subject)
			}
		}
		r.messages[i] = publication
		for _, id := range physicalRecipientIDs(message, RecipientServiceDurable) {
			r.serviceFilters[id] = append(r.serviceFilters[id], publication.subject)
		}
	}
	for _, session := range schedule.Sessions {
		topics := slices.Compact(slices.Sorted(slices.Values(r.sessionTopics[session.ID])))
		if len(topics) > session.Topics {
			return Schedule{}, fmt.Errorf("physical schedule: session %d needs %d distinct follows but has %d topic slots", session.ID, len(topics), session.Topics)
		}
		r.sessionTopics[session.ID] = physicalTopics(topics, session.Topics)
	}
	for i, registration := range schedule.Registrations {
		var needed []string
		for _, topic := range r.sessionTopics[registration.Session] {
			if !strings.HasPrefix(topic, "notifications.load.topic.") {
				needed = append(needed, topic)
			}
		}
		if len(needed) > registration.Topics {
			return Schedule{}, fmt.Errorf("physical schedule: registration %d has %d topic slots for %d required follows", i, registration.Topics, len(needed))
		}
		r.registrationTopics[i] = physicalTopics(needed, registration.Topics)
	}
	for id, filters := range r.serviceFilters {
		r.serviceFilters[id] = slices.Compact(slices.Sorted(slices.Values(filters)))
	}
	for i, send := range schedule.RoleSends {
		holder, found := roles[send.Role]
		if !found {
			return Schedule{}, fmt.Errorf("physical schedule: role send %d has no holder", i)
		}
		sender, err := physicalRoleSender(schedule.Sessions, holder)
		if err != nil {
			return Schedule{}, err
		}
		r.roleSends[i] = resolvedPublication{path: publicationRole, subject: contracts.LegacyAgentSubject(scheduleSessionID(holder)), sender: sender, target: scheduleRoleID(send.Role)}
	}
	schedule.resolved = r
	return schedule, schedule.validatePhysical()
}

func (s Schedule) MeasureOffered() OfferedMeasures {
	perS := func(count int) float64 { return float64(count) / s.Duration.Seconds() }
	registrations, topics := len(s.Registrations)+len(s.Churn), 0
	for _, registration := range s.Registrations {
		topics += registration.Topics
	}
	for _, churn := range s.Churn {
		topics += s.Sessions[churn.Session].Topics
	}
	turnover := perS(len(s.Churn)) * 60
	m := OfferedMeasures{
		LiveSessions:               float64(len(s.Sessions)),
		SessionStartsAndEndsPerMin: OfferedTurnover{Starts: turnover, Ends: turnover},
		StoredPerSByFamily:         map[string]float64{},
		RecipientsPerMessageByKind: map[string]float64{},
		RegistrationsPerS:          perS(registrations),
		TopicsPerSession:           float64(topics) / float64(registrations),
		RolesHeld:                  float64(len(s.Roles)),
		RoleSendsPerS:              perS(len(s.resolved.profile.connected)),
		WebhookDeliveriesPerS:      map[string]map[string]float64{},
		QuestionMapPerS:            perS(len(s.QuestionMaps)),
	}
	for _, keep := range s.resolved.profile.keeps {
		m.RolesHeld += float64(s.Duration-keep.claimAt) / float64(s.Duration)
	}
	githubMinutes := map[time.Duration]float64{}
	for _, webhook := range s.Webhooks {
		if m.WebhookDeliveriesPerS[webhook.Route] == nil {
			m.WebhookDeliveriesPerS[webhook.Route] = map[string]float64{}
		}
		m.WebhookDeliveriesPerS[webhook.Route][webhook.Event] += perS(1)
		if webhook.Route == "github" {
			minute := webhook.At / time.Minute
			githubMinutes[minute]++
			m.GitHubBusiestMinute = max(m.GitHubBusiestMinute, githubMinutes[minute])
		}
	}
	storeMinutes := map[time.Duration]float64{}
	if err := s.walkPhysical(func(_, _ int, at time.Duration, publication resolvedPublication, eligible EligibleResult) error {
		m.StoredPerSByFamily[physicalSubjectFamily(publication.subject)] += perS(1)
		minute := at / time.Minute
		storeMinutes[minute]++
		m.Burst = max(m.Burst, storeMinutes[minute])
		if publication.path == publicationRole || publication.path == publicationKeep || publication.path == publicationRefused {
			m.RoleSendsPerS += perS(1)
		}
		for kind, count := range eligible.ByKind {
			m.RecipientsPerMessageByKind[kind] += float64(count) / float64(len(s.Messages))
		}
		return nil
	}); err != nil {
		return OfferedMeasures{}
	}
	return m
}
