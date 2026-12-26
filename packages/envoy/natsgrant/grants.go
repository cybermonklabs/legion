package natsgrant

import "strings"

func Grants(sessionID string, machineIDs, projects []string) (map[string]Permissions, error) {
	session, err := Session(sessionID)
	if err != nil {
		return nil, err
	}
	frontier, err := ProofFrontier(projects)
	if err != nil {
		return nil, err
	}
	list := strings.Join(projects, ", ")
	grants := map[string]Permissions{
		"SessionPattern()":    SessionPattern(),
		"Daemon()":            Daemon(),
		"Measure()":           Measure(),
		"IntakeReceiver()":    IntakeReceiver(),
		"JSRead()":            JSRead(),
		"StepDown()":          StepDown(),
		"OSSVFind()":          OSSVFind(),
		"OSSVFindConsumers()": OSSVFindConsumers(),
		"Topology()":          Topology(),
		"ClickHouse()":        ClickHouse(),
		"ConsumerAge()":       ConsumerAge(),
		"ConsumerDrill()":     ConsumerDrill(),
		"CaptureRead()":       CaptureRead(),
		"HoldProbe()":         HoldProbe(),
		"RoleRPC()":           RoleRPC(),
		"RoleStorage()":       RoleStorage(),
	}
	roleSession, err := RoleSession(sessionID, "0000000000000000000000000000000000000000000000000000000000000000")
	if err != nil {
		return nil, err
	}
	grants["RoleSession("+sessionID+", context)"] = roleSession
	grants["Session("+sessionID+")"] = session
	grants["ProofFrontier("+list+")"] = frontier
	for _, phase := range []OperatorPhase{OperatorPhaseReleased, OperatorPhasePrepare, OperatorPhaseHeld} {
		grants["Operator("+string(phase)+")"] = Operator(phase)
	}
	for _, id := range machineIDs {
		edge, err := Edge(id, projects)
		if err != nil {
			return nil, err
		}
		executor, err := ListenerExecutor(id)
		if err != nil {
			return nil, err
		}
		grants["ListenerExecutor("+id+")"] = executor
		grants["Listener("+id+")"] = Listener(id)
		grants["ListenerHost("+id+")"] = ListenerHost(id)
		grants["WebhookListener("+id+")"] = WebhookListener(id)
		grants["WebhookListenerHost("+id+")"] = WebhookListenerHost(id)
		grants["Dispatch("+id+")"] = Dispatch(id)
		grants["Host("+id+")"] = Host(id)
		grants["Edge("+id+", "+list+")"] = edge
	}
	return grants, nil
}
