package natsgrant

import (
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natslevel"
	"github.com/sjawhar/envoy/topology"
)

const (
	envoyLane = bus.NotificationTopicPrefix + "envoy."
	jetStream = "$JS."
)

// levelOnePrivateWakes are subjects that no program publishes or reads. The record of login level 1
// denies them, and a release answers at a level only while it keeps each of the level's denies
// (natslevel.MayOffer).
var levelOnePrivateWakes = contracts.PrivateSubject("*", contracts.LegionWakeSubject("*"))

// levelFourRoleBarrier is the barrier of role mail in one stream, which no program publishes or reads: each
// stream has a barrier of its own (RoleMailBarriers). The record of login level 4 denies it.
const levelFourRoleBarrier = native.RoleMailboxPrefix + "hold.barrier"

// levelFourWaitingItems are subjects that no program publishes or reads. The record of login level 4
// denies them, and a release answers at a level only while it keeps each of the level's denies
// (natslevel.MayOffer).
const levelFourWaitingItems = kvSubjects + "envoy_waiting_items.>"

// levelFourPrivacyAnswer are subjects that no program publishes or reads. The record of login level 4
// denies them, and a release answers at a level only while it keeps each of the level's denies
// (natslevel.MayOffer).
const levelFourPrivacyAnswer = kvSubjects + "envoy_privacy_answer.>"

// levelOneControl, levelFourCatchupControl and levelFourFanoutControl are subjects that no program
// publishes or reads. The record of login level 1 denies the first, and that of level 4 the other
// two, each to every login but the kinds that the record exempts, and a release answers at a level
// only while it keeps each of the level's denies (natslevel.MayOffer).
const (
	levelOneControl         = envoyLane + "control.>"
	levelFourCatchupControl = envoyLane + "control.catchup.>"
	levelFourFanoutControl  = envoyLane + "control.fanout.>"
)

const (
	writerBrokerWake    = "kind:" + KindBrokerWake
	writerCatchupStore  = "kind:" + KindCatchupStore
	writerFanout        = "kind:" + KindFanout
	writerRoleStorage   = "kind:" + KindRoleStorage
	writerRoleMove      = "kind:" + KindRoleMove
	writerSessionMove   = "kind:" + KindSessionMove
	writerStoreOperator = "OperatorHeldIn"
)

const roleCutoffs = "cutoff.>"

var writerHeldOperator = operatorBuilder(OperatorPhaseHeld)

func operatorBuilder(phase OperatorPhase) string { return "Operator(" + string(phase) + ")" }

// ProtectedFamily is a set of subjects that only its Writers publish. Capture is the pattern a store
// captures it by, or the family's own pattern where no store does. A writer is a Builders entry's
// name, a hub's static user as static:<user>, or a service kind as kind:<kind>, with or without a
// grant in Builders. Level is the login level from which each login service holds the family's deny
// (natslevel.FirstDeny).
type ProtectedFamily struct {
	Capture string
	Writers []string
	Level   int
}

// A family's deny covers its capture and can be wider. An unheard family holds a list of a
// session's rights, so a grant that subscribes to every notification is refused it live too.
type protectedFamily struct {
	ProtectedFamily
	deny    string
	unheard bool
}

func protectedFamilies() []protectedFamily {
	family := func(pattern string, writers ...string) protectedFamily {
		return protectedFamily{ProtectedFamily: ProtectedFamily{Capture: pattern, Writers: writers}, deny: pattern}
	}
	captured := func(capture, deny string, writers ...string) protectedFamily {
		return protectedFamily{ProtectedFamily: ProtectedFamily{Capture: capture, Writers: writers}, deny: deny}
	}
	sessionListenerWritten := func(pattern string, others ...string) protectedFamily {
		return family(pattern, slices.Concat(others, sessionListenerBuilders(), []string{"static:gke", "static:envoy-hub"})...)
	}
	listenerWritten := func(pattern string, others ...string) protectedFamily {
		return sessionListenerWritten(pattern, slices.Concat(others, []string{"Dispatch", "DispatchListener", "static:dispatch", "static:dispatch-stg"})...)
	}
	edge := []string{"Edge", "static:edge-a", "static:edge-b"}
	list := family(native.SessionListPrefix+">", writerCatchupStore)
	list.unheard = true
	refused := sessionListenerWritten(bus.RefusedMessageEndSubjectPrefix+">", edge...)
	refused.Capture = bus.RefusedMessageEndSubjectPrefix + "*"
	rows := []protectedFamily{
		family(strings.TrimSuffix(native.SessionMailboxPrefix, "session.")+">", writerRoleStorage, writerFanout, writerHeldOperator, writerStoreOperator, writerRoleMove),
		family(native.AgentInputCutSubject, writerHeldOperator, writerStoreOperator),
		family(native.ContextPrefix + ">"),
		captured(native.RetirePrefix+"*", native.RetirePrefix+">", writerFanout),
		list,
		captured(native.CopyFencePrefix+">", bus.FanoutTopicPrefix+">", writerFanout),
		family(bus.AuthorityTopicPrefix+">", writerFanout),
		family(native.DeadLetterPrefix+"*.*", writerCatchupStore),
		family(native.RoleDeadLetterPrefix + "*.*"),
		family(native.CatchupVisibilitySubject, writerCatchupStore),
		family(envoyLane+"catchup.witness", writerCatchupStore),
		family(bus.NotificationsHoldBarrier, writerHeldOperator, writerStoreOperator),
		family(envoyLane+"brokerwake.>", writerBrokerWake),
		family(envoyLane + "mark.owner.>"),
		family(envoyLane + "mark.*.*"),
		family(envoyLane + "ownerwake.>"),
		family(levelOneControl, writerCatchupStore, writerFanout),
		family(levelFourCatchupControl, writerCatchupStore),
		family(levelFourFanoutControl, writerFanout),
		family(bus.KeptTopicPrefix + "session.>"),
		family(bus.KeptDaemonPrefix+">", writerRoleStorage, writerRoleMove),
		family(bus.KeptTopicPrefix+roleCutoffs, writerRoleMove),
		listenerWritten(bus.KeptTopicPrefix + "fence.>"),
		listenerWritten(bus.KeptTopicPrefix+"role.>", writerRoleMove),
		listenerWritten(bus.KeptExpiredSubjectPrefix+">", writerRoleStorage, writerRoleMove),
		listenerWritten(bus.KeptTopicPrefix+"for.>", writerRoleMove),
		listenerWritten(bus.KeptRoleForSubjects(">")),
		listenerWritten(bus.KeptTopicPrefix+"cursor.>", writerRoleMove),
		listenerWritten(bus.KeptTopicPrefix+"for.*.cursor.>", writerRoleMove),
		family(bus.UnseenSessionSubject, "Dispatch", "static:dispatch", "static:dispatch-stg"),
		sessionListenerWritten(bus.SessionResumeSubjectPrefix+">", edge...),
		listenerWritten(bus.TakeoverSubjectPrefix + ">"),
		listenerWritten(bus.ExceptionTopicPrefix+contracts.AgentTopicPrefix+">", edge...),
		listenerWritten(bus.ExceptionTopicPrefix + bus.NotificationTopicPrefix + "team.>"),
		listenerWritten(bus.ExceptionTopicPrefix+contracts.RoleTopicPrefix+">", edge...),
		listenerWritten(bus.DeliverSubjectPrefix+">", edge...),
		family(bus.RelayReplyPrefix+">", edge...),
		listenerWritten(envoyLane+"notice.>", writerCatchupStore, writerRoleStorage, writerRoleMove),
		listenerWritten(topology.MarkedExpirySubject),
		sessionListenerWritten(topology.ControllerFeedReceiptSubjects),
		listenerWritten(bus.ControllerDeliveryPermits + ">"),
		listenerWritten(bus.ControllerDeliveryDuplicates + ">"),
		listenerWritten(bus.ControllerDeliveryServicePrefix + "*"),
		family(bus.ControllerDeliveryReplyPrefix+"*", "Dispatch", "static:dispatch", "static:dispatch-stg"),
		listenerWritten(bus.EdgeControllerClaimPrefix+"*.*", edge...),
		sessionListenerWritten(bus.EdgeControllerClaimReplyPrefix + ">"),
		listenerWritten(bus.ControllerFeedIntakePrefix+"*.*", edge...),
		family(bus.ControllerFeedIntakeAnswerPrefix+">", "Listener", "WebhookListener", "static:gke", "static:envoy-hub"),
		family(bus.ControllerProjectionOperatorPrefix+"*", "ControllerCutoverOperator"),
		family(bus.ControllerProjectionReplyPrefix+"*", "Dispatch", "static:dispatch", "static:dispatch-stg"),
		family(bus.HistoricalMailFloorSubject, "Dispatch", "static:dispatch", "static:dispatch-stg"),
		family(bus.HistoricalMailFloorReplyPrefix+"*", "Listener", "WebhookListener", "static:gke", "static:envoy-hub"),
		listenerWritten(bus.LegionWakeTopic, writerFanout, writerRoleStorage),
		listenerWritten(contracts.LegionWakeSubject("*"), writerFanout, writerRoleStorage),
		listenerWritten(levelOnePrivateWakes, writerFanout, writerRoleStorage),
		listenerWritten(bus.PrivateLegionWakeSubjects(), writerFanout, writerRoleStorage),
		family(contracts.LegionNoticeTopicPrefix+"*."+native.AgentInputSegment+"."+native.AgentInputVersion+".>", "WithinProjects(Daemon)"),
		family(contracts.GithubRateTopicPrefix+">", "Daemon", "WithinProjects(Daemon)", "Dispatch", "static:legion-daemon", "static:dispatch", "static:dispatch-stg"),
		refused,
		family(native.MailboxFencePrefix+">", writerFanout),
		family(bus.MailboxHoldBarrier, writerHeldOperator, writerStoreOperator),
		family(native.SessionMailboxPrefix+">", writerFanout),
		family(native.RoleMailboxPrefix+">", writerRoleStorage, writerRoleMove, writerHeldOperator, writerStoreOperator),
		family(native.RoleMailboxPrefix+"*.*.*.>", writerRoleStorage, writerRoleMove),
		family(native.RoleMailboxPrefix+"*."+roleCutoffs, writerRoleMove),
		family(levelFourRoleBarrier, writerHeldOperator, writerStoreOperator),
		family(native.RoleMailboxPrefix+"*.hold.barrier", writerHeldOperator, writerStoreOperator),
		sessionListenerWritten(kvSubjects+native.PresenceBucket+".>", append([]string{writerCatchupStore, writerHeldOperator, writerStoreOperator}, edge...)...),
		family(kvSubjects+native.PresenceBucket+"."+native.ReadServiceKey, writerCatchupStore, writerHeldOperator, writerStoreOperator),
		sessionListenerWritten(kvSubjects+native.PresenceBucket+"._listeners", append([]string{writerHeldOperator, writerStoreOperator}, edge...)...),
		sessionListenerWritten(levelFourWaitingItems, writerHeldOperator, writerStoreOperator),
		family(kvSubjects+"envoy_session_records.>", writerCatchupStore, writerHeldOperator, writerStoreOperator),
		family(kvSubjects+native.FanoutBucket+".>", writerFanout, writerHeldOperator, writerStoreOperator, operatorBuilder(OperatorPhasePrepare), operatorBuilder(OperatorPhaseReleased)),
		family(kvSubjects+topology.FanoutLivenessBucket+".>", writerFanout, writerHeldOperator, writerStoreOperator),
		family(kvSubjects+bus.RoleLeasesBucket+".>", writerRoleStorage, writerRoleMove, writerHeldOperator, writerStoreOperator),
		family(kvSubjects+bus.RoleLeasesBucket+"."+roleCutoffs, writerRoleMove),
		family(kvSubjects+bus.RoleClaimBucket+"."+roleCutoffs, writerRoleMove),
		family(kvSubjects+bus.RoleSuccessionBucket+".>", writerRoleStorage, writerRoleMove, writerHeldOperator, writerStoreOperator),
		family(kvSubjects+bus.RoleOutcomesBucket+".>", writerRoleStorage, writerRoleMove, writerHeldOperator, writerStoreOperator),
		family(kvSubjects+bus.RoleGroupsBucket+".>", writerRoleStorage, writerRoleMove, "Topology", writerHeldOperator, writerStoreOperator),
		family(kvSubjects+bus.RoleGroupsCopyBucket+".>", writerRoleStorage, writerRoleMove, "Topology", writerHeldOperator, writerStoreOperator),
		family(kvSubjects+bus.RoleGroupsBucket+".proof.pod_logins", writerRoleMove, writerHeldOperator, writerStoreOperator),
		family(kvSubjects+native.TransfersBucket+".>", writerSessionMove, writerHeldOperator, writerStoreOperator),
		family(kvSubjects+bus.PrivateProjectsBucket+".>", "Dispatch", writerHeldOperator, writerStoreOperator),
		family(levelFourPrivacyAnswer, "Dispatch", "Topology", writerHeldOperator, writerStoreOperator),
	}
	for _, keys := range fanoutServiceKeys() {
		rows = append(rows, family(kvSubjects+native.FanoutBucket+"."+keys, writerFanout, writerHeldOperator, writerStoreOperator))
	}
	stores := holdMarkedBuckets()
	for _, row := range rows {
		bucket, whole := strings.CutSuffix(strings.TrimPrefix(row.deny, kvSubjects), ".>")
		if whole && strings.HasPrefix(row.deny, kvSubjects) && !strings.Contains(bucket, ".") && !slices.Contains(stores, bucket) {
			stores = append(stores, bucket)
		}
	}
	for _, bucket := range stores {
		for _, suffix := range []string{"hold.barrier", "hold.barrier.*"} {
			key := kvSubjects + bucket + "." + suffix
			if slices.Contains(RoleLeaseKeys(), key) {
				continue
			}
			rows = append(rows, family(key, writerHeldOperator, writerStoreOperator))
		}
	}
	return rows
}

// sharedFamilies are built once, because the auth service reads them at each sign-in. Its readers share
// the rows and change none: a caller that needs rows of its own calls protectedFamilies.
var sharedFamilies = sync.OnceValue(protectedFamilies)

type subjectOverlap func(a, b string) bool

// fanoutServiceKeys are the keys of fan-out's store but sign.*, the note that the operator keeps there
// outside a hold too while each server leads in turn. No program writes mail.> or projects.>. The record of
// login level 4 denies them, and a release answers at a level only while it keeps each of the level's
// denies (natslevel.MayOffer).
func fanoutServiceKeys() []string {
	return []string{
		"newest.>", "behind.>", "place.>", "owner.>", "loss.>", "mail.>", "projects.>",
		bus.FanoutCheckpointKeyPrefix + ">", bus.FanoutReadinessKey,
	}
}

func ProtectedFamilies() []ProtectedFamily {
	rows := protectedFamilies()
	families := make([]ProtectedFamily, len(rows))
	for index, row := range rows {
		families[index] = row.ProtectedFamily
		families[index].Level, _ = natslevel.FirstDeny(row.deny)
	}
	return families
}

// holdMarkedBuckets are the stores that a hold marks, but for those whose keys are a family of their own.
func holdMarkedBuckets() []string {
	return append(bus.ListenerBuckets(), consumernames.SessionBucket, bus.ConsumerRepairsBucket, topology.WebhookRedeliveryBucket, contextRecordsBucket)
}

type FamilyGrant uint8

const (
	FamilyGrantNone FamilyGrant = iota
	FamilyGrantListener
	FamilyGrantHost
	FamilyGrantDispatch
	FamilyGrantDispatchListener
	FamilyGrantEdge
	FamilyGrantRoleStorage
	FamilyGrantRoleMove
	FamilyGrantCatchupStore
	FamilyGrantSessionMove
)

// The listener beside Dispatch, which signs in with Dispatch's grant or with DispatchListener, serves no
// session.
func sessionListenerBuilders() []string {
	return []string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost"}
}

// FamilyDeny is apart from ProtectedConsumers.Deny because it needs no inventory: a hub given none
// still renders these denies. It adds the deny of each family that p would publish otherwise.
func FamilyDeny(p Permissions, grant FamilyGrant) Permissions {
	return familyDeny(p, grant, SubjectsOverlap)
}

func familyDeny(p Permissions, grant FamilyGrant, overlap subjectOverlap) Permissions {
	name := ""
	switch grant {
	case FamilyGrantListener:
		name = "Listener"
	case FamilyGrantHost:
		name = "Host"
	case FamilyGrantDispatch:
		name = "Dispatch"
	case FamilyGrantDispatchListener:
		name = "DispatchListener"
	case FamilyGrantEdge:
		name = "Edge"
	case FamilyGrantRoleStorage:
		name = writerRoleStorage
	case FamilyGrantRoleMove:
		name = writerRoleMove
	case FamilyGrantCatchupStore:
		name = writerCatchupStore
	case FamilyGrantSessionMove:
		name = writerSessionMove
	}
	if name == "" {
		return p
	}
	p.PublishDeny = slices.Clone(p.PublishDeny)
	p.SubscribeDeny = slices.Clone(p.SubscribeDeny)
	// Most denies of a sign-in's grant are those of protected consumers. All of them lie under $JS., where no
	// family does, so they are left out here once and not compared again for each family.
	compared := p
	compared.PublishDeny = slices.DeleteFunc(slices.Clone(p.PublishDeny), func(deny string) bool { return strings.HasPrefix(deny, jetStream) })
	for _, family := range sharedFamilies() {
		if family.unheard && subscribes(p, family.deny) && !slices.Contains(p.SubscribeDeny, family.deny) {
			p.SubscribeDeny = append(p.SubscribeDeny, family.deny)
		}
		if slices.Contains(family.Writers, name) || passesFamily(compared, family.deny, overlap) {
			continue
		}
		compared.PublishDeny = append(compared.PublishDeny, family.deny)
		p.PublishDeny = append(p.PublishDeny, family.deny)
	}
	return p
}

func subscribes(p Permissions, subject string) bool {
	return len(p.Subscribe) == 0 || slices.ContainsFunc(p.Subscribe, func(entry string) bool {
		pattern, _, _ := strings.Cut(entry, " ")
		return SubjectsOverlap(pattern, subject)
	})
}

// Builder is one entry of Grants with the family denies that FamilyDeny adds where the grant leaves
// Envoy, by its builder's name without arguments, or as kind:<kind> for BrokerWake, Fanout,
// RoleStorage, RoleMove, CatchupStore and SessionMove, so that a family's writer keeps its name when its kind
// gets a grant. It lacks the protected-consumer denies (ProtectedConsumers.Deny), which come from a
// deployment's own lists. Each phase of Operator is an entry of its own, and so is each grant that a
// builder makes of another builder's grant, such as HeldAPI(Measure).
type Builder struct {
	Name  string
	Grant Permissions
}

func Builders() []Builder {
	grants, err := Grants("ses_fixture", []string{"fixture"}, []string{"FIXTURE"}, []string{"fixture"}, "fixture", "system:serviceaccount:fixture:daemon")
	if err != nil {
		panic("natsgrant: Builders' own input is refused: " + err.Error())
	}
	builders := make([]Builder, 0, len(grants))
	for label, grant := range grants {
		name, arguments, _ := strings.Cut(label, "(")
		if built, _, wraps := strings.Cut(arguments, "()"); wraps {
			name += "(" + built + ")"
		} else if name == "Operator" {
			name += "(" + arguments
		} else if name == "BrokerWake" {
			name = writerBrokerWake
		} else if name == "Fanout" {
			name = writerFanout
		} else if name == "RoleStorage" {
			name = writerRoleStorage
		} else if name == "RoleMove" {
			name = writerRoleMove
		} else if name == "CatchupStore" {
			name = writerCatchupStore
		} else if name == "SessionMove" {
			name = writerSessionMove
		}
		family := FamilyGrantNone
		switch {
		case name == "Host":
			family = FamilyGrantHost
		case name == "Dispatch":
			family = FamilyGrantDispatch
		case name == "DispatchListener":
			family = FamilyGrantDispatchListener
		case name == "Edge":
			family = FamilyGrantEdge
		case name == writerRoleStorage:
			family = FamilyGrantRoleStorage
		case name == writerRoleMove:
			family = FamilyGrantRoleMove
		case name == writerCatchupStore:
			family = FamilyGrantCatchupStore
		case name == writerSessionMove:
			family = FamilyGrantSessionMove
		case slices.Contains(sessionListenerBuilders(), name):
			family = FamilyGrantListener
		}
		builders = append(builders, Builder{Name: name, Grant: FamilyDeny(grant, family)})
	}
	slices.SortFunc(builders, func(a, b Builder) int { return strings.Compare(a.Name, b.Name) })
	return builders
}

// PassesFamily reports whether p publishes no subject of capture: none lies in p's publish allow and
// outside its publish deny. An empty allow admits every subject.
func PassesFamily(p Permissions, capture string) bool {
	return passesFamily(p, capture, SubjectsOverlap)
}

func passesFamily(p Permissions, capture string, overlap subjectOverlap) bool {
	allows := p.Publish
	if len(allows) == 0 {
		allows = []string{">"}
	}
	var denies []subjectPattern
	for _, deny := range p.PublishDeny {
		if overlap(deny, capture) {
			denies = append(denies, patternOf(deny))
		}
	}
	for _, allow := range allows {
		if overlap(allow, capture) && admitsSubject(patternOf(capture), patternOf(allow), denies) {
			return false
		}
	}
	return true
}

// subjectPattern is what is left of a NATS wildcard pattern once a subject's first tokens matched it.
// tail is a pattern whose > took a token, which matches whatever follows.
type subjectPattern struct {
	rest []string
	tail bool
}

func patternOf(subject string) subjectPattern {
	return subjectPattern{rest: strings.Split(subject, ".")}
}

func (s subjectPattern) ends() bool { return s.tail || len(s.rest) == 0 }

func (s subjectPattern) next(token string) (subjectPattern, bool) {
	switch {
	case s.tail:
		return s, true
	case len(s.rest) == 0:
		return subjectPattern{}, false
	case s.rest[0] == ">":
		return subjectPattern{tail: true}, true
	case s.rest[0] == "*" || s.rest[0] == token:
		return subjectPattern{rest: s.rest[1:]}, true
	}
	return subjectPattern{}, false
}

// admitsSubject searches for a subject that capture and allow match and no deny does, one token at a
// time. Several denies can cover a capture that none covers alone, so no pairwise comparison decides
// it. Every literal that decides a match at a position is tried there, and one token that is none of
// them stands for all others.
func admitsSubject(capture, allow subjectPattern, denies []subjectPattern) bool {
	if slices.ContainsFunc(denies, func(deny subjectPattern) bool { return deny.tail }) {
		return false
	}
	if capture.ends() && allow.ends() && !slices.ContainsFunc(denies, subjectPattern.ends) {
		return true
	}
	const other = " "
	tokens := []string{other}
	for _, pattern := range append([]subjectPattern{capture, allow}, denies...) {
		if len(pattern.rest) != 0 && pattern.rest[0] != "*" && pattern.rest[0] != ">" && !slices.Contains(tokens, pattern.rest[0]) {
			tokens = append(tokens, pattern.rest[0])
		}
	}
	for _, token := range tokens {
		captured, inCapture := capture.next(token)
		allowed, inAllow := allow.next(token)
		if !inCapture || !inAllow {
			continue
		}
		var left []subjectPattern
		for _, deny := range denies {
			if deny, matches := deny.next(token); matches {
				left = append(left, deny)
			}
		}
		if admitsSubject(captured, allowed, left) {
			return true
		}
	}
	return false
}

func DeniedFamilies(families []ProtectedFamily, builders []Builder) []string {
	denied := []string{}
	for _, family := range families {
		reached := slices.ContainsFunc(builders, func(builder Builder) bool {
			return !slices.Contains(family.Writers, builder.Name) && !PassesFamily(builder.Grant, family.Capture)
		})
		if !reached {
			denied = append(denied, family.Capture)
		}
	}
	return denied
}
