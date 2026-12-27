// Package nativeclient is Envoy's native session library on nats.go: the Go library through which
// a session connects to NATS directly in the session account, takes only the frames that pass the
// frame-acceptance rule, reads what it missed through the catch-up service, hands each message to
// its host with its verified origin, dead-letters each copy it refuses permanently, and commits
// each receipt to the context's position in envoy_session_positions. The machine also reads each
// role mailbox a context holds in stored order, shows the host each gap in it, and sends the role
// service each role receipt, one at a time, a refused role copy's as a refusal receipt, whose dead
// letter the role service stores. A Session takes a role from its granted claim's canonical answer
// (SessionConfig.Roles, Session.HoldRole), reads the role's frames on the context's live subject
// with no role subscription, and reads a role mailbox in order through the ordered role read on the
// context's connection, page by page within its RoleBuffer, giving the host nothing of a page
// before that page's answer. Each hold of a mailbox at a pair at which the context did not hold it
// reads the mailbox to its tail from the handled position the claim answer names, and so does each
// reconnect and each new mailbox identity, from where the mailbox's stored order is passed.
// An unavailable role page releases none of its frames or gaps and keeps that read owed.
// Its retry starts from the then-current released head under a new request id, after at least
// retry_after_ms and Periods.Retry. The full integer interval is retained across timer arms bounded
// by the largest whole milliseconds a time.Duration holds. A disconnect keeps a known unavailable
// wait, including its current deadline and remaining arms, until it elapses or a new pair or stream
// identity ends that traversal.
// It moves the session from one context to another in the scope change's order. The new context reads
// a role mailbox that both hold, and takes its messages, once the old one has no host call of it open,
// no report of it that the host has not saved, and no receipt for it owed. The first two wait for the
// host without a limit. A receipt is owed until its answer, a newer claim, the old connection's end or
// two Periods.Heartbeat since the change. The session has one host call of a role mailbox open at a
// time, in whichever context, and a receipt waits for no other context. It retires every context when
// the session itself ends.
//
// Its core is Machine, the client state machine of a session's native contexts. The machine does
// no I/O: whatever drives it feeds it Inputs, each stamped with the moment it happened, and carries
// out the Effects it returns, so a session's NATS connection and a test that replays the
// delivery-promise model's traces drive the same rules.
//
// A catch-up frame's retention gap goes to the host before its copy, only after the frame passes
// mailbox, stream identity and attempt-chain acceptance. Each attempt reports its own gap once.
// Registration markers activate only when their source sequence and native.RegistrationStream of
// their source identity match the registration pair returned by the service.
// Session preserves a tail result's restored_through, including zero, at a stream replacement and
// at a restart under that same identity, whether or not the context has activated, and across a
// change of registration pair. The first registration marker in force above that boundary, and above
// the mailbox_seq that the context held when its view last started again, activates the context. No
// rebuild_complete marker does: fan-out's rebuild stores the marker of the registration in force at
// the boundary before each rebuild_complete.
// The position record holds the activation (native.NativePosition.Activated), since the marker can
// leave the mailbox before a restart. A start takes it only where its first registered tail answer
// names the record's mailbox stream and registration pair.
// The merged view is read again from read_seq 0, the context not activated, under another mailbox
// stream or registration pair, and at a further marker of its own pair once it is activated: the
// pair can have moved and come back since, and the copies that only the merged view holds stand
// before the marker that fan-out then stores again.
// A stored gap marker passes only after the host records its report, with outcome gap and no source
// movement: read_seq passes it in its reading view, and mailbox_seq passes an own-mailbox marker.
// Earlier-view markers move no read_seq, and earlier-stream markers move nothing. Frame-carried
// and answer-carried retention evidence moves no cursor by itself. A restarted view passes finished
// own items at or below saved mailbox_seq in order, without another Handle or ReportGap, under the
// same stream identity. Newly eligible sibling copies still reach the host.
// Registration, rebuild_complete and term markers account for their place without handling mail;
// activation still requires the matching registration marker above the saved floor and restore bound.
// Gap.ReloadableIssueState names current Dispatch issue state from the context's applied follows.
// It is a reload hint, not recovered mail; a role mailbox's gap has no such state.
//
// A tail check or a registration that meets a missing, lost or retired head is answered with a
// challenge. The machine reports the challenge's gap to the host first, keyed by its binding's
// record key, asks the host whether a missing head is a new context (Host.ContextIsNew), and only
// then registers under a new change id that acknowledges the challenge. A challenge over the
// creation record that catch-up stored for the context's own acknowledged registration, after the
// host answered new for that context in this run, takes no second question and no report: the
// machine registers again at once, acknowledging it under a new change id. A context_unknown marker
// is reported keyed by its loss. A withheld item is passed with outcome gap. Host.WithheldCopies
// gets each request's count when that request ends or is cut, including a newer-format wait,
// disconnect or session end; it needs no later request. A copy whose envelope's source
// native.PublisherSourceAllowed refuses on its Envoy-Origin-Subject is refused permanently as
// forged_source.
// Before the first Handle of each context start, including role delivery, Host.SavedSourcePlace
// receives the saved source position or nil and must return. Until it has, the machine keeps every
// copy in its queues, so a barrier or a change that comes meanwhile applies to it. The notification
// runs off the owner loop, takes the session's cancellable context, has no answer or retry, and is
// not repeated on a reconnect or view restart. Session copies, including predecessor copies, carry
// Copy.Source; role copies carry nil. The host records each session copy's source even for
// already-applied mail.
// After accepting a stored context_unknown marker naming the reading context itself, the machine
// stops session and role delivery and checks the tail immediately. A registered answer resumes
// without another registration or view restart; a challenge follows report-before-registration
// recovery. Markers naming another context or an ended session impose no such barrier.
//
// A tail answer that offers predecessor mail starts an inherited read, before or after activation.
// Its frames are accepted only as catch-up frames of that pending request, for the predecessors its
// answer covers, in its sequence chain. Each copy goes through the host's durable record, or a
// refusal through catch-up's dead-letter intake, before the next tail check or inherited read
// reports that predecessor's progress past it. An explicit bad_request or copy_not_found answer
// instead completes that copy as excluded; catch-up writes the progress key through its existing
// sent-through validation. Predecessor copies move neither read_seq nor mailbox_seq. A
// predecessor's retention gap item, which catch-up sends in place of a copy that is not for the
// successor, is reported as a retention gap of that predecessor's mailbox at the item's sequence,
// and that predecessor's progress passes it only once the host answers. A retention gap on the
// frame of a predecessor's copy is reported before that copy in the same form, at the copy's
// sequence. A run reports each such gap once, in whichever form it comes again and to whichever
// context. A page larger than the live buffer is taken as handled prefixes, each followed by the
// same page from its reported progress. A truncated prefix that moved no progress waits
// Periods.Retry before the next attempt. During that wait a wanted own-mailbox read can run; it
// finishes before the inherited retry sends.
//
// A refused copy holds the context's later copies until its dead letter is durable. Only
// copy_not_found and bad_request permit record-free exclusion: CountDeadLetterRefused counts the
// code, SessionConfig.Logger gets one error naming the copy, an own-session copy writes its
// position past the copy at once with outcome accounted and awaits that write's acknowledgement
// before later work passes it, and a predecessor's completed contiguous prefix is reported as
// progress without moving the successor's own position. Other known nonfinal codes (not_native,
// restricted_lane, subject_not_visible, other_project) keep the copy held, count each answer,
// write one unexpected-answer error per stored copy per context run, and retry after
// Periods.Heartbeat; an unlisted code fails strict decoding and retries after its answer wait.
// Pending host work and nonterminal dead-letter answers remain barriers.
// A lost progress request leaves the same completed prefix reportable in a later tail check or
// inherited read, including when the predecessor returns the excluded copy again.
// A copy that the host ends as unopened (HostUnopened) takes the same path in its turn, with
// native.UnopenedReason as its dead letter's reason: once that is stored, an own-session copy is
// written with outcome gap and the source pair kept, and a predecessor's progress passes it. One
// that has left the stream has no dead letter, and copy_not_found passes it as above. A role copy
// ended so sends a refusal receipt of that reason under the pair the copy came under.
//
// A message that the host holds back does not hold up a change of scope. The old context ends its
// open host calls and unsaved reports, and for at most two Periods.Heartbeat its owed position
// writes, dead letters and role receipts; a message whose last answer is wait or an error stays
// unhandled and goes to the new context. An accepted, unfinished copy is kept over a lost
// connection, a new start of the view and a change of scope until the view brings it again or
// passes its place. It then goes to the host in stored order, where the new context's access and the
// topics that its registration asked for admit it, also when catch-up answers that another
// instance's registration is in force and names none of its topics; one of an earlier stream
// identity goes first and moves no position. A return to a scope that the session still leaves is a
// new run of its context, with a start's own SavedSourcePlace call, once the earlier run writes no
// more and its sent retirement is answered.
//
// An envelope with no format field is format 1. Supported envelopes are decoded strictly; a
// malformed one is a permanent refusal. A higher format blocks later work for that context with
// no receipt, position advance or dead letter. CountNewerFormat counts it and Host.WaitsForNewerReader
// reports its verified origin and identity, once per Machine for each mailbox stream, subject and
// sequence. Reconnecting reads it again without repeating the notice; a new Session reports it
// again if its reader is still too old. No timer retries the copy.
//
// Start runs a Session, the machine on a real NATS connection for each of the session's contexts,
// dialled through natsdial with the context's reply prefix as its inbox prefix and named with the
// host's name and this binary's build (buildversion.ConnectionBuild). Each connection
// subscribes only the context's live subject, the session's agent-stream control subject and the
// one-token subjects of the context's reply prefix. One goroutine owns the machine: every message,
// answer, timer and host answer becomes an Input stamped on the session's Clock, and the effects
// run in order, a request going out on a reply token of its own, whose reply the session takes
// only as the answer that request expects. Start and ChangeScope read the context's exact position
// key and confirm a stored record at the stream's leader. A return to an earlier scope recovers
// that surviving key through its registration pair and mailbox identity, not a fresh position.
// A first write after an absent read reconciles a conflicting stored record before it retries.
// A conflicting record under another mailbox identity requires a fresh tail check of its pair
// before any read; an answer to a tail requested before the record was found cannot confirm it.
// Every position write is conditional on the revision held (positions.UpdateNative). The session
// writes presence and redials lost connections on its own periods, moves scope (ChangeScope), and
// ends by retiring every context at once (EndSession) or suspends with every context registered.
// Agent-stream request replies stay deduplicated while connections overlap and until the last
// link drains deliveries received before every older link closed. The recent-request cache is
// separate from that lifetime; its size cannot evict replies an overlapping connection may hold.
//
// A context's follows and unfollows (Follow, Unfollow) go one at a time in the order called, each
// context apart from the others, under one change id of 128 random bits that every attempt keeps.
// A registration, a follow or an unfollow whose canonical request fits
// native.ContextPartRequestMaxBytes is that one request; a larger one goes as part requests, which
// carry its topic texts and a registration's staged authority parts, each within that bound, and
// then its manifest. A lost answer sends again the request it lacks; while the next attempt cannot
// go, as during a challenge, the attempt is dropped, so no later part or manifest of it goes, and
// the next attempt sends every body again from the first. A text_missing or authority_missing
// refusal stores every text and part again and commits again. Every attempt keeps the change id.
// Each answer is bare and names the change: a part answer, a registration's result, a commit or a
// refusal word; a NATS Services error 400 of bad_request, private_subject or restricted_lane ends
// the change (TopicsRefused, ServiceRefused). The follows the session holds, which its view shows
// and every later registration sends, take a change only at its commit. A follow, an unfollow, or a
// running session's retirement of a scope change's old context refused retired or unknown is not
// final: the context checks its tail first; where the tail answers with a challenge it reports that
// gap, registers again under a change id that acknowledges it with the follows it holds, and sends
// the change again, and where the tail answers that the context is registered it sends the change
// again with no gap. At the session's end, and at its suspension, every pending change ends with
// ErrEnding and no body of it goes after, and a retirement's refusal at the end is final.
// UnfollowInEachContext drops one topic from every context the session holds, including inside
// Handle for subscription.removed. Its recovery ReportGap may run during that Handle only when
// called with Handle's ctx or one derived from it; with any other ctx the recovery waits for the
// Handle. No other Handle or ReportGap of that context may overlap; ContextIsNew keeps its own
// contract.
//
// A session's own sends (Send) go into ENVOY_NOTIFICATIONS on the current context's connection
// under a publication id of 128 random bits that every retry of the send keeps (NewPublicationID),
// with package publish's answers for each acknowledgement. Each call of an agent's send takes one
// charge of the sender's budget through the catch-up service before it publishes, a call again
// under the same id included, and no answer of the stream gives it back. A send whose charge goes
// unanswered, or is answered unavailable as a sender's empty budget is, publishes nothing and may go
// again under the same id after the wait it names. An envelope that does not validate, one with a
// blank payload_summary and so no text to read among them, a subject that is not a concrete one
// under notifications., and a message past the source admission limit are refused with no charge; a
// one-line envelope, whose payload_summary is its whole text and which carries no payload, goes.
//
// The package reads and writes every wire type through listenerwire and listenerwire/native and
// defines no second copy of them. Like natsdial and publish, it is a public package, so the daemon's
// module, which Go's internal rule keeps out of this module's internal packages, can import it.
package nativeclient
