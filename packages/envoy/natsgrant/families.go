package natsgrant

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const envoyLane = bus.NotificationTopicPrefix + "envoy."

const (
	writerBrokerWake     = "kind:broker-wake"
	writerCatchupStore   = "kind:catchup-store"
	writerFanout         = "kind:fanout"
	writerOwner          = "kind:owner"
	writerRoleService    = "kind:" + KindRoleStorage
	writerHeldOperatorIn = "OperatorHeldIn(" + bus.Stream + ")"
	writerHeldMailboxes  = "OperatorHeldIn(" + native.MailboxStream + ")"
	writerHeldOperator   = "Operator(" + string(OperatorPhaseHeld) + ")"
)

// ProtectedFamily is a set of subjects that only its Writers publish. A writer names a Builder,
// a static user as static:<user>, or a service profile as kind:<kind>.
type ProtectedFamily struct {
	Capture string
	Writers []string
}

type protectedFamily struct {
	ProtectedFamily
	deny string
}

func protectedFamilies() []protectedFamily {
	family := func(pattern string, writers ...string) protectedFamily {
		return protectedFamily{ProtectedFamily: ProtectedFamily{Capture: pattern, Writers: writers}, deny: pattern}
	}
	captured := func(capture, deny string, writers ...string) protectedFamily {
		return protectedFamily{ProtectedFamily: ProtectedFamily{Capture: capture, Writers: writers}, deny: deny}
	}
	listenerWritten := func(pattern string, before, after []string) protectedFamily {
		return family(pattern, slices.Concat(before, listenerFamilyBuilders(), after,
			[]string{"static:gke", "static:envoy-hub", "static:dispatch", "static:dispatch-stg"})...)
	}
	parent := func(subject, child string) string { return strings.TrimSuffix(subject, child) + ">" }
	return []protectedFamily{
		family(parent(native.SessionMailboxPrefix, "session."), writerRoleService, writerFanout, writerHeldOperator, writerHeldMailboxes),
		family(native.AgentInputCutSubject, writerHeldOperator, writerHeldOperatorIn),
		family(native.ContextPrefix + ">"),
		captured(native.RetirePrefix+"*", native.RetirePrefix+">", writerFanout),
		captured(native.CopyFencePrefix+">", parent(native.CopyFencePrefix, "owner."), writerFanout),
		family(parent(native.AuthorityPassSubject, "pass"), writerFanout),
		family(native.DeadLetterPrefix+"*.*", writerCatchupStore),
		family(native.RoleDeadLetterPrefix+"*.*", writerRoleService),
		family(native.CatchupVisibilitySubject, writerCatchupStore),
		family(envoyLane+"catchup.witness", writerCatchupStore),
		family(envoyLane+"hold.barrier", writerHeldOperator, writerHeldOperatorIn),
		family(envoyLane+"brokerwake.>", writerBrokerWake),
		family(envoyLane+"mark.owner.>", writerOwner),
		family(envoyLane + "mark.*.*"),
		family(envoyLane+"ownerwake.>", writerFanout, writerRoleService),
		family(envoyLane+"control."+">", writerCatchupStore, writerFanout),
		family(bus.KeptTopicPrefix+"session.>", writerRoleService),
		family(bus.KeptTopicPrefix+"daemon.>", writerRoleService),
		listenerWritten(bus.KeptTopicPrefix+"fence.>", []string{writerRoleService}, nil),
		family(bus.KeptTopicPrefix+"binding.>", "Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost", "static:gke", "static:envoy-hub"),
		listenerWritten(envoyLane+"notice.>", []string{writerCatchupStore}, nil),
		listenerWritten(contracts.LegionWakeSubject("*"), nil, []string{writerFanout}),
		listenerWritten(bus.PrivateLegionWakeSubjects(), nil, []string{writerFanout}),
	}
}

// ProtectedFamilies returns a fresh copy of the canonical protected families and their writers.
func ProtectedFamilies() []ProtectedFamily {
	rows := protectedFamilies()
	families := make([]ProtectedFamily, len(rows))
	for index, row := range rows {
		families[index] = row.ProtectedFamily
	}
	return families
}

// FamilyGrant selects the writer identity of a family-deny composition.
type FamilyGrant uint8

const (
	FamilyGrantNone FamilyGrant = iota
	FamilyGrantListener
	FamilyGrantHost
	FamilyGrantDispatch
	FamilyGrantRoleStorage
)

func listenerFamilyBuilders() []string {
	return []string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost", "Dispatch"}
}

// FamilyDeny applies canonical family denies for grant's writer identity.
func FamilyDeny(p Permissions, grant FamilyGrant) Permissions {
	var writer string
	switch grant {
	case FamilyGrantListener:
		writer = "Listener"
	case FamilyGrantHost:
		writer = "Host"
	case FamilyGrantDispatch:
		writer = "Dispatch"
	case FamilyGrantRoleStorage:
		writer = writerRoleService
	}
	return FamilyDenyForWriter(p, writer)
}

// FamilyDenyForWriter refuses each protected family writer does not own without changing any allow.
func FamilyDenyForWriter(p Permissions, writer string) Permissions {
	var missing []string
	for _, family := range protectedFamilies() {
		if slices.Contains(family.Writers, writer) || slices.Contains(p.PublishDeny, family.deny) {
			continue
		}
		if len(p.Publish) == 0 || slices.ContainsFunc(p.Publish, func(allow string) bool { return bus.SubjectsOverlap(allow, family.deny) }) {
			missing = append(missing, family.deny)
		}
	}
	if len(missing) != 0 {
		p.PublishDeny = slices.Concat(p.PublishDeny, missing)
	}
	return p
}

// Builder is one issued grant by its builder name, with a service profile named as kind:<kind>.
type Builder struct {
	Name  string
	Grant Permissions
}

// Builders returns the issued grants without replacing their built, held or flow-control rules.
func Builders() []Builder {
	grants, err := Grants("ses_fixture", []string{"fixture"}, []string{"FIXTURE"})
	if err != nil {
		panic("natsgrant: Builders' own input is refused: " + err.Error())
	}
	builders := make([]Builder, 0, len(grants))
	for label, grant := range grants {
		name, arguments, _ := strings.Cut(label, "(")
		switch name {
		case "Operator":
			name += "(" + arguments
		case "RoleStorage":
			name = writerRoleService
		case "RoleRPC":
			name = "kind:" + KindRoleRPC
		default:
			if name == "HeldAPI" || name == "OperatorHeldIn" || strings.HasPrefix(name, "With") {
				name = label
			}
		}
		writer := name
		if strings.HasPrefix(name, "OperatorHeldIn(") {
			writer = writerHeldOperator
		}
		builders = append(builders, Builder{Name: name, Grant: FamilyDenyForWriter(grant, writer)})
	}
	slices.SortFunc(builders, func(a, b Builder) int { return strings.Compare(a.Name, b.Name) })
	return builders
}

// PassesFamily reports whether no subject of capture lies in p's publish allow outside its denies.
// An empty allow admits every subject.
func PassesFamily(p Permissions, capture string) bool {
	allows := p.Publish
	if len(allows) == 0 {
		allows = []string{">"}
	}
	var denies []subjectPattern
	for _, deny := range p.PublishDeny {
		if bus.SubjectsOverlap(deny, capture) {
			denies = append(denies, patternOf(deny))
		}
	}
	for _, allow := range allows {
		if bus.SubjectsOverlap(allow, capture) && admitsSubject(patternOf(capture), patternOf(allow), denies) {
			return false
		}
	}
	return true
}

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

// DeniedFamilies returns each family no non-writer builder can publish.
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

const (
	DeniedFamiliesRecordMessage  = "auth service denied families"
	DeniedFamiliesRecordInterval = time.Minute
	DeniedFamiliesRecordKey      = "denied_families"
)

// ParseDeniedFamilies returns the last complete denied-families log record, or an empty list.
func ParseDeniedFamilies(log []byte) []string {
	for len(log) != 0 {
		start := bytes.LastIndexByte(log, '\n') + 1
		line := log[start:]
		log = log[:max(start-1, 0)]
		if !bytes.Contains(line, []byte(DeniedFamiliesRecordMessage)) {
			continue
		}
		var record map[string]json.RawMessage
		var message string
		var families []string
		if json.Unmarshal(line, &record) != nil || json.Unmarshal(record["message"], &message) != nil || message != DeniedFamiliesRecordMessage {
			continue
		}
		if json.Unmarshal(record[DeniedFamiliesRecordKey], &families) == nil && families != nil {
			return families
		}
	}
	return []string{}
}
