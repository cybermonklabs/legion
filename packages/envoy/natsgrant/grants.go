package natsgrant

import (
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func Grants(sessionID string, machineIDs, projects, storeWords []string, daemonAccount, generation string) (map[string]Permissions, error) {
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
	list := strings.Join(projects, ", ")
	grants := map[string]Permissions{
		"SessionPattern()":    SessionPattern(),
		"Daemon()":            Daemon(),
		"Measure()":           Measure(),
		"IntakeReceiver()":    IntakeReceiver(),
		"BrokerWake()":        BrokerWake(),
		"JSRead()":            JSRead(),
		"StepDown()":          StepDown(),
		"OSSVFind()":          OSSVFind(),
		"OSSVFindConsumers()": OSSVFindConsumers(),
		"Topology()":          Topology(),
		"ClickHouse()":        ClickHouse(),
		"ConsumerAge()":       ConsumerAge(),
		"ConsumerDrill()":     ConsumerDrill(),
		"CatchupStore()":      CatchupStore(),
		"CatchupAnswer()":     CatchupAnswer(),
		"CaptureRead()":       CaptureRead(),
		"RoleService()":       RoleService(),
		"RolePassListener()":  RolePassListener(),
		"RoleStorage()":       RoleStorage(),
		"AuditRead()":         AuditRead(),
		"AuditDrill()":        AuditDrill(),
		"AuditDrillControl()": AuditDrillControl(),
		"HoldProbe()":         HoldProbe(),
		"HoldCensus()":        HoldCensus(),
		"ConnectionCut()":     ConnectionCut(),
		"HeldDaemon()":        HeldDaemon(),
		"HeldSession()":       HeldSession(),
		"HeldAPI(Measure())":  HeldAPI(Measure()),
		"HeldAPI(JSRead())":   HeldAPI(JSRead()),
		"HeldAPI(StepDown())": HeldAPI(StepDown()),

		"HeldClientsOperator()":              HeldClientsOperator(),
		"OperatorHeldIn(" + bus.Stream + ")": OperatorHeldIn([]string{bus.Stream}),
		"WithFlowControlDeny(HoldProbe())":   WithFlowControlDeny(HoldProbe()),
		"WithRoleLeaseKeyDeny(HoldProbe())":  WithRoleLeaseKeyDeny(HoldProbe()),
	}
	grants["Session("+sessionID+")"] = session
	grants["RoleSession("+sessionID+", "+contextID+")"] = roleSession
	grants["ProofFrontier("+list+")"] = frontier
	scoped, err := WithinProjects(Daemon(), projects, daemonAccount)
	if err != nil {
		return nil, err
	}
	grants["WithinProjects(Daemon(), "+list+", "+daemonAccount+")"] = scoped
	for _, project := range projects {
		rows, err := DaemonConsumers(project)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if row.NoGenerations {
				continue
			}
			connection := row.Name + "/" + generation
			grant, err := DaemonGenerationGrant(projects, daemonAccount, connection)
			if err != nil {
				return nil, err
			}
			grants["DaemonGenerationGrant("+list+", "+daemonAccount+", "+connection+")"] = grant
		}
	}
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
		// A machine id that is not one subject token gives a Dispatch no caller at the role service.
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
	}
	return grants, nil
}
