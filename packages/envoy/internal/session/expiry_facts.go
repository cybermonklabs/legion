package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ExpiryAccessRule is one check that the facts of a message ask of its reader: a project or
// repository the session must hold, projects of which it must hold one (Login), or a reason no
// session may read it. A rule with Login has a Reason and no Project, so a reader that does not
// know Login takes it for one that no session may pass.
type ExpiryAccessRule struct {
	Project        string            `json:"project,omitempty"`
	Repository     string            `json:"repository,omitempty"`
	ReadRepository bool              `json:"read_repository,omitempty"`
	Login          native.LoginEntry `json:"login,omitempty"`
	Reason         string            `json:"reason,omitempty"`
}

// ExpiryAccessFacts is what the frame rules read of a message itself. It holds no decision, since a
// session's access can change before a reader judges by them, and no content of the message. Asks is
// nil where the build that wrote the facts recorded none, so a reader of them cannot know what the
// message asks. With PrivateRecord the first of Projects is the project of the message's private name, so
// the list must keep its order. With PrivateRecord and no Projects nobody gets the message, for the reason
// in Unread. Login is what the message asks of the session's login, and facts without it ask nothing.
type ExpiryAccessFacts struct {
	Projects         []string           `json:"projects,omitempty"`
	Unread           string             `json:"unread,omitempty"`
	Login            native.LoginEntry  `json:"login,omitempty"`
	EdgeRules        []ExpiryAccessRule `json:"edge_rules,omitempty"`
	Referenced       []string           `json:"referenced,omitempty"`
	ReferencesUnread string             `json:"references_unread,omitempty"`
	OriginFamily     string             `json:"origin_family,omitempty"`
	PrivateRecord    bool               `json:"private_record,omitempty"`
	Asks             *ExpiryAsks        `json:"asks,omitempty"`
}

// ExpiryAsks is what a Dispatch event asks of its reader beside the projects it is of and refers
// to. Unplaced says that it names another session, or an item whose project it does not tell, and
// Quote that such an item is a quote. Results are the projects that its results were recorded in,
// and Undelivered those of the event that reached no session, or that the role's name gives in an
// event of what became of a delivery to a role. Neither names the event's own project, and ""
// stands for one that the event does not tell. ResultsUnread is why the event cannot be shown
// without one of its results, so that only a reader from whom one is hidden does not get it.
type ExpiryAsks struct {
	Unplaced      bool     `json:"unplaced,omitempty"`
	Quote         bool     `json:"quote,omitempty"`
	Results       []string `json:"results,omitempty"`
	ResultsUnread string   `json:"results_unread,omitempty"`
	Undelivered   []string `json:"undelivered,omitempty"`
}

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
