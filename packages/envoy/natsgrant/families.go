package natsgrant

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natslevel"
	"github.com/sjawhar/envoy/topology"
)

const envoyLane = bus.NotificationTopicPrefix + "envoy."

const (
	writerBrokerWake    = "kind:" + KindBrokerWake
	writerCatchupStore  = "kind:" + KindCatchupStore
	writerFanout        = "kind:" + KindFanout
	writerRoleStorage   = "kind:" + KindRoleStorage
	writerStoreOperator = "OperatorHeldIn"
)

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

// A family's deny covers its capture and can be wider. A hostOnly family is one that listeners and
// the listener beside Dispatch write, so only the user a host's sessions share is refused it. An
// unheard family holds a list of a session's rights, so a grant that subscribes to every
// notification is refused it live too.
type protectedFamily struct {
	ProtectedFamily
	deny     string
	hostOnly bool
	unheard  bool
}

func protectedFamilies() []protectedFamily {
	family := func(pattern string, writers ...string) protectedFamily {
		return protectedFamily{ProtectedFamily: ProtectedFamily{Capture: pattern, Writers: writers}, deny: pattern}
	}
	captured := func(capture, deny string, writers ...string) protectedFamily {
		return protectedFamily{ProtectedFamily: ProtectedFamily{Capture: capture, Writers: writers}, deny: deny}
	}
	listenerWritten := func(pattern string, before, after []string) protectedFamily {
		return protectedFamily{hostOnly: true, deny: pattern, ProtectedFamily: ProtectedFamily{Capture: pattern, Writers: slices.Concat(before,
			listenerFamilyBuilders(), after, []string{"static:gke", "static:envoy-hub", "static:dispatch", "static:dispatch-stg"})}}
	}
	mailboxes := strings.TrimSuffix(native.SessionMailboxPrefix, "session.") + ">"
	list := family(native.SessionListPrefix+">", writerCatchupStore)
	list.unheard = true
	return []protectedFamily{
		family(mailboxes, writerRoleStorage, writerFanout, writerHeldOperator, writerStoreOperator),
		captured(native.SessionMailboxPrefix+">", mailboxes, writerFanout),
		captured(native.MailboxFencePrefix+">", mailboxes, writerFanout),
		captured(bus.MailboxHoldBarrier, mailboxes, writerHeldOperator, writerStoreOperator),
		captured(native.RoleMailboxPrefix+">", mailboxes, writerRoleStorage, writerHeldOperator, writerStoreOperator),
		captured(bus.RoleMailboxHoldBarrier, mailboxes, writerHeldOperator, writerStoreOperator),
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
		family(topology.ControlPrefix+">", writerCatchupStore, writerFanout),
		family(bus.KeptTopicPrefix + "session.>"),
		family(bus.KeptDaemonPrefix+">", writerRoleStorage),
		listenerWritten(bus.KeptTopicPrefix+"fence.>", nil, nil),
		listenerWritten(envoyLane+"notice.>", []string{writerCatchupStore, writerRoleStorage}, nil),
		listenerWritten(topology.MarkedExpirySubject, nil, nil),
		listenerWritten(topology.ControllerFeedReceiptSubjects, nil, nil),
		listenerWritten(bus.ControllerDeliveryPermits+"*", nil, nil),
		listenerWritten(bus.ControllerDeliveryDuplicates+"*", nil, nil),
		listenerWritten(bus.ControllerDeliveryServicePrefix+"*", nil, nil),
		listenerWritten(bus.ControllerDeliveryReplyPrefix+"*", nil, nil),
		listenerWritten(bus.EdgeControllerClaimPrefix+"*.*", []string{"Edge"}, nil),
		listenerWritten(bus.EdgeControllerClaimReplyPrefix+">", nil, nil),
		listenerWritten(bus.ControllerFeedIntakePrefix+"*.*", []string{"Edge"}, nil),
		listenerWritten(bus.ControllerFeedIntakeAnswerPrefix+">", nil, nil),
		family(bus.ControllerProjectionOperatorPrefix+"*", "ControllerCutoverOperator"),
		listenerWritten(contracts.LegionWakeSubject("*"), nil, []string{writerFanout, writerRoleStorage}),
		listenerWritten(bus.PrivateLegionWakeSubjects(), nil, []string{writerFanout, writerRoleStorage}),
		family(kvSubjects+bus.RoleLeasesBucket+".>", writerRoleStorage, writerHeldOperator, writerStoreOperator),
		family(kvSubjects+bus.RoleSuccessionBucket+".>", writerRoleStorage),
		family(kvSubjects+bus.RoleGroupsBucket+".>", writerRoleStorage),
		family(kvSubjects+bus.RoleOutcomesBucket+".>", writerRoleStorage),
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

type FamilyGrant uint8

const (
	FamilyGrantNone FamilyGrant = iota
	FamilyGrantListener
	FamilyGrantHost
)

func listenerFamilyBuilders() []string {
	return []string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost", "Dispatch", "DispatchListener"}
}

// FamilyDeny is apart from ProtectedConsumers.Deny because it needs no inventory: a hub given none
// still renders these denies. It adds the deny of each family that p would publish otherwise.
func FamilyDeny(p Permissions, grant FamilyGrant) Permissions {
	if grant != FamilyGrantListener && grant != FamilyGrantHost {
		return p
	}
	p.PublishDeny = slices.Clone(p.PublishDeny)
	p.SubscribeDeny = slices.Clone(p.SubscribeDeny)
	for _, family := range protectedFamilies() {
		if family.unheard && subscribes(p, family.deny) && !slices.Contains(p.SubscribeDeny, family.deny) {
			p.SubscribeDeny = append(p.SubscribeDeny, family.deny)
		}
		if family.hostOnly && grant != FamilyGrantHost || PassesFamily(p, family.deny) {
			continue
		}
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
// Envoy, by its builder's name without arguments, or as kind:<kind> for BrokerWake, CatchupStore and
// RoleStorage, so that a family's writer keeps its name when its kind gets a grant. It lacks the
// protected-consumer denies (ProtectedConsumers.Deny), which come from a deployment's own lists. Each
// phase of Operator is an entry of its own, and so is each grant that a builder makes of another
// builder's grant, such as HeldAPI(Measure).
type Builder struct {
	Name  string
	Grant Permissions
}

func Builders() []Builder {
	grants, err := Grants("ses_fixture", []string{"fixture"}, []string{"FIXTURE"}, []string{"fixture"}, "system:serviceaccount:fixture:daemon")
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
		} else if name == "RoleStorage" {
			name = writerRoleStorage
		} else if name == "CatchupStore" {
			name = writerCatchupStore
		}
		family := FamilyGrantNone
		switch {
		case name == "Host":
			family = FamilyGrantHost
		case slices.Contains(listenerFamilyBuilders(), name):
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
	allows := p.Publish
	if len(allows) == 0 {
		allows = []string{">"}
	}
	var denies []subjectPattern
	for _, deny := range p.PublishDeny {
		if SubjectsOverlap(deny, capture) {
			denies = append(denies, patternOf(deny))
		}
	}
	for _, allow := range allows {
		if SubjectsOverlap(allow, capture) && admitsSubject(patternOf(capture), patternOf(allow), denies) {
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
