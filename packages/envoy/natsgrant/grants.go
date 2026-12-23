package natsgrant

import "strings"

// Grants returns every grant this package builds, keyed by the call that builds it: the
// function's name and its arguments in parentheses, separated by ", ", such as "Daemon()",
// "Listener(hub-a)", "Edge(hub-a, PROJ)" and "Operator(held)". Session is called with sessionID;
// each function of a machine id (Listener, ListenerHost, WebhookListener, WebhookListenerHost,
// Dispatch, Host and Edge) once for each of machineIDs; Edge and ProofFrontier with projects; and
// Operator once for each phase. It returns the first error a call returns.
//
// It is the one list a walk over all of this package's grants reads, so an exported function that
// returns Permissions gets a row here: the package's tests fail while one has none
// (TestTheGrantTableNamesEveryGrant).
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
	}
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
