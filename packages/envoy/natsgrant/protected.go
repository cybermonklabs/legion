package natsgrant

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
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
	catchupOldMailDurable     = "catchup-old-mail"
)

func catchupTopicDurables() []string {
	names := make([]string, 12)
	for index := range names {
		names[index] = "catchup-topic-" + strconv.Itoa(index+1)
	}
	return names
}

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
	consumerRetention
	consumerListener
	consumerDaemon
	consumerProofFrontier
	consumerFanout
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

func TopologyOwner() ConsumerOwner {
	return ConsumerOwner{kind: ownerTopology}
}

// FanoutOwner is the login that alone sets fan-out's readers back and pulls from them.
func FanoutOwner() ConsumerOwner {
	return ConsumerOwner{kind: ownerFanout}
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
	pc := &ProtectedConsumers{projects: slices.Clone(projects), listenerMachineIDs: slices.Clone(listenerMachineIDs)}
	pc.list()
	return pc, nil
}

func (pc *ProtectedConsumers) list() {
	pc.names = make([]protectedConsumer, 0, 72+2*len(pc.listenerMachineIDs)+25*len(pc.projects))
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
	pc.add(catchupRetirementsDurable, consumerCatchup, "", 0)
	for _, name := range catchupTopicDurables() {
		pc.add(name, consumerCatchup, "", 0)
	}
	pc.addOn(catchupRequestsStream, catchupRequestsDurable, consumerCatchup, "", 0)
	pc.addOn(native.MailboxStream, catchupOldMailDurable, consumerCatchup, "", 0)
	for generation := 1; generation <= protectedRetentionCeiling; generation++ {
		name := bus.RetentionDurableName(generation)
		pc.add(name, consumerRetention, "", generation)
		if name == bus.RetentionDurable {
			pc.retentionGeneration = generation
		}
	}
	for _, machineID := range pc.listenerMachineIDs {
		pc.addPair(bus.ListenerDurable(machineID), consumerListener, machineID)
	}
	for _, project := range pc.projects {
		for _, name := range consumernames.DaemonDurables(project) {
			pc.addPair(name, consumerDaemon, project)
		}
	}
	for _, project := range pc.projects {
		pc.add(ProofFrontierDurablePrefix+project, consumerProofFrontier, project, 0)
	}
	for _, reader := range topology.FanoutReaders() {
		pc.addOn(reader.Stream, reader.Consumer.Config.Durable, consumerFanout, "", 0)
	}
}

// ProtectedConsumerOwner is who puts right the configuration of stream's consumer name, for a name
// that NewProtectedConsumers lists for some project or some listener's machine, and "" for any other
// name. It reads the project or the machine from the name, so it needs no deployment's lists.
func ProtectedConsumerOwner(stream, name string) string {
	var pc ProtectedConsumers
	if machineID, found := strings.CutPrefix(strings.TrimSuffix(name, "%2"), bus.ListenerDurable("")); found && machineID != "" {
		pc.listenerMachineIDs = []string{machineID}
	}
	for _, token := range strings.Split(name, "-") {
		if project := strings.ToUpper(token); protectedProjectKey.MatchString(project) {
			pc.projects = append(pc.projects, project)
		}
	}
	pc.list()
	deletes := jsAPI + "CONSUMER.DELETE." + stream + "." + name
	for index := range pc.names {
		if listed := &pc.names[index]; slices.Contains(listed.forms[:], deletes) {
			return listed.owner()
		}
	}
	return ""
}

func (c *protectedConsumer) owner() string {
	switch c.family {
	case consumerDispatch, consumerDispatchReader, consumerDispatchCI:
		return "Dispatch, at its start"
	case consumerProvisioned, consumerFanout:
		return "the topology Job, by its next run"
	case consumerCIRepairs:
		return "the webhook listener, at its start"
	case consumerClickHouse:
		return "an administrator, outside a hold and with a listener's login: a listener makes it only where it is missing, and leaves one that differs as it is"
	case consumerOSSVFind:
		return "OSS Verify's job, at its start"
	case consumerCatchup:
		return "catch-up, by its recovery procedure and never by a delete, since its position matters"
	case consumerRetention:
		return "the session listener, at its start"
	case consumerListener:
		return "the listener of machine " + c.key + ", at its start"
	case consumerDaemon:
		return "the Legion daemon of project " + c.key + ", at its start"
	case consumerProofFrontier:
		return "the proof-frontier reader of project " + c.key + ", at its start"
	}
	return ""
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
	case ownerTopology:
		if name.family == consumerProvisioned || name.family == consumerFanout {
			return consumerCreate
		}
	case ownerFanout:
		if name.family == consumerFanout {
			return consumerReset | consumerPull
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
