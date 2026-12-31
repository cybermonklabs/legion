// Package nativeclient lets a Go program take part in Envoy as an agent's session does: it stays
// present, holds roles, gets their mail and the session's own over NATS and confirms it.
//
// # The parts
//
// A Session dials a Connection, sends the session's heartbeat and runs one loop for each role that its
// Host names. A role's loop claims the role, reads its mailbox and confirms what the host has handled. It
// knows nothing of NATS: it reaches the services by the two steps of a Connection, Send and Answer, so
// every rule is tested without a server. What the host has, what it put off and how many "not now"s it
// gave stand behind one lock, which each answer of the host takes: so the choice to start a call and the
// number that the call carries are one step.
//
// A start, a new connection, new rights and a lost lease all go one way: claim, then read from the first
// copy. Nothing is stored here. After a restart the mailbox says what is unread, and the host's own record
// says what it has handled. Only a role that the host has heard is lost waits for the host to ask for it
// again.
//
// The session's own mail has one loop more, where Config.Mail asks for it. It says what the session follows,
// takes each message from the text that comes live or from a page, and confirms with one number how far all is
// handled. The host stores what the session has to know after a restart, and gives it back in Config.Mail.
//
// The library shows nothing, stores nothing for its host, and does not choose between the listener's path
// and the native one.
//
// # What a host has to do
//
// No test of this package can hold these for a host:
//
//   - It never shows or records a later item of a role before an earlier one that it has not answered. It
//     may put several into the agent's queue at once, in order. If one cannot be put there, it puts none
//     behind it.
//   - It takes items back from the end: it answers NotNow for one only once it has taken every later one
//     out of the queue. If it cannot, the earlier ones stay and are shown too. Only an item that the agent
//     must not see any more is taken back in any case.
//   - After a NotNow it answers NotNow for each later item that it has, and for each item whose PutOffs is
//     lower than the last number that it was given back. Until it has that number, it shows nothing that
//     comes later than what it put off. An item that it has handled before keeps its own answer.
//   - It answers for its own failures. If it fails after it has taken an item, it answers NotNow.
//   - It answers Handled only once its own record is durable. The record lasts through a restart and a
//     restore of NATS, for at least 72 hours after the handling and the clocks' margin, with no limit on
//     the number. It keeps a refusal for good too, and the same item gets the same answer when it comes
//     again.
//   - It returns from Give and from Tell at once. While it does not, the role gets nothing more, and hears
//     no word either, and Stop, End and Close wait for it. While
//     Config.Presence does not return, no heartbeat goes out, and the session soon looks gone.
//   - It forgets the number that answers gave it when it starts a new Session, which counts from 0.
//   - It answers a gap that it has shown before with Handled.
//   - It keeps the last word of each role itself. A Claim for a role that the session holds already brings
//     no new one.
//   - It gives Stop and End a deadline where its program has to be gone sooner than the session's own bound.
//   - Once it hears WordLost or WordNotAllowed it shows no more of the role's mail, and answers NotNow for
//     what it has not shown.
//   - For the session's own mail it stores each SessionNews in one write, and hands on every change that it
//     stored before that write before it answers it. A message that it knows it answers as it did before, also
//     where it comes under another number. It signs in anew once it hears WordRightsWanted. It calls Stop where
//     its program ends and the session goes on later, and End only where the session is over for good.
//   - It names the native path for an agent only in a build whose library carries both parts of session
//     mail. The second part is the mail of a replaced session, a project that is taken away, CI events that
//     come as references, and the move. For a role's agent the library has to carry role mail as well. This
//     package carries role mail and the first part of session mail, and not the second.
//
// The package's Bazel target names each package that may import it. A program enters that list only with a
// build that carries the commit it is made from (buildversion.commit), since operators find a program by
// the build in its connection's name. The step that releases it reads the stamp of what it built, as
// release.yaml does for the listener with go version -m, and the image's Dockerfile for the delivery probe.
//
// A program that can take role mail, because it names a role in its Config or calls Claim, enters only once
// main refuses every source but "agent" or none from a session, a daemon and an operator. The library hands
// the source of a role's message on as it came, and does not check who may state it. roleMailPrograms in
// internal/textcheck names each program that takes role mail, and a test there refuses any other that does.
package nativeclient
