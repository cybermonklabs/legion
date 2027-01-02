package natsgrant

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/natslevel"
)

// LevelExample is the inventory whose project and machine id complete the consumer names that a record
// holds as examples.
func LevelExample() *ProtectedConsumers {
	protected, err := NewProtectedConsumers([]string{"EXAMPLE"}, []string{"example-machine"})
	if err != nil {
		panic("natsgrant: the example inventory: " + err.Error())
	}
	return protected
}

// LevelDenies are the denies that a login service of this build holds, in the form of a login
// level's record: each protected family, role-lease key, flow-control form and call on a protected
// consumer, with the grants that are exempt. A deny whose consumer name a project or a machine id
// of protected completes is an example. The held operator is exempt from each deny of a retention
// consumer's delete, also of the generations that its grant does not reach yet, so that a new
// generation of the stream adds no level.
func LevelDenies(protected *ProtectedConsumers) []natslevel.Deny {
	builders := Builders()
	exempt := func(holds func(builder string) bool) []string {
		var names []string
		for _, builder := range builders {
			if holds(builder.Name) {
				names = append(names, builder.Name)
			}
		}
		return names
	}
	var denies []natslevel.Deny
	for _, family := range protectedFamilies() {
		writers := slices.DeleteFunc(family.Writers, func(writer string) bool { return strings.HasPrefix(writer, "static:") })
		if index := slices.IndexFunc(denies, func(deny natslevel.Deny) bool { return deny.Subject == family.deny }); index >= 0 {
			denies[index] = levelDeny(family.deny, append(denies[index].Exempt, writers...))
			continue
		}
		denies = append(denies, levelDeny(family.deny, writers))
	}
	for _, key := range RoleLeaseKeys() {
		denies = append(denies, levelDeny(key, roleLeaseKeepers(key)))
	}
	for _, form := range FlowControlDenyForms() {
		denies = append(denies, levelDeny(form, nil))
	}
	for index := range protected.names {
		name := &protected.names[index]
		for _, call := range protectedCallForms {
			keepers := exempt(func(builder string) bool {
				return builderOwner(builder, name.key).keeps(name, protectedRetentionCeiling+1)&call.call != 0
			})
			for _, form := range name.forms[call.first:call.end] {
				deny := levelDeny(form, keepers)
				deny.Example = name.key != ""
				denies = append(denies, deny)
			}
		}
	}
	return denies
}

func roleLeaseKeepers(key string) []string {
	var keepers []string
	for _, phase := range OperatorPhases() {
		if PassesFamily(operatorGrant(phase, []string{key}), key) {
			continue
		}
		keepers = append(keepers, operatorBuilder(phase))
		if phase == OperatorPhaseHeld {
			keepers = append(keepers, writerStoreOperator)
		}
	}
	return keepers
}

func levelDeny(subject string, exempt []string) natslevel.Deny {
	return natslevel.Deny{Subject: subject, Exempt: slices.Compact(slices.Sorted(slices.Values(exempt)))}
}

func builderOwner(name, key string) ConsumerOwner {
	switch name {
	case "Listener", "ListenerHost":
		return SessionListenerOwner(key)
	case "WebhookListener", "WebhookListenerHost":
		return WebhookListenerOwner(key)
	case "Edge", "Host", "DispatchListener":
		return ListenerPairOwner(key)
	case "Dispatch":
		return DispatchOwner(key)
	case "Daemon", "WithinProjects(Daemon)":
		return DaemonOwner()
	case writerHeldOperator, writerStoreOperator:
		return OperatorOwner(OperatorPhaseHeld)
	case "ClickHouse":
		return ClickHouseOwner()
	case "ProofFrontier":
		return ProofFrontierOwner([]string{key})
	case "OSSVFind":
		return OSSVFindOwner()
	case "OSSVFindConsumers":
		return OSSVFindConsumersOwner()
	case "LinuxFlush":
		return LinuxFlushOwner()
	case "LinuxFlushConsumers":
		return LinuxFlushConsumersOwner()
	case "Topology":
		return TopologyOwner()
	case writerFanout:
		return FanoutOwner()
	case writerCatchupStore:
		return CatchupStoreOwner()
	case "SessionWatch":
		return SessionWatchOwner()
	}
	return ConsumerOwner{}
}
