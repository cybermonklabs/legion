package natsgrant

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/topology"
)

const protectedRetentionCeiling = 32

type consumerFamily uint8

const (
	consumerDispatch consumerFamily = iota
	consumerDispatchReader
	consumerDispatchCI
	consumerProvisioned
	consumerCIRepairs
	consumerClickHouse
	consumerOSSVFind
	consumerRetention
	consumerListener
	consumerDaemon
	consumerProofFrontier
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

const pauseForm = 4

var protectedCallForms = [...]struct {
	call       consumerCalls
	first, end int
}{
	{consumerCreate, 0, 3},
	{consumerDelete, 3, 4},
	{consumerPause, pauseForm, pauseForm + 1},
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
)

type ConsumerOwner struct {
	kind      consumerOwnerKind
	machineID string
	projects  []string
	phase     OperatorPhase
	paused    []string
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

// OperatorOwner is the operator in phase. Under held it owns, beside its deletes, the PAUSE of each
// consumer in paused, the verified row's list, and of no other.
func OperatorOwner(phase OperatorPhase, paused ...signedrecord.PausedConsumer) ConsumerOwner {
	owner := ConsumerOwner{kind: ownerOperator, phase: phase}
	for _, consumer := range paused {
		if subject, ok := PauseSubject(consumer); ok {
			owner.paused = append(owner.paused, subject)
		}
	}
	return owner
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

func TopologyOwner() ConsumerOwner {
	return ConsumerOwner{kind: ownerTopology}
}

var protectedProjectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

func NewProtectedConsumers(projects, listenerMachineIDs []string) (*ProtectedConsumers, error) {
	for _, list := range []struct {
		name    string
		entries []string
		project bool
	}{
		{"projects", projects, true},
		{"listenerMachineIds", listenerMachineIDs, false},
	} {
		if len(list.entries) == 0 {
			return nil, fmt.Errorf("%s: requires at least one entry", list.name)
		}
		seen := make(map[string]struct{}, len(list.entries))
		for index, entry := range list.entries {
			if bus.HoldsSeed(entry) {
				return nil, fmt.Errorf("%s: entry %d holds an nkey seed", list.name, index+1)
			}
			if list.project {
				if !protectedProjectKey.MatchString(entry) {
					return nil, fmt.Errorf("%s: entry %d is not a project key", list.name, index+1)
				}
			} else {
				if !ServiceMachineID(entry) {
					return nil, fmt.Errorf("%s: entry %d is not a service machine id", list.name, index+1)
				}
				if err := bus.CheckListenerMachineID(entry); err != nil {
					return nil, fmt.Errorf("%s: entry %d %w", list.name, index+1, err)
				}
			}
			if _, duplicate := seen[entry]; duplicate {
				return nil, fmt.Errorf("%s: entry %d is repeated", list.name, index+1)
			}
			seen[entry] = struct{}{}
		}
	}
	pc := &ProtectedConsumers{
		projects:           slices.Clone(projects),
		listenerMachineIDs: slices.Clone(listenerMachineIDs),
		names:              make([]protectedConsumer, 0, 46+2*len(listenerMachineIDs)+13*len(projects)),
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
		pc.addPair(consumernames.ProjectWakeDurable(project), consumerDaemon, project)
	}
	for _, project := range projects {
		pc.add(ProofFrontierDurablePrefix+project, consumerProofFrontier, project, 0)
	}
	return pc, nil
}

func (pc *ProtectedConsumers) addPair(name string, family consumerFamily, key string) {
	pc.add(name, family, key, 0)
	pc.add(name+"%2", family, key, 0)
}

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
		var kept consumerCalls
		if slices.Contains(owner.paused, name.forms[pauseForm]) {
			kept = consumerPause
		}
		if name.family == consumerDispatchCI || name.family == consumerClickHouse || name.family == consumerRetention && name.generation < retentionGeneration {
			kept |= consumerDelete
		}
		return kept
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
	case ownerTopology:
		if name.family == consumerProvisioned || name.family == consumerClickHouse {
			return consumerCreate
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
					if bus.SubjectsOverlap(allow, form) {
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
