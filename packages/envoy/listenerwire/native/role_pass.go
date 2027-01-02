package native

import (
	"regexp"
	"strconv"
)

// RolePassReadSubject is the subject on which the role service asks a listener who holds a role that
// the listener serves, in the listeners' queue RolePassQueue. The question is a RolePassRead, and the
// answer a RoleLeaseRead.
const RolePassReadSubject = "envoy.roles.v1.pass.read"

// RolePassMailSubject is the subject on which the role service tells every listener of every project that mail
// waits for a role whose holder claimed it through a listener. Each of them hears it, and the one that delivers
// to that session reads the mailbox. An edge listener and the listener beside Dispatch do not hear it. The word
// is a RolePassMail, and nobody answers it.
const RolePassMailSubject = "envoy.roles.v1.pass.mail"

// RolePassMail says that mail waits for a role, and which session holds it. It names no other project
// than the role's own, and holds no text.
type RolePassMail struct {
	HeldRole
	Session string
}

// DecodeRolePassMail reads the word that mail waits. It ignores a key that it does not know.
func DecodeRolePassMail(raw []byte) (RolePassMail, error) {
	r := readRolePass("role pass mail", raw)
	r.keys([]string{"role", "project", "holder_epoch", "session"})
	mail := RolePassMail{HeldRole: r.heldRole(), Session: r.session("session")}
	if err := r.failed(); err != nil {
		return RolePassMail{}, err
	}
	return mail, nil
}

// EncodeRolePassMail writes a word that DecodeRolePassMail takes back.
func EncodeRolePassMail(mail RolePassMail) ([]byte, error) {
	return checked(heldRoleCall(mail.HeldRole).text("session", mail.Session).bytes(), DecodeRolePassMail)
}

// RoleGroupNumberHeader names, on a call that the listener or the role service passes on, the number
// of the group's record by which it was passed on (RoleGroupState.Number). A receiver that knows a
// lower number reads the record again at once. It never takes the number for one that it has read,
// since a false one would stop the group. ParseRoleGroupNumber reads it.
const RoleGroupNumberHeader = "Envoy-Role-Group-Number"

// RoleSideChangedHeader says, on the answer to a call that was passed on, that the side which got the call does not
// serve the group either. Its value is the number of the group's record by which that side judged, as
// ParseRoleGroupNumber reads it. The answer itself is the one of a call that is unavailable, so whoever does not know
// the header tries again. Whoever knows it reads the record at the leader, and then serves the call under the same id
// or passes it on once more.
const RoleSideChangedHeader = "Envoy-Role-Side-Changed"

// RoleMoveHeader says that a mover copied a role message into the log of the listeners. Its value is the number of the
// group's record with which that move began, as ParseRoleGroupNumber reads it. Only a mover writes it. Whoever stores
// a message for a caller leaves out what the caller says under this name: a message that carries it can be left out
// when its group goes back.
const RoleMoveHeader = "Envoy-Role-Move"

// RoleMoveNameHeader has the name of the message that such a copy carries: one digest of its sender, the sender's id and
// its role. Only a mover writes it, and it counts only beside RoleMoveHeader.
const RoleMoveNameHeader = "Envoy-Role-Move-Name"

// RolePassRead asks a listener who holds a role. Caller is the caller that the role service verified,
// as in a RolePassRequest: the listener's answer hides a holder that Caller may not see.
type RolePassRead struct {
	Role    string
	Project string
	Caller  VerifiedDelegatedCaller
}

// DecodeRolePassRead decodes a question who holds a role. It ignores a key that it does not know, so
// that a neighbouring release may add one, and refuses a missing or wrong value.
func DecodeRolePassRead(raw []byte) (RolePassRead, error) {
	r := readRolePass("role pass read", raw)
	r.keys([]string{"role", "project", "caller"})
	var question RolePassRead
	question.Role, question.Project = r.roleName()
	question.Caller = readPassedCaller(r)
	if err := r.failed(); err != nil {
		return RolePassRead{}, err
	}
	return question, nil
}

// EncodeRolePassRead encodes a question that DecodeRolePassRead takes back.
func EncodeRolePassRead(question RolePassRead) ([]byte, error) {
	if err := checkRoleCallerText(question.Caller); err != nil {
		return nil, err
	}
	return checkedRoleRecord(map[string]any{
		"protocol": rolePassProtocol,
		"role":     question.Role,
		"project":  question.Project,
		"caller":   question.Caller,
	}, DecodeRolePassRead, question.Role, question.Project)
}

var roleGroupNumber = regexp.MustCompile(`^(?:0|[1-9][0-9]{0,15})$`)

// ParseRoleGroupNumber reads the value of RoleGroupNumberHeader, which is the number in plain decimal
// digits, and false for a value that names no number.
func ParseRoleGroupNumber(text string) (uint64, bool) {
	number, err := strconv.ParseUint(text, 10, 64)
	if err != nil || !roleGroupNumber.MatchString(text) || number > JSONSequenceMax {
		return 0, false
	}
	return number, true
}
