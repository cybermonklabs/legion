package route

import (
	"errors"

	"github.com/sjawhar/envoy/internal/visible"
)

type visibility struct {
	private func() visible.PrivateList
	reader  func(session string, rights Rights) visible.Reader
}

// NewVisibility is the Visibility that internal/visible gives. private is the list of private projects as it
// counts at the moment of the call, and it never waits. reader says what an entry's rights open; Judge fills
// in the session and the sessions that it replaced.
func NewVisibility(private func() visible.PrivateList, reader func(session string, rights Rights) visible.Reader) Visibility {
	return visibility{private: private, reader: reader}
}

func (v visibility) Judge(j Judgement) (Answer, []byte, error) {
	reader, private := v.reader(j.Session, j.Rights), v.private()
	reader.Session, reader.Replaced = j.Session, j.Replaced
	if j.First == "" {
		if answer := judgeFirstUnknown(reader, private); answer != Whole {
			return answer, nil, nil
		}
	}
	verdict := visible.Judge(reader, private, j.Copied)
	return verdict.Answer, verdict.Data, nil
}

var errFirstUnknown = errors.New("route: nobody can tell the message's first name")

func judgeFirstUnknown(reader visible.Reader, private visible.PrivateList) Answer {
	answer, _ := visible.JudgeRecorded(reader, private, visible.RecordedFacts{OriginFamily: visible.OtherOrigin, ProjectErr: errFirstUnknown})
	return answer
}

func untold(j Judgement) bool {
	_, err := j.Copied.ProjectFacts(visible.Reader{Session: j.Session, Replaced: j.Replaced})
	return err != nil || j.First == ""
}

func projectsOutside(Message) (projects []string, known bool) { return nil, true }
