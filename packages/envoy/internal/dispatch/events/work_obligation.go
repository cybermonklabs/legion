package events

import "github.com/sjawhar/envoy/engineevent"

func WorkObligationOpened(obligation *engineevent.EngineWorkObligation, mode string, runEpoch, modeEpoch int64) (engineevent.WorkObligationOpenedArchitect, engineevent.WorkObligationOpenedEngine) {
	architect := engineevent.WorkObligationOpenedArchitect{RunEpoch: runEpoch, Mode: mode, ModeEpoch: modeEpoch}
	architect.Payload.ObligationID = obligation.ObligationID
	architect.Payload.OwedSince = obligation.OwedSince
	architect.Payload.Deadline = obligation.Deadline
	architect.Payload.Kind = obligation.Kind
	architect.Payload.SourceKind = obligation.SourceKind
	architect.Payload.SourceID = obligation.SourceID
	architect.Payload.SubjectIssue = obligation.SubjectIssue

	engine := engineevent.WorkObligationOpenedEngine{RunEpoch: runEpoch, Mode: mode, ModeEpoch: modeEpoch}
	engine.Payload.ObligationID = obligation.ObligationID
	engine.Payload.OwedSince = architect.Payload.OwedSince
	engine.Payload.Deadline = architect.Payload.Deadline
	return architect, engine
}
