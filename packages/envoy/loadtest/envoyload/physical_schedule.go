package envoyload

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

type publicationPath uint8

const (
	publicationTopic publicationPath = iota
	publicationDirect
	publicationRole
	publicationObserved
	publicationState
	publicationRate
	publicationDispatch
	publicationRefused
	publicationKeep
	publicationWebhook
)

type causeKind uint8

const (
	causeSelf causeKind = iota
	causeMessage
	causeWebhook
	causeKeepClaim
	causeChurn
	causePeriodic
)

type publicationCause struct {
	kind  causeKind
	index int
}

type resolvedPublication struct {
	path          publicationPath
	subject       string
	sender        string
	target        string
	identity      string
	payload       string
	sequence      int64
	recipientKind string
	cause         publicationCause
}

type resolvedSchedule struct {
	messages           []resolvedPublication
	sessionTopics      map[int][]string
	registrationTopics [][]string
	serviceFilters     map[int][]string
	roleSends          []resolvedPublication
	profile            *peakConstruction
}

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

func physicalRecipientIDs(message ProfileMessage, kind string) []int {
	var ids []int
	for _, group := range message.Recipients {
		if group.Kind == kind {
			ids = append(ids, group.IDs...)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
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

func physicalTopics(required []string, count int) []string {
	topics := make([]string, 0, count)
	topics = append(topics, required...)
	for n := 0; len(topics) < count; n++ {
		topics = append(topics, scheduleTopic(n))
	}
	return topics
}

func physicalSubjectFamily(subject string) string { return eventline.SubjectFamily(subject) }

func (s Schedule) physicalRoles() []ProfileRole {
	roles := s.Roles
	if s.resolved != nil && s.resolved.profile != nil {
		roles = slices.Clone(roles)
		for _, keep := range s.resolved.profile.keeps {
			roles = append(roles, ProfileRole{ID: keep.role, Session: keep.holder})
		}
	}
	return roles
}
func (s Schedule) validateWebhookRetries(window time.Duration) error {
	originals := map[int]int{}
	for i, hook := range s.Webhooks {
		if hook.recipe == nil {
			continue
		}
		if hook.At < 0 || hook.At >= s.Duration {
			return fmt.Errorf("physical schedule: webhook %d is outside its phase", i)
		}
		serial := hook.recipe.serial
		if serial <= 0 {
			return fmt.Errorf("physical schedule: webhook %d has no stable identity", i)
		}
		if _, duplicate := originals[serial]; duplicate {
			return fmt.Errorf("physical schedule: duplicate webhook identity %d", serial)
		}
		originals[serial] = i
	}
	counts := map[int]int{}
	for i, hook := range s.Webhooks {
		recipe := hook.recipe
		if recipe == nil {
			continue
		}
		if recipe.retryOf == 0 {
			if recipe.retries < 0 || recipe.retries > 3 {
				return fmt.Errorf("physical schedule: webhook %d has an invalid retry count", i)
			}
			if recipe.retries > 0 && (hook.Route != "slack" || hook.Event != "event_callback" || !recipe.notifying) {
				return fmt.Errorf("physical schedule: webhook %d cannot be a Slack retry source", i)
			}
			if hook.Route == "slack" && !recipe.notifying {
				return fmt.Errorf("physical schedule: Slack callback %d has no original", i)
			}
			continue
		}
		index, found := originals[recipe.retryOf]
		if !found || index == i {
			return fmt.Errorf("physical schedule: webhook %d has a dangling or cyclic retry source", i)
		}
		original := s.Webhooks[index]
		if hook.Route != "slack" || original.Route != "slack" || hook.Event != "event_callback" || original.Event != hook.Event || recipe.notifying || recipe.retries != 0 {
			return fmt.Errorf("physical schedule: webhook %d is not a Slack retry of an original callback", i)
		}
		if !original.recipe.notifying || original.recipe.retryOf != 0 || original.recipe.target != recipe.target || original.recipe.action != recipe.action {
			return fmt.Errorf("physical schedule: webhook %d changes its original callback identity", i)
		}
		if original.At >= hook.At || hook.At-original.At >= window {
			return fmt.Errorf("physical schedule: webhook %d is not after its original inside the duplicate window", i)
		}
		if s.resolved.profile != nil {
			ramp := s.resolved.profile.ramp
			if (original.At < ramp) != (hook.At < ramp) {
				return fmt.Errorf("physical schedule: webhook %d crosses its original's phase", i)
			}
		}
		counts[recipe.retryOf]++
	}
	for i, hook := range s.Webhooks {
		if hook.recipe != nil && counts[hook.recipe.serial] != hook.recipe.retries {
			return fmt.Errorf("physical schedule: webhook %d retry count does not match its original", i)
		}
	}
	return nil
}

func (s Schedule) validatePhysical() error {
	r := s.resolved
	if r == nil {
		return errors.New("physical schedule: no resolved construction; resolve subjects, follows, reader filters and API actions before execution")
	}
	if s.Seed == 0 || s.Duration <= 0 {
		return errors.New("physical schedule: seed and positive duration are required")
	}
	if len(r.messages) != len(s.Messages) || len(r.registrationTopics) != len(s.Registrations) || len(r.roleSends) != len(s.RoleSends) {
		return errors.New("physical schedule: resolved publications, registrations or role sends do not match their schedule")
	}
	if err := s.validateWebhookRetries(contracts.DeliveryDuplicateWindow); err != nil {
		return err
	}
	sessions := map[string]bool{}
	rolesBySession := map[string][]string{}
	roles := map[string]string{}
	for _, role := range s.physicalRoles() {
		holder, name := scheduleSessionID(role.Session), scheduleRoleID(role.ID)
		if _, duplicate := roles[name]; duplicate {
			return fmt.Errorf("physical schedule: duplicate role %s", name)
		}
		roles[name] = holder
		rolesBySession[holder] = append(rolesBySession[holder], name)
	}
	privateTopics := map[string]bool{}
	checkTopics := func(id string, topics []string, count int) error {
		if len(topics) != count {
			return fmt.Errorf("physical schedule: %s follows %d topics, want %d explicit topics", id, len(topics), count)
		}
		seen := map[string]bool{}
		for _, topic := range topics {
			if seen[topic] {
				return fmt.Errorf("physical schedule: %s repeats topic %s", id, topic)
			}
			seen[topic] = true
			private, checked := privateTopics[topic]
			if !checked {
				if err := bus.CheckFilterSubject(topic); err != nil {
					return fmt.Errorf("physical schedule: %s topic: %w", id, err)
				}
				private = bus.OverlapsPrivateStreamSubject(topic)
				privateTopics[topic] = private
			}
			if private && bus.ReachesPrivateStreamSubject(id, topic, rolesBySession[id]) {
				return fmt.Errorf("physical schedule: %s cannot follow private topic %s", id, topic)
			}
		}
		return nil
	}
	for _, session := range s.Sessions {
		id := scheduleSessionID(session.ID)
		if sessions[id] || session.ID < 0 {
			return fmt.Errorf("physical schedule: duplicate or negative session %d", session.ID)
		}
		sessions[id] = true
		topics, found := r.sessionTopics[session.ID]
		if !found {
			return fmt.Errorf("physical schedule: session %d has no explicit follows", session.ID)
		}
		if err := checkTopics(id, topics, session.Topics); err != nil {
			return err
		}
	}
	for name, holder := range roles {
		if !sessions[holder] {
			return fmt.Errorf("physical schedule: role %s holder %s is absent", name, holder)
		}
	}
	for i, registration := range s.Registrations {
		id := scheduleSessionID(registration.Session)
		if !sessions[id] {
			return fmt.Errorf("physical schedule: registration %d has no session", i)
		}
		if err := checkTopics(id, r.registrationTopics[i], registration.Topics); err != nil {
			return err
		}
	}
	for _, churn := range s.Churn {
		if !sessions[scheduleSessionID(churn.Session)] {
			return fmt.Errorf("physical schedule: churn session %d is absent", churn.Session)
		}
	}
	for id, filters := range r.serviceFilters {
		if id < 0 || len(filters) == 0 {
			return fmt.Errorf("physical schedule: service %d needs explicit filters", id)
		}
		for _, filter := range filters {
			if err := bus.CheckFilterSubject(filter); err != nil {
				return fmt.Errorf("physical schedule: service %d filter: %w", id, err)
			}
		}
	}
	if r.profile != nil {
		for id, reader := range r.profile.serviceReaders {
			if reader.role < 0 || reader.role >= len(r.profile.serviceRoles) || reader.replica < 0 ||
				!slices.Equal(r.serviceFilters[id], r.profile.serviceRoles[reader.role].filters) {
				return fmt.Errorf("physical schedule: service reader %d has no matching role and replica", id)
			}
		}
	}
	checkPublication := func(publication resolvedPublication, family string) error {
		if publication.subject == "" || len(publication.subject) > contracts.SubjectMaxBytes || strings.ContainsAny(publication.subject, "*> \t\r\n") || eventline.SubjectFamily(publication.subject) != family {
			return fmt.Errorf("physical schedule: subject %q is not a concrete %s-family subject", publication.subject, family)
		}
		if publication.sender != "" && !sessions[publication.sender] {
			return fmt.Errorf("physical schedule: sender %s is absent", publication.sender)
		}
		switch publication.path {
		case publicationTopic:
			if strings.HasPrefix(publication.subject, contracts.RoleTopicPrefix) {
				return errors.New("physical schedule: role subjects require an explicit role API action")
			}
		case publicationDirect:
			if !sessions[publication.target] || publication.subject != contracts.LegacyAgentSubject(publication.target) {
				return errors.New("physical schedule: direct target does not own its stored subject")
			}
		case publicationRole:
			holder := roles[publication.target]
			if holder == "" || publication.subject != contracts.LegacyAgentSubject(holder) || publication.sender == holder {
				return errors.New("physical schedule: a role store needs its holder's agent subject and a sender other than its holder")
			}
		case publicationObserved, publicationState, publicationRate, publicationDispatch, publicationRefused, publicationKeep, publicationWebhook:
			if r.profile == nil {
				return errors.New("physical schedule: causal publication has no executable source")
			}
		default:
			return errors.New("physical schedule: unknown publication path")
		}
		return nil
	}
	for i, publication := range r.messages {
		message := s.Messages[i]
		if err := checkPublication(publication, message.Family); err != nil {
			return fmt.Errorf("message %d: %w", i, err)
		}
		if r.profile != nil {
			cause := publication.cause
			switch cause.kind {
			case causeSelf:
				if publication.path == publicationObserved || publication.path == publicationWebhook {
					return fmt.Errorf("physical schedule: effect %d has no producing action", i)
				}
			case causeMessage:
				if cause.index < 0 || cause.index >= len(s.Messages) || r.messages[cause.index].cause.kind != causeSelf ||
					s.Messages[cause.index].At > message.At {
					return fmt.Errorf("physical schedule: effect %d has no earlier message action", i)
				}
			case causeWebhook:
				if cause.index < 0 || cause.index >= len(s.Webhooks) || s.Webhooks[cause.index].At > message.At ||
					s.Webhooks[cause.index].recipe == nil || !s.Webhooks[cause.index].recipe.notifying {
					return fmt.Errorf("physical schedule: effect %d has no notifying webhook", i)
				}
			case causeKeepClaim:
				if cause.index < 0 || cause.index >= len(r.profile.keeps) || r.profile.keeps[cause.index].claimAt > message.At {
					return fmt.Errorf("physical schedule: effect %d has no earlier keep claim", i)
				}
			case causeChurn:
				if cause.index < 0 || cause.index >= len(s.Churn) || s.Churn[cause.index].At > message.At {
					return fmt.Errorf("physical schedule: effect %d has no earlier session end", i)
				}
			case causePeriodic:
				if publication.path != publicationObserved {
					return fmt.Errorf("physical schedule: periodic effect %d is an authored publication", i)
				}
			default:
				return fmt.Errorf("physical schedule: effect %d has unknown cause", i)
			}
		}
		seen := map[string]map[int]bool{}
		for _, group := range message.Recipients {
			if !slices.Contains(profileRecipientKinds[:], group.Kind) {
				return fmt.Errorf("physical schedule: message %d unknown recipient kind %q", i, group.Kind)
			}
			if seen[group.Kind] == nil {
				seen[group.Kind] = map[int]bool{}
			}
			for _, id := range group.IDs {
				if seen[group.Kind][id] {
					return fmt.Errorf("physical schedule: message %d repeats %s recipient %d", i, group.Kind, id)
				}
				seen[group.Kind][id] = true
				if group.Kind == RecipientSession && !sessions[scheduleSessionID(id)] || group.Kind == RecipientRole && roles[scheduleRoleID(id)] == "" || group.Kind == RecipientServiceDurable && len(r.serviceFilters[id]) == 0 {
					return fmt.Errorf("physical schedule: message %d names absent %s recipient %d", i, group.Kind, id)
				}
			}
		}
	}
	for i, publication := range r.roleSends {
		if publication.path != publicationRole || publication.target != scheduleRoleID(s.RoleSends[i].Role) {
			return fmt.Errorf("physical schedule: role send %d does not match its API action", i)
		}
		if err := checkPublication(publication, "agent"); err != nil {
			return fmt.Errorf("role send %d: %w", i, err)
		}
	}
	return s.walkPhysical(func(message, roleSend int, _ time.Duration, _ resolvedPublication, eligible EligibleResult) error {
		if roleSend >= 0 {
			if eligible.ByKind[RecipientRole] != 1 {
				return fmt.Errorf("physical schedule: role send %d has no eligible holder", roleSend)
			}
			return nil
		}
		for _, kind := range recipientKinds {
			var expected []string
			for _, id := range physicalRecipientIDs(s.Messages[message], kind) {
				switch kind {
				case RecipientSession:
					expected = append(expected, scheduleSessionID(id))
				case RecipientRole:
					expected = append(expected, roles[scheduleRoleID(id)])
				case RecipientServiceDurable:
					expected = append(expected, serviceDurableName(id))
				}
			}
			var actual []string
			for _, recipient := range eligible.Recipients {
				if recipient.Kind == kind {
					actual = append(actual, recipient.ID)
				}
			}
			slices.Sort(expected)
			slices.Sort(actual)
			if !slices.Equal(expected, actual) {
				return fmt.Errorf("physical schedule: message %d realizes %s recipients %v, not planned %v", message, kind, actual, expected)
			}
		}
		return nil
	})
}

func (s Schedule) walkPhysical(visit func(message, roleSend int, at time.Duration, publication resolvedPublication, eligible EligibleResult) error) error {
	type action struct {
		at                                    time.Duration
		message, roleSend, registration, keep int
	}
	actions := make([]action, 0, len(s.Messages)+len(s.RoleSends)+len(s.Registrations))
	for i, registration := range s.Registrations {
		actions = append(actions, action{at: registration.At, message: -1, roleSend: -1, registration: i, keep: -1})
	}
	for i, message := range s.Messages {
		actions = append(actions, action{at: message.At, message: i, roleSend: -1, registration: -1, keep: -1})
	}
	for i, send := range s.RoleSends {
		actions = append(actions, action{at: send.At, message: -1, roleSend: i, registration: -1, keep: -1})
	}
	if s.resolved.profile != nil {
		for i, keep := range s.resolved.profile.keeps {
			actions = append(actions, action{at: keep.claimAt, message: -1, roleSend: -1, registration: -1, keep: i})
		}
	}
	slices.SortStableFunc(actions, func(a, b action) int { return cmp.Compare(a.at, b.at) })
	ledger := NewRecipientLedger()
	for _, session := range s.Sessions {
		ledger.PutSession(SessionRecord{SessionID: scheduleSessionID(session.ID), Topics: s.resolved.sessionTopics[session.ID], State: SessionLive, ValidRow: true})
	}
	for _, role := range s.Roles {
		ledger.PutRole(RoleRecord{Role: scheduleRoleID(role.ID), HolderSessionID: scheduleSessionID(role.Session)})
	}
	exactServices, wildcardServices := map[string][]int{}, map[string][]int{}
	for id, filters := range s.resolved.serviceFilters {
		for _, filter := range filters {
			index := exactServices
			if strings.ContainsAny(filter, "*>") {
				index = wildcardServices
			}
			index[filter] = append(index[filter], id)
		}
	}
	services := map[string][]int{}
	for _, action := range actions {
		if action.at < 0 || action.at >= s.Duration {
			return errors.New("physical schedule: operation outside duration")
		}
		if action.keep >= 0 {
			keep := s.resolved.profile.keeps[action.keep]
			ledger.PutRole(RoleRecord{Role: scheduleRoleID(keep.role), HolderSessionID: scheduleSessionID(keep.holder)})
			ledger.PutSession(SessionRecord{SessionID: scheduleSessionID(keep.holder), Topics: keep.afterTopics, State: SessionLive, ValidRow: true})
			continue
		}
		if action.registration >= 0 {
			registration := s.Registrations[action.registration]
			ledger.PutSession(SessionRecord{SessionID: scheduleSessionID(registration.Session),
				Topics: s.resolved.registrationTopics[action.registration], State: SessionLive, ValidRow: true})
			continue
		}
		var publication resolvedPublication
		if action.message >= 0 {
			publication = s.resolved.messages[action.message]
		} else {
			publication = s.resolved.roleSends[action.roleSend]
		}
		stored := StoredMessage{Subject: publication.subject, SenderSession: publication.sender, RecipientKind: publication.recipientKind}
		if publication.path == publicationRole {
			stored.RecipientKind = RecipientRole
		}
		eligible := ledger.EligibleRecipients(stored)
		readers, found := services[publication.subject]
		if !found {
			readers = slices.Clone(exactServices[publication.subject])
			for filter, ids := range wildcardServices {
				if subjectMatches(filter, publication.subject) {
					readers = append(readers, ids...)
				}
			}
			readers = slices.Compact(slices.Sorted(slices.Values(readers)))
			services[publication.subject] = readers
		}
		for _, id := range readers {
			eligible.add(RecipientServiceDurable, serviceDurableName(id))
		}
		if err := visit(action.message, action.roleSend, action.at, publication, eligible); err != nil {
			return err
		}
	}
	return nil
}

func (s Schedule) physicalOffered() OfferedMeasures {
	result := s.measurePlanned()
	result.StoredPerSByFamily, result.RecipientsPerMessageByKind = map[string]float64{}, map[string]float64{}
	result.Burst, result.RoleSendsPerS = 0, 0
	minutes, stores := map[time.Duration]int{}, 0
	err := s.walkPhysical(func(_, _ int, at time.Duration, publication resolvedPublication, eligible EligibleResult) error {
		stores++
		result.StoredPerSByFamily[eventline.SubjectFamily(publication.subject)]++
		minutes[at/time.Minute]++
		result.Burst = max(result.Burst, float64(minutes[at/time.Minute]))
		if publication.path == publicationRole || publication.path == publicationKeep || publication.path == publicationRefused {
			result.RoleSendsPerS++
		}
		for kind, count := range eligible.ByKind {
			result.RecipientsPerMessageByKind[kind] += float64(count)
		}
		return nil
	})
	if err != nil || s.Duration <= 0 {
		return OfferedMeasures{}
	}
	for family := range result.StoredPerSByFamily {
		result.StoredPerSByFamily[family] /= s.Duration.Seconds()
	}
	if stores > 0 {
		for kind := range result.RecipientsPerMessageByKind {
			result.RecipientsPerMessageByKind[kind] /= float64(stores)
		}
	}
	if s.resolved.profile != nil {
		profile := s.resolved.profile
		result.RoleSendsPerS += float64(len(profile.connected))
		for _, keep := range profile.keeps {
			result.RolesHeld += float64(s.Duration-keep.claimAt) / float64(s.Duration)
		}
		if len(s.Churn) > 0 {
			registrations := result.RegistrationsPerS * s.Duration.Seconds()
			totalTopics := result.TopicsPerSession * registrations
			for _, churn := range s.Churn {
				for _, session := range s.Sessions {
					if session.ID == churn.Session {
						totalTopics += float64(session.Topics)
						break
					}
				}
			}
			registrations += float64(len(s.Churn))
			result.RegistrationsPerS, result.TopicsPerSession = registrations/s.Duration.Seconds(), totalTopics/registrations
		}
	}
	result.RoleSendsPerS /= s.Duration.Seconds()
	return result
}

func (s Schedule) roleSendMessage(i int) ProfileMessage {
	publication := s.resolved.roleSends[i]
	message := ProfileMessage{At: s.RoleSends[i].At, Family: "agent",
		Recipients: []ProfileRecipients{{Kind: RecipientRole, IDs: []int{s.RoleSends[i].Role}}}}
	for _, id := range slices.Sorted(maps.Keys(s.resolved.serviceFilters)) {
		if serviceFilterMatches(s.resolved.serviceFilters[id], publication.subject) {
			message.Recipients = append(message.Recipients, ProfileRecipients{Kind: RecipientServiceDurable, IDs: []int{id}})
		}
	}
	return message
}

func physicalRoleSender(sessions []ProfileSession, holder int) (string, error) {
	for _, session := range sessions {
		if session.ID != holder {
			return scheduleSessionID(session.ID), nil
		}
	}
	return "", fmt.Errorf("physical schedule: a role send needs a sender other than its holder, session %d", holder)
}

func buildPhysicalSchedule(schedule Schedule, ramp time.Duration) (Schedule, error) {
	sessionCounts, serviceCounts := make([]int, len(schedule.Messages)), make([]int, len(schedule.Messages))
	roleTargets := map[int]int{}
	for _, window := range [...]struct {
		stream      string
		from, until time.Duration
	}{{"ramp/physical", 0, ramp}, {"physical", ramp, schedule.Duration}} {
		var agents, followable, private, roles []int
		sessionPool, servicePool := map[int]int{}, map[int]int{}
		roleStores := 0
		for i, message := range schedule.Messages {
			if message.At < window.from || message.At >= window.until {
				continue
			}
			sessionPool[len(physicalRecipientIDs(message, RecipientSession))]++
			servicePool[len(physicalRecipientIDs(message, RecipientServiceDurable))]++
			holders := len(physicalRecipientIDs(message, RecipientRole))
			if holders > 1 {
				return Schedule{}, fmt.Errorf("physical schedule: a store asks for %d role recipients; one role copy has one holder", holders)
			}
			roleStores += holders
			switch {
			case message.Family == "agent":
				agents = append(agents, i)
			case bus.OverlapsPrivateStreamSubject(physicalFamilySubject(message.Family, "construction")):
				private = append(private, i)
			default:
				followable = append(followable, i)
			}
		}
		for _, send := range schedule.RoleSends {
			if send.At >= window.from && send.At < window.until {
				roles = append(roles, send.Role)
			}
		}
		if roleStores > len(agents) || len(roles) > len(agents) {
			return Schedule{}, fmt.Errorf("physical schedule: %d role-recipient stores and %d role sends in [%s,%s) need that many agent-family stores, but it plans %d", roleStores, len(roles), window.from, window.until, len(agents))
		}
		if roleStores != len(roles) {
			return Schedule{}, fmt.Errorf("physical schedule: [%s,%s) draws %d role-recipient stores but %d role sends; each role store is one role send", window.from, window.until, roleStores, len(roles))
		}
		rng := profileRNG(schedule.Seed, window.stream)
		shuffle := func(ids []int) { rng.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] }) }
		shuffle(agents)
		shuffle(followable)
		for k, role := range roles {
			roleTargets[agents[k]] = role
		}
		direct := min(len(agents)-len(roles), sessionPool[1])
		unfollowed := len(private) + len(agents) - direct
		if sessionPool[0] < unfollowed {
			return Schedule{}, fmt.Errorf("physical schedule: %d stores in [%s,%s) can have no session recipient, but it draws %d such stores", unfollowed, window.from, window.until, sessionPool[0])
		}
		sessionPool[0] -= unfollowed
		sessionPool[1] -= direct
		for _, i := range agents[len(roles) : len(roles)+direct] {
			sessionCounts[i] = 1
		}
		next := 0
		for _, count := range slices.Sorted(maps.Keys(sessionPool)) {
			for range sessionPool[count] {
				sessionCounts[followable[next]] = count
				next++
			}
		}
		if len(agents) > 0 {
			agentReaders := -1
			for _, count := range slices.Sorted(maps.Keys(servicePool)) {
				if servicePool[count] >= len(agents) && (agentReaders < 0 || servicePool[count] > servicePool[agentReaders]) {
					agentReaders = count
				}
			}
			if agentReaders < 0 {
				return Schedule{}, fmt.Errorf("physical schedule: the %d agent stores in [%s,%s) need one service-reader count, and none is drawn that often", len(agents), window.from, window.until)
			}
			servicePool[agentReaders] -= len(agents)
			for _, i := range agents {
				serviceCounts[i] = agentReaders
			}
		}
		others := append(private, followable...)
		shuffle(others)
		next = 0
		for _, count := range slices.Sorted(maps.Keys(servicePool)) {
			for range servicePool[count] {
				serviceCounts[others[next]] = count
				next++
			}
		}
	}
	audiences := map[string][]int{}
	for i, message := range schedule.Messages {
		var recipients []ProfileRecipients
		if serviceCounts[i] > 0 {
			readers := make([]int, serviceCounts[i])
			for id := range readers {
				readers[id] = id
			}
			recipients = append(recipients, ProfileRecipients{Kind: RecipientServiceDurable, IDs: readers})
		}
		switch role, found := roleTargets[i]; {
		case found:
			recipients = append(recipients, ProfileRecipients{Kind: RecipientRole, IDs: []int{role}})
		case sessionCounts[i] == 0:
		case message.Family == "agent":
			recipients = append(recipients, ProfileRecipients{Kind: RecipientSession, IDs: []int{schedule.Sessions[i%len(schedule.Sessions)].ID}})
		default:
			key := fmt.Sprintf("%s/%d/%d", message.Family, sessionCounts[i], serviceCounts[i])
			audiences[key] = append(audiences[key], i)
		}
		schedule.Messages[i].Recipients = recipients
	}
	capacity := map[int]int{}
	for _, session := range schedule.Sessions {
		capacity[session.ID] = session.Topics
	}
	for _, registration := range schedule.Registrations {
		capacity[registration.Session] = min(capacity[registration.Session], registration.Topics)
	}
	for _, key := range slices.Sorted(maps.Keys(audiences)) {
		indices := audiences[key]
		count := sessionCounts[indices[0]]
		ids := slices.SortedFunc(maps.Keys(capacity), func(a, b int) int {
			return cmp.Or(cmp.Compare(capacity[b], capacity[a]), cmp.Compare(a, b))
		})
		if count > len(ids) || capacity[ids[count-1]] == 0 {
			return Schedule{}, fmt.Errorf("physical schedule: audience %s needs %d sessions with a free topic slot", key, count)
		}
		ids = slices.Sorted(slices.Values(ids[:count]))
		for _, id := range ids {
			capacity[id]--
		}
		for _, i := range indices {
			schedule.Messages[i].Recipients = append(schedule.Messages[i].Recipients, ProfileRecipients{Kind: RecipientSession, IDs: ids})
		}
	}
	schedule.RoleSends = nil
	return resolvePhysicalSchedule(schedule)
}
