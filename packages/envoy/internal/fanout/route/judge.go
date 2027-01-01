package route

import (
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

func (v visibility) Judge(j Judgement) (Answer, Shown, error) {
	reader, private := v.reader(j.Session, j.Rights), v.private()
	reader.Session, reader.Addressed, reader.Replaced = j.Session, j.Replaced, j.Replaced
	verdict := visible.Judge(reader, private, j.Copied)
	if verdict.Answer != Withheld {
		verdict.Err = nil
	}
	return verdict.Answer, Shown{Text: verdict.Data, SourceProjects: verdict.SourceProjects}, verdict.Err
}

func untold(j Judgement) bool {
	_, err := j.Copied.ProjectFacts(visible.Reader{Session: j.Session, Addressed: j.Replaced, Replaced: j.Replaced})
	return err != nil || j.Copied.OriginUnknown
}

func projectsOutside(Message) (projects []string, known bool) { return nil, true }
