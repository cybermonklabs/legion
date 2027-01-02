package natsgrant

import "github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"

// Program is the whole grant of a program that follows topics under name (package program) and contextID, the
// context id of the rights that it states (program.Rights): what NativeSession gives an agent for the read
// service, and the live subject on which its mail is repeated. Its calls say what it follows and that it is
// still there, and read, confirm or refuse what came for its name. It can send no message, reach no role and
// call no store.
//
// The call read brings the full text of a message that came for it, and also stored messages of a topic that
// it does not follow, since NATS sees one subject for both. The read service judges each message by the
// stated rights, so neither brings a private project's message or the mail of another.
func Program(name, contextID string) (Permissions, error) {
	grant, err := readServiceCaller(name, contextID)
	if err != nil {
		return Permissions{}, err
	}
	live, err := native.SessionLiveSubject(name, contextID)
	if err != nil {
		return Permissions{}, err
	}
	grant.Subscribe = append(grant.Subscribe, live)
	return built(grant), nil
}
