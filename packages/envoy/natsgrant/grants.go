package natsgrant

import (
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Grants is every grant this package builds, keyed by the call that builds it. storeWords are the
// words of the store accounts (natslayout.StoreAccountWords) and jetStreamWord the word of the one
// that holds the notification stream (natslayout.AccountWord of JETSTREAM), which this package
// cannot call, since natslayout imports it. The wake-advisories subscriber's grant enrolls every
// wake reader of projects (WakeReaders).
func Grants(sessionID string, machineIDs, projects, storeWords []string, jetStreamWord, daemonAccount string) (map[string]Permissions, error) {
	session, err := Session(sessionID)
	if err != nil {
		return nil, err
	}
	frontier, err := ProofFrontier(projects)
	if err != nil {
		return nil, err
	}
	contextID := strings.Repeat("0", 64)
	roleSession, err := RoleSession(sessionID, contextID)
	if err != nil {
		return nil, err
	}
	nativeSession, err := NativeSession(sessionID, contextID)
	if err != nil {
		return nil, err
	}
	program, err := Program(sessionID, contextID)
	if err != nil {
		return nil, err
	}
	list := strings.Join(projects, ", ")
	grants := map[string]Permissions{
		"SessionPattern()":      SessionPattern(),
		"Daemon()":              Daemon(),
		"Measure()":             Measure(),
		"IntakeReceiver()":      IntakeReceiver(),
		"BrokerWake()":          BrokerWake(),
		"JSRead()":              JSRead(),
		"StepDown()":            StepDown(),
		"OSSVFind()":            OSSVFind(),
		"OSSVFindConsumers()":   OSSVFindConsumers(),
		"LinuxFlush()":          LinuxFlush(),
		"LinuxFlushConsumers()": LinuxFlushConsumers(),
		"SessionWatch()":        SessionWatch(),
		"Topology()":            Topology(),
		"Fanout()":              Fanout(),
		"FanoutAnswer()":        FanoutAnswer(),
		"ClickHouse()":          ClickHouse(),
		"ConsumerAge()":         ConsumerAge(),
		"ConsumerDrill()":       ConsumerDrill(),
		"CatchupStore()":        CatchupStore(),
		"CatchupAnswer()":       CatchupAnswer(),
		"CaptureRead()":         CaptureRead(),
		"RoleService()":         RoleService(),
		"RolePassListener()":    RolePassListener(),
		"RoleStorage()":         RoleStorage(),
		"SessionMove()":         SessionMove(),
		"AuditRead()":           AuditRead(),
		"AuditDrill()":          AuditDrill(),
		"AuditDrillControl()":   AuditDrillControl(),
		"HoldProbe()":           HoldProbe(),
		"HoldCensus()":          HoldCensus(),
		"ConnectionCut()":       ConnectionCut(),
		"HeldDaemon()":          HeldDaemon(),
		"HeldSession()":         HeldSession(),
		"HeldAPI(Measure())":    HeldAPI(Measure()),
		"HeldAPI(JSRead())":     HeldAPI(JSRead()),
		"HeldAPI(StepDown())":   HeldAPI(StepDown()),

		"HeldClientsOperator()":              HeldClientsOperator(),
		"OperatorHeldIn(" + bus.Stream + ")": OperatorHeldIn([]string{bus.Stream}),
		"OperatorReleasedIn(released)":       OperatorReleasedIn(RoleServiceStores()),
		"WithFlowControlDeny(HoldProbe())":   WithFlowControlDeny(HoldProbe()),
		"WithRoleLeaseKeyDeny(HoldProbe())":  WithRoleLeaseKeyDeny(HoldProbe()),
	}
	grants["Session("+sessionID+")"] = session
	grants["RoleSession("+sessionID+", "+contextID+")"] = roleSession
	grants["NativeSession("+sessionID+", "+contextID+")"] = nativeSession
	grants["Program("+sessionID+", "+contextID+")"] = program
	grants["ProofFrontier("+list+")"] = frontier
	scoped, err := WithinProjects(Daemon(), projects, daemonAccount)
	if err != nil {
		return nil, err
	}
	grants["WithinProjects(Daemon(), "+list+", "+daemonAccount+")"] = scoped
	readers, err := WakeReaders(projects)
	if err != nil {
		return nil, err
	}
	wakes, err := WakeAdvisories(jetStreamWord, readers)
	if err != nil {
		return nil, err
	}
	grants["WakeAdvisories("+jetStreamWord+", "+strings.Join(readers, ", ")+")"] = wakes
	for _, phase := range OperatorPhases() {
		grants[operatorBuilder(phase)] = Operator(phase)
	}
	for _, id := range machineIDs {
		edge, err := Edge(id, projects)
		if err != nil {
			return nil, err
		}
		grants["Listener("+id+")"] = Listener(id, storeWords)
		grants["ListenerHost("+id+")"] = ListenerHost(id, storeWords)
		grants["WebhookListener("+id+")"] = WebhookListener(id, storeWords)
		grants["WebhookListenerHost("+id+")"] = WebhookListenerHost(id, storeWords)
		grants["Dispatch("+id+")"] = Dispatch(id, storeWords)
		grants["DispatchListener("+id+")"] = DispatchListener(id, storeWords)
		grants["Host("+id+")"] = Host(id)
		grants["Edge("+id+", "+list+")"] = edge
		if roleDispatch, err := RoleDispatch(id); err == nil {
			grants["RoleDispatch("+id+")"] = roleDispatch
		}
		scope, err := RoleListenerScope(id, true, nil)
		if err != nil {
			return nil, err
		}
		listenerContext, err := native.ListenerContextID(bus.ListenerSpelling(id), scope)
		if err != nil {
			return nil, err
		}
		roleListener, err := RoleListener(id, scope)
		if err != nil {
			return nil, err
		}
		grants["RoleListener("+id+", "+listenerContext+")"] = roleListener
		roleDispatchListener, err := RoleDispatchListener(id, scope)
		if err != nil {
			return nil, err
		}
		grants["RoleDispatchListener("+id+", "+listenerContext+")"] = roleDispatchListener
	}
	return grants, nil
}
