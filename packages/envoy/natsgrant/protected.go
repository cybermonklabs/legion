package natsgrant

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const protectedRetentionCeiling = 32

const (
	catchupRequestsStream     = "ENVOY_CATCHUP_REQUESTS"
	catchupRequestsDurable    = "envoy-catchup"
	catchupRetirementsDurable = "catchup-retirements"
)

type consumerFamily uint8

const (
	consumerDispatch consumerFamily = iota
	consumerDispatchReader
	consumerDispatchCI
	consumerProvisioned
	consumerCIRepairs
	consumerClickHouse
	consumerOSSVFind
	consumerCatchup
	consumerCatchupTopic
	consumerCatchupOldMail
	consumerRetention
	consumerListener
	consumerDaemon
	consumerProofFrontier
	consumerFanout
	consumerSessionWatch
	consumerLinuxFlush
)

type consumerCalls uint8

const (
	consumerCreate consumerCalls = 1 << iota
	consumerDelete
	consumerPause
	consumerReset
	consumerPull
	consumerAck
)

const consumerReaderCalls = consumerCreate | consumerPull | consumerAck
const consumerListenerCalls = consumerReaderCalls | consumerDelete

var protectedCallForms = [...]struct {
	call       consumerCalls
	first, end int
}{
	{consumerCreate, 0, 3},
	{consumerDelete, 3, 4},
	{consumerPause, 4, 5},
	{consumerReset, 5, 6},
	{consumerPull, 6, 7},
	{consumerAck, 7, 9},
}

type protectedConsumer struct {
	family     consumerFamily
	key        string
	generation int
	forms      [9]string
}

type ProtectedConsumers struct {
	projects, listenerMachineIDs []string
	names                        []protectedConsumer
	retentionGeneration          int
}

type consumerOwnerKind uint8

const (
	ownerNone consumerOwnerKind = iota
	ownerSessionListener
	ownerWebhookListener
	ownerListenerPair
	ownerDispatch
	ownerDaemon
	ownerOperator
	ownerClickHouse
	ownerProofFrontier
	ownerOSSVFind
	ownerOSSVFindConsumers
	ownerTopology
	ownerFanout
	ownerCatchupStore
	ownerSessionWatch
	ownerLinuxFlush
	ownerLinuxFlushConsumers
)

type ConsumerOwner struct {
	kind      consumerOwnerKind
	machineID string
	projects  []string
	phase     OperatorPhase
}

func SessionListenerOwner(machineID string) ConsumerOwner {
	return ConsumerOwner{kind: ownerSessionListener, machineID: machineID}
}

func WebhookListenerOwner(machineID string) ConsumerOwner {
	return ConsumerOwner{kind: ownerWebhookListener, machineID: machineID}
}

func ListenerPairOwner(machineID string) ConsumerOwner {
	return ConsumerOwner{kind: ownerListenerPair, machineID: machineID}
}

func DispatchOwner(machineID string) ConsumerOwner {
	return ConsumerOwner{kind: ownerDispatch, machineID: machineID}
}

func DaemonOwner() ConsumerOwner {
	return ConsumerOwner{kind: ownerDaemon}
}

func OperatorOwner(phase OperatorPhase) ConsumerOwner {
	return ConsumerOwner{kind: ownerOperator, phase: phase}
}

func ClickHouseOwner() ConsumerOwner {
	return ConsumerOwner{kind: ownerClickHouse}
}

func ProofFrontierOwner(projects []string) ConsumerOwner {
	return ConsumerOwner{kind: ownerProofFrontier, projects: slices.Clone(projects)}
}

func OSSVFindOwner() ConsumerOwner {
	return ConsumerOwner{kind: ownerOSSVFind}
}

func OSSVFindConsumersOwner() ConsumerOwner {
	return ConsumerOwner{kind: ownerOSSVFindConsumers}
}

func LinuxFlushOwner() ConsumerOwner {
	return ConsumerOwner{kind: ownerLinuxFlush}
}

func LinuxFlushConsumersOwner() ConsumerOwner {
	return ConsumerOwner{kind: ownerLinuxFlushConsumers}
}

func TopologyOwner() ConsumerOwner {
	return ConsumerOwner{kind: ownerTopology}
}

// FanoutOwner is the login that alone sets fan-out's readers back and pulls from them.
func FanoutOwner() ConsumerOwner {
	return ConsumerOwner{kind: ownerFanout}
}

// CatchupStoreOwner owns the twelve pull durables with which catch-up looks through its topics: it makes and deletes
// them. Of the reader of old mail, which the topology step makes, it owns the reset and the next copies. It acknowledges
// nothing.
func CatchupStoreOwner() ConsumerOwner {
	return ConsumerOwner{kind: ownerCatchupStore}
}

func SessionWatchOwner() ConsumerOwner {
	return ConsumerOwner{kind: ownerSessionWatch}
}

var protectedProjectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

// hubMachineID takes each id a hub takes for a static listener (infra/core's CheckMachineID),
// which is wider than ServiceMachineID: an id the inventory refused would leave that listener's
// durable without a deny.
func hubMachineID(id string) bool {
	return id != "" && strings.TrimSpace(id) == id && !strings.ContainsFunc(id, func(r rune) bool {
		return unicode.IsControl(r) || r != ' ' && unicode.IsSpace(r)
	})
}

// ProtectedListError is NewProtectedConsumers' refusal of one of its two lists. List is that list's
// name in a hub's protectedConsumers input.
type ProtectedListError struct {
	List string
	Err  error
}

func (e *ProtectedListError) Error() string { return e.List + ": " + e.Err.Error() }

func (e *ProtectedListError) Unwrap() error { return e.Err }

func NewProtectedConsumers(projects, listenerMachineIDs []string) (*ProtectedConsumers, error) {
	for _, list := range []struct {
		name    string
		entries []string
		project bool
	}{
		{"projects", projects, true},
		{"listenerMachineIds", listenerMachineIDs, false},
	} {
		refuse := func(format string, args ...any) (*ProtectedConsumers, error) {
			return nil, &ProtectedListError{List: list.name, Err: fmt.Errorf(format, args...)}
		}
		if len(list.entries) == 0 {
			return refuse("requires at least one entry")
		}
		seen := make(map[string]struct{}, len(list.entries))
		for index, entry := range list.entries {
			if bus.HoldsSeed(entry) {
				return refuse("entry %d holds an nkey seed", index+1)
			}
			if list.project {
				if !protectedProjectKey.MatchString(entry) {
					return refuse("entry %d is not a project key", index+1)
				}
			} else {
				if !hubMachineID(entry) {
					return refuse("entry %d is empty, starts or ends with whitespace, or holds a control character or whitespace other than a space", index+1)
				}
				if err := bus.CheckListenerMachineID(entry); err != nil {
					return refuse("entry %d %w", index+1, err)
				}
			}
			name := entry
			if !list.project {
				name = bus.ListenerDurable(entry)
			}
			if _, duplicate := seen[name]; duplicate {
				return refuse("entry %d names what an earlier entry names", index+1)
			}
			seen[name] = struct{}{}
		}
		if bus.HoldsSeed(strings.Join(list.entries, "")) {
			return refuse("the entries hold parts of one nkey seed")
		}
	}
	pc := &ProtectedConsumers{
		projects:           slices.Clone(projects),
		listenerMachineIDs: slices.Clone(listenerMachineIDs),
		names:              make([]protectedConsumer, 0, 88+2*len(listenerMachineIDs)+25*len(projects)),
	}
	for _, name := range DispatchDurables() {
		pc.addPair(name, consumerDispatch, "")
	}
	pc.add(bus.DispatchCIDurable, consumerDispatchCI, "", 0)
	pc.add(bus.DispatchCINotificationsDurable, consumerDispatchReader, "", 0)
	pc.addOn(topology.CICopiesStream, bus.DispatchCIDurable, consumerProvisioned, "", 0)
	pc.addOn(topology.CIReceiptsStream, cievidence.ReceiptsDurable, consumerProvisioned, "", 0)
	pc.add(bus.DispatchMergeBotRunnerDurable, consumerDispatchReader, "", 0)
	pc.add(bus.ListenerCIRepairsDurable, consumerCIRepairs, "", 0)
	pc.add(bus.ClickHouseDurable, consumerClickHouse, "", 0)
	pc.add(OSSVFindDurable, consumerOSSVFind, "", 0)
	pc.add(LinuxFlushDurable, consumerLinuxFlush, "", 0)
	pc.add(SessionWatchDurable, consumerSessionWatch, "", 0)
	pc.add(catchupRetirementsDurable, consumerCatchup, "", 0)
	for _, name := range topology.CatchupTopicDurables() {
		pc.add(name, consumerCatchupTopic, "", 0)
	}
	pc.addOn(catchupRequestsStream, catchupRequestsDurable, consumerCatchup, "", 0)
	pc.addOn(native.MailboxStream, topology.CatchupOldMailDurable, consumerCatchupOldMail, "", 0)
	for generation := 1; generation <= protectedRetentionCeiling; generation++ {
		name := bus.RetentionDurableName(generation)
		pc.add(name, consumerRetention, "", generation)
		if name == bus.RetentionDurable {
			pc.retentionGeneration = generation
		}
	}
	for _, machineID := range listenerMachineIDs {
		pc.addPair(bus.ListenerDurable(machineID), consumerListener, machineID)
	}
	for _, project := range projects {
		for _, name := range consumernames.DaemonDurables(project) {
			pc.addPair(name, consumerDaemon, project)
		}
	}
	for _, project := range projects {
		pc.add(proofFrontierDurablePrefix+project, consumerProofFrontier, project, 0)
	}
	for _, reader := range topology.FanoutReaders() {
		pc.addOn(reader.Stream, reader.Consumer.Config.Durable, consumerFanout, "", 0)
	}
	return pc, nil
}

func (pc *ProtectedConsumers) addPair(name string, family consumerFamily, key string) {
	pc.add(name, family, key, 0)
	pc.add(secondName(name), family, key, 0)
}

// secondName is the name that the inventory keeps beside each name of a pair (addPair), for the
// reader that recovers it: <name>%2.
func secondName(name string) string { return name + "%2" }

func (pc *ProtectedConsumers) add(name string, family consumerFamily, key string, generation int) {
	pc.addOn(bus.Stream, name, family, key, generation)
}

func (pc *ProtectedConsumers) addOn(stream, name string, family consumerFamily, key string, generation int) {
	const consumerAPI = jsAPI + "CONSUMER."
	durable := stream + "." + name
	pc.names = append(pc.names, protectedConsumer{family: family, key: key, generation: generation, forms: [9]string{
		consumerAPI + "CREATE." + durable,
		consumerAPI + "CREATE." + durable + ".>",
		consumerAPI + "DURABLE.CREATE." + durable,
		consumerAPI + "DELETE." + durable,
		consumerAPI + "PAUSE." + durable,
		consumerAPI + "RESET." + durable,
		consumerAPI + "MSG.NEXT." + durable,
		jsAck + durable + ".>",
		jsAck + "_.*." + durable + ".>",
	}})
}

func (pc *ProtectedConsumers) holds(subject string) bool {
	return slices.ContainsFunc(pc.names, func(name protectedConsumer) bool {
		return slices.ContainsFunc(name.forms[:], func(form string) bool { return SubjectsOverlap(subject, form) })
	})
}

func (pc *ProtectedConsumers) Projects() []string {
	return slices.Clone(pc.projects)
}

func (pc *ProtectedConsumers) ListenerMachineIDs() []string {
	return slices.Clone(pc.listenerMachineIDs)
}

func (owner ConsumerOwner) keeps(name *protectedConsumer, retentionGeneration int) consumerCalls {
	switch owner.kind {
	case ownerWebhookListener:
		if name.family == consumerCIRepairs {
			return consumerReaderCalls
		}
		fallthrough
	case ownerSessionListener:
		if name.family == consumerClickHouse {
			return consumerCreate
		}
		if name.family == consumerRetention {
			return consumerCreate | consumerDelete
		}
		fallthrough
	case ownerListenerPair:
		if name.family == consumerListener && name.key == owner.machineID {
			return consumerListenerCalls
		}
	case ownerDispatch:
		if name.family == consumerDispatch || name.family == consumerListener && name.key == owner.machineID {
			return consumerListenerCalls
		}
		if name.family == consumerDispatchReader || name.family == consumerDispatchCI {
			return consumerReaderCalls
		}
		if name.family == consumerProvisioned {
			return consumerPull | consumerAck
		}
	case ownerDaemon:
		if name.family == consumerDaemon {
			return consumerReaderCalls
		}
	case ownerOperator:
		if owner.phase != OperatorPhaseHeld {
			return 0
		}
		// The rollout of the dedicated CI streams retires dispatch-ci on the notification stream under
		// a hold, and no other grant can delete it.
		if name.family == consumerDispatchCI || name.family == consumerRetention && name.generation < retentionGeneration {
			return consumerDelete
		}
	case ownerClickHouse:
		if name.family == consumerClickHouse {
			return consumerPull | consumerAck
		}
	case ownerProofFrontier:
		if name.family == consumerProofFrontier && slices.Contains(owner.projects, name.key) {
			return consumerReaderCalls
		}
	case ownerOSSVFind:
		if name.family == consumerOSSVFind {
			return consumerPull | consumerAck
		}
	case ownerOSSVFindConsumers:
		if name.family == consumerOSSVFind {
			return consumerCreate
		}
	case ownerLinuxFlush:
		if name.family == consumerLinuxFlush {
			return consumerPull | consumerAck
		}
	case ownerLinuxFlushConsumers:
		if name.family == consumerLinuxFlush {
			return consumerCreate
		}
	case ownerTopology:
		switch name.family {
		case consumerProvisioned, consumerFanout, consumerCatchupOldMail:
			return consumerCreate
		}
	case ownerFanout:
		if name.family == consumerFanout {
			return consumerReset | consumerPull
		}
	case ownerCatchupStore:
		switch name.family {
		case consumerCatchupTopic:
			return consumerCreate | consumerPull | consumerDelete
		case consumerCatchupOldMail:
			return consumerReset | consumerPull
		}
	case ownerSessionWatch:
		if name.family == consumerSessionWatch {
			return consumerReaderCalls
		}
	}
	return 0
}

func consumerPublish(subject string) bool {
	first, rest, more := strings.Cut(subject, ".")
	if first == ">" {
		return true
	}
	if first != "$JS" && first != "*" || !more {
		return false
	}
	second, rest, more := strings.Cut(rest, ".")
	if second == ">" || second == "ACK" {
		return true
	}
	if second != "API" && second != "*" || !more {
		return false
	}
	third, _, _ := strings.Cut(rest, ".")
	return third == "CONSUMER" || third == "*" || third == ">" || second == "*"
}

func (pc *ProtectedConsumers) Deny(p Permissions, owner ConsumerOwner) Permissions {
	if pc == nil || len(pc.names) == 0 {
		p.PublishDeny = append(slices.Clone(p.PublishDeny), ">")
		return p
	}
	var localAllows [16]string
	allows := localAllows[:0]
	for _, subject := range p.Publish {
		if consumerPublish(subject) {
			allows = append(allows, subject)
		}
	}
	if len(p.Publish) != 0 && len(allows) == 0 {
		p.PublishDeny = slices.Clone(p.PublishDeny)
		return p
	}
	var localReached [256]consumerCalls
	reached := localReached[:]
	if len(pc.names) > len(reached) {
		reached = make([]consumerCalls, len(pc.names))
	}
	count := len(p.PublishDeny)
	for index := range pc.names {
		name := &pc.names[index]
		kept := owner.keeps(name, pc.retentionGeneration)
		for _, call := range protectedCallForms {
			if kept&call.call != 0 {
				continue
			}
			matches := len(p.Publish) == 0
			for _, allow := range allows {
				for _, form := range name.forms[call.first:call.end] {
					if SubjectsOverlap(allow, form) {
						matches = true
						break
					}
				}
				if matches {
					break
				}
			}
			if matches {
				reached[index] |= call.call
				for _, form := range name.forms[call.first:call.end] {
					if !slices.Contains(p.PublishDeny, form) {
						count++
					}
				}
			}
		}
	}
	if count == 0 {
		p.PublishDeny = slices.Clone(p.PublishDeny)
		return p
	}
	deny := make([]string, len(p.PublishDeny), count)
	copy(deny, p.PublishDeny)
	for index := range pc.names {
		for _, call := range protectedCallForms {
			if reached[index]&call.call == 0 {
				continue
			}
			for _, form := range pc.names[index].forms[call.first:call.end] {
				if !slices.Contains(p.PublishDeny, form) {
					deny = append(deny, form)
				}
			}
		}
	}
	p.PublishDeny = deny
	return p
}
