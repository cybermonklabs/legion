package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
)

// ErrUnknownFact says that facts hold one that this build does not know, so that it cannot judge by them.
var ErrUnknownFact = errors.New("session: the access facts of a message hold one that this build does not know")

// ReadRecordedFacts reads the facts of a loss that the record of a move hands on undecoded
// (native.TransferLoss.AccessFacts), as visible.JudgeRecorded takes them. Its errors are ErrUnknownFact.
func ReadRecordedFacts(raw json.RawMessage) (visible.RecordedFacts, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var facts ExpiryAccessFacts
	if err := decoder.Decode(&facts); err != nil {
		return visible.RecordedFacts{}, fmt.Errorf("%w: %w", ErrUnknownFact, err)
	}
	return facts.Recorded(), nil
}

// Recorded is f as visible.JudgeRecorded takes it. Facts without Asks come from a build that recorded none,
// so they stand for a message with a result of a project that nobody knows.
func (f ExpiryAccessFacts) Recorded() visible.RecordedFacts {
	asks := f.Asks
	if asks == nil {
		asks = &ExpiryAsks{Results: []string{""}}
	}
	recorded := visible.RecordedFacts{
		OriginFamily: visible.OriginFamily(f.OriginFamily), Projects: f.Projects, ProjectErr: recordedError(f.Unread), Login: f.Login,
		MentionedProjects: f.Referenced, MentionErr: recordedError(f.ReferencesUnread),
		Unplaced: asks.Unplaced, Quote: asks.Quote, Results: asks.Results, ResultErr: recordedError(asks.ResultsUnread), Undelivered: asks.Undelivered,
	}
	if f.PrivateRecord {
		recorded.Private = &visible.PrivateName{Err: recorded.ProjectErr}
		if len(f.Projects) > 0 {
			recorded.Private.Project, recorded.Projects = f.Projects[0], f.Projects[1:]
		}
	}
	return recorded
}

func recordedError(reason string) error {
	if reason == "" {
		return nil
	}
	return visible.Refusal(reason)
}
