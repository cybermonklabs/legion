package docs

// The hold's verdicts: under the test hooks, the store hold records each SyncStatus it decided for
// a document's sockets (holdAnswerLocked), so a test reads on the server whether a SyncStatus went
// or was dropped unsent by its socket's close, which no client tells apart from one still on its
// way when the socket closed.

// The verdicts a HoldVerdict names.
const (
	// HoldVerdictHeld is a SyncStatus the hold still holds.
	HoldVerdictHeld = "held"
	// HoldVerdictReleased is a SyncStatus the hold let go.
	HoldVerdictReleased = "released"
	// HoldVerdictDroppedByClose is a SyncStatus the hold never let go before its socket ended,
	// which drops it unsent.
	HoldVerdictDroppedByClose = "dropped by close"
)

// HoldVerdict is the hold's record of one SyncStatus it decided for a socket of a document: the
// socket, numbered from 1 in the order its first SyncStatus was offered, the order the SyncStatus
// was offered in among the document's, from 1, and the verdict.
type HoldVerdict struct {
	Socket  int    `json:"socket"`
	Offer   int    `json:"offer"`
	Verdict string `json:"verdict" enum:"held,released,dropped by close"`
}

// answerLog is the verdicts of one document's SyncStatus messages, the number of each socket still
// open that has had one, and how many sockets have been numbered.
type answerLog struct {
	sockets  map[*schemaAdmission]int
	numbered int
	verdicts []*answerVerdict
}

// answerVerdict is one record of answerLog, guarded by its test hooks' mu.
type answerVerdict struct {
	hooks     *testHooks
	admission *schemaAdmission
	record    HoldVerdict
}

// offerAnswer records a SyncStatus offered for admission's socket of room as held, and answers the
// record, nil where the test hooks are off.
func (h *testHooks) offerAnswer(room string, admission *schemaAdmission) *answerVerdict {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	log := h.answers[room]
	if log == nil {
		log = &answerLog{sockets: make(map[*schemaAdmission]int)}
		h.answers[room] = log
	}
	socket, numbered := log.sockets[admission]
	if !numbered {
		log.numbered++
		socket = log.numbered
		log.sockets[admission] = socket
	}
	verdict := &answerVerdict{hooks: h, admission: admission, record: HoldVerdict{Socket: socket, Offer: len(log.verdicts) + 1, Verdict: HoldVerdictHeld}}
	log.verdicts = append(log.verdicts, verdict)
	return verdict
}

// release records that the hold let the SyncStatus go, unless its socket's close dropped it first.
func (v *answerVerdict) release() {
	if v == nil {
		return
	}
	v.hooks.mu.Lock()
	defer v.hooks.mu.Unlock()
	if v.record.Verdict == HoldVerdictHeld {
		v.record.Verdict = HoldVerdictReleased
	}
}

// endAnswers records every SyncStatus the hold still held for admission's socket of room, which has
// ended, as dropped by its close.
func (h *testHooks) endAnswers(room string, admission *schemaAdmission) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	log := h.answers[room]
	if log == nil {
		return
	}
	for _, verdict := range log.verdicts {
		if verdict.admission == admission && verdict.record.Verdict == HoldVerdictHeld {
			verdict.record.Verdict = HoldVerdictDroppedByClose
		}
	}
	delete(log.sockets, admission)
}

// HoldVerdicts is the hold's record of each SyncStatus it decided for the sockets of this
// process's rooms of artifactID, in the order they were offered.
func (s *Service) HoldVerdicts(artifactID string) ([]HoldVerdict, error) {
	h := s.hooks
	if h == nil {
		return nil, ErrTestHooksOff
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	verdicts := []HoldVerdict{}
	if log := h.answers[artifactID]; log != nil {
		for _, verdict := range log.verdicts {
			verdicts = append(verdicts, verdict.record)
		}
	}
	return verdicts, nil
}
