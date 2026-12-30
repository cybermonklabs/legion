// Package markowner is the loop of an owner of suspended agents: it sets, keeps and ends their marks, and says
// in the owner's record which agent may be frozen and which must start.
//
// The program that owns the agents keeps the record, behind Records. It asks for a change with the methods of
// marks.Agent (Suspend, Start, ReportBack), in the same write as its own fields. It freezes an agent only
// while the record has it as marks.AgentSuspended, and starts each one that the record has as
// marks.AgentStarting. The loop knows nothing of how a program freezes or starts an agent. After a loss of the store
// of marks every agent that slept is starting at once: to start them in batches is the program's part.
//
// # A pass
//
// The loop makes a pass when it starts and every 30 seconds:
//
//  1. It asks which store of marks there is. Where an operator has said there that the owner is gone, it takes that away
//     at once, whatever its records say: until then no agent of it freezes.
//  2. It looks at the mark of each agent that is not at rest. A mark that the record has from another store is lost:
//     the loop writes it again under a new id, and the agent is started. A suspend that is still in progress is given up.
//  3. Where the complete key does not name the store, it reads every record, and writes the key once each one allows
//     it (marks.Agent.AllowsComplete). A row that cannot be read holds back this key alone, and so does a mark
//     that cannot be written in another store than the one in its record. A mark that nobody can read holds it back for
//     one pass, and then its agent is started without it. Until the key is there, a missing mark of any session counts
//     as standing, so roles are held longer and never less.
//  4. It looks at both answers of each agent that is not at rest. Once its agent runs and its mark is over, the record is
//     at rest as soon as neither answer is left for sure (marks.Left), and no new suspend takes a mark before that.
//  5. It has its reader bring every mark from the first one again, once that one has brought all before it or stands still.
//     Set back earlier, by this process or another, it would never come past its first values.
//
// A mark can stand that the record of its agent does not name: an old process has written it late, the servers have lost
// its end, a server is behind, or the record has come back from before the suspend. In the last case the agent is frozen.
// So the loop notes that mark in the record, and ends it only after the agent's next report (marks.Agent.Adopts). An answer to
// a mark that the record does not know is noted in the same way. Until that report no end of the owner's goes out for the
// agent, whatever a look finds, since one can bring any other value in the place of that mark. What the owner owes stays in
// the record. Only a mark of an agent that the owner has no more, or that it deletes, ends at once. marks.Agent.OwnEnd is the
// one rule for all of this.
//
// It judges what its readers bring between two passes in the same way. It finds a key first, then reads the
// record, and then does what marks.Agent says about the two: with the other order, a paused process of the
// owner could end a mark that its successor has set since.
//
// A value that a server could not give in time says nothing, and neither does a row that the record could not give in
// time. After two in a row a pass leaves the other keys of that kind to the next one, which begins where this one
// stopped.
//
// # No mark without a record
//
// An owner cannot find a mark whose session it does not know: its reader leaves out a value that its server cannot read,
// and stops before a block that the server cannot open. So no such mark may come to be.
//
//   - The record of an agent is no longer at rest before its mark is written, and it owes an end until the store has taken
//     the owner's own, which the owner writes once the agent runs. No start, report, deletion or other mark takes that
//     away. No look proves an end by itself, also not one that finds the end of somebody else: a server can be behind or
//     unable to read a mark, and an older process of the owner can be about to write. The store refuses the end where the
//     key holds anything newer than the look has found, and then it stays owed. No agent waits for that before it starts.
//   - The program removes a record only once it is at rest, also for an agent that it deletes (marks.Agent.Delete).
//   - An end stays in the store for 72 hours, and refuses each write of a mark that was decided before it. A write goes
//     out only over the connection of its look, which never comes back once it is closed (markstore.Connect), and the
//     server closes each one within 15 minutes. So none arrives after the end has gone by its age.
//
// # What ends an answer, and what an operator's end is
//
// A service keeps its answer until it finds the end of the mark that the answer names, since a missing mark can also be
// one that the servers have lost. That end can go by its age, or another mark take its place, before the service has
// read it. So the owner looks at both answers once the agent runs, and owes the end of an answered mark again as long as
// an answer to it is left. The record says that one can be left (marks.Agent.MayHaveAnswers) from before the first write of
// a mark until two looks have found none. An answer about an agent at rest, or about a session that the owner does not
// know, leads to the same look. The reader brings such an answer once. So the record says that one is left before anybody looks,
// and each pass of each process goes on from that. A session without a row gets one for it (Records.Load). An answer that no
// record could take is tried again in each pass of the process that has heard of it, until one has. No end takes an
// answer away that names no mark. Its service does that, and the record waits for it.
//
// What a look has shown before another process found an answer proves nothing. So the record itself asks for the two looks
// (marks.Agent.RestID), each answer that any process finds takes that question away (marks.Agent.Hears), and only looks
// for the question that is still there bring the agent to rest. A look at both answers notes one that it finds before anything is
// decided by it, also where the other could not be read: the second look can come to an agent at rest, and say nothing of it.
//
// The key holds one end. So the owner writes the end of a mark over that of another one only once two looks have shown that no
// answer waits for that one. Where an answer does, the owner owes that end first.
//
// The end of a mark by somebody else stays in the store until the owner writes over it. So the record owes the owner's own
// write of that end, with its reason, also where the store has refused it or its key is lost (marks.Agent.OwedEnds). A look can
// also find such an end over an agent that is away, whose record is from before that mark. It is no end of the present suspend.
// So the owner notes it, and then writes the mark that keeps the agent's roles over it. A suspend that has no mark yet is given
// up for it instead.
//
// The last end that the store has taken stays there while an answer waits for it, whatever else is owed. It is written again only
// once half of its time is over.
//
// The owner looks at both answers before the first mark of a suspend, too: its record can be from before a suspend that
// they are about. An answer counts as gone only once a second look, begun marks.SecondLookAfter after the first one, has
// found the same (marks.Left.Judge). A suspend gets its mark only then (marks.Agent.FirstMark). A service that removes its
// answer leaves the number of that removal for an hour. A look that shows an older number than this process has seen in its last
// two passes says nothing, from whichever look or reader that one came. So an answer that the servers lose without a word is gone
// two passes later. The next answer can have a lower number than the lost one, so one that was found since the look began counts
// whatever its number is.
//
// An operator ends the suspend of a session, whatever mark that end names, also before the suspend has one. The record
// keeps the time of that end before anything goes over it, and owes the owner's own end from then on. So an operator's
// end in the store without its time in the record is one that nobody has answered, and the last one says nothing about a
// later suspend where servers bring it back. The record has the time of the last one alone. A server that still shows one
// from before it starts an agent for nothing.
//
// # The record and the runtime
//
// An agent can sleep although its record says that it runs or is suspending: the record has come back from before the
// suspend, or a suspend from before that takes effect only now. Its mark can be lost as well, and then no look finds
// anything. So the program compares the two, and saves marks.Agent.FoundSuspended for an agent that is suspended. Where
// another process has changed the row meanwhile, the save is refused, and the program compares the new row in the same way
// before it hands it out:
//
// - in each pass, before Records.Sessions answers, for each agent that its runtime lists, also one without a row. Later in
// the pass complete is written by the records, and from then on a mark that is lost keeps no role;
// - in Records.Load, for a record that says that the agent runs or is suspending. So no end of the owner's own is written
// while its agent sleeps, and no answer from before a restore freezes the agent.
//
// It reads the record first and the runtime second, and saves on the record that it has read: the other way round, a
// suspend in between looks like such an agent. Where the runtime gives no answer, or is still changing the agent's state,
// nobody knows that the agent runs: Sessions and Load say so with an error, and the record stays as it is.
//
// An agent that the program itself keeps suspended for something else, as for maintenance, is compared too, and the program
// saves marks.Agent.FoundHeld for it. That leaves the record alone where the maintenance explains the sleep. It explains none
// where the owner could end a mark of the agent: a record can have come back as suspending, and once that suspend is given up,
// the mark under which the agent sleeps would end. A record that is starting already is not saved again, unless the program has
// started the agent since: each save would ask for another report. The program starts the agent only once the maintenance is
// over, whatever the record says. It starts none that it deletes.
//
// The program starts each other agent that the record has as starting. It compares that one too, and starts it again where
// the runtime still shows it suspended: a start can have had no effect.
//
// # Reports
//
// The record waits for a report of the agent after each start, and after a look that found a mark that it does not name, or
// an answer to one.
// Each time marks.Agent.ReportID is a new id. The program notes that id once it has read the record, and calls
// marks.Agent.ReportBack with it once the agent has sent a call after that, and after its start. A report under an earlier id
// changes nothing: the agent can have sent it before it went to sleep, or before the record came back from a backup. A record
// that comes back can wait for a report under an id that the program has noted once and answered, or replaced since. So the
// program notes the id of each record that it reads, whatever it has noted before.
//
// # Side by side
//
// In a pass a process works on up to 32 sessions at once, and so it does on those that each reader brings, with
// one act at a time on each session. Any number of processes of one owner may run the loop: each change of a
// record and each write of a key is conditional on what was read.
//
// With 21,700 agents asleep, and 5 ms added to each look and to each read of the record, a pass took 25 of its 30
// seconds. A pass loads each row three times, and a fourth time while complete is missing, so a record that never
// answers takes 15 or 20 of them.
//
// # The order within an act
//
// The look comes before the session's turn, so that a store that gives no answer holds no wake of the session back.
// Where the record has changed under a look, the loop judges the same value by the new record: another look could find
// an older one, and a wake would be lost.
//
// A record names a mark before the loop writes it, as its open one beside the one in force. So each mark that a process
// has sent, or can still send, has a name in the record, and an end of either one ends the suspend, also where somebody
// ends a mark right after a process has written it and stopped. Once a look or an answer says that the open mark stands,
// it is the one in force. Another store gets another open mark, and nothing else puts one in its place.
//
// An agent that is suspending has one mark in all, written once by the process that has put its id into the record. In each
// later state that id is one whose end is owed, and never one to write. Where that mark is lost, or two looks do not show
// it, the suspend is given up. The program can suspend the agent again later.
// A second write would not be safe: the first can have landed, been answered and been lost, and that answer would freeze
// the agent over mail that came in between. The open mark of an agent that sleeps or starts is written again by every
// process, under the same id. It starts the agent once it stands, so no answer to it freezes anybody.
//
// A look can be older than the record. So it can open a second mark while the one in force stands, and then the next look
// that shows the one in force leaves both alone.
//
// An older value counts as missing, and a missing one only once a second look, begun 5 seconds after the first one, has
// found it again: a server can be a moment behind. The mark of an agent that sleeps or starts needs no second look, since
// the store refuses a write over anything newer. That it refuses one says something about the key only where the key has
// changed, and not where a right is missing.
//
// A suspend that is given up ends its mark at once, but takes at most a second for it, since what the reader brings
// next waits meanwhile, a wake of another session among it. The record owes the end, and the next pass makes it.
//
// The reader begins anew at the end of a pass, since right after a loss of the store that can take long to answer. The
// complete key is written by what the records say and not by how the looks ended: a look can end well and leave a mark
// to another process or to the next pass.
package markowner

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

// ErrChanged is wrapped by the error of a Save whose record is no longer the one that was read. The loop then
// judges what it had found by the new record.
var ErrChanged = errors.New("the owner's record has changed since it was read")

// ErrUnknownState is wrapped by the error of Records.Sessions where the runtime did not give the state of every agent. The
// sessions come with it. The pass works on them, and leaves complete as it is, since an agent can sleep against its record.
var ErrUnknownState = errors.New("the runtime does not give the state of every agent")

// Records is the owner's durable record. Its methods are called from many goroutines at once: up to 32 for a pass, 32
// for what each of the three readers brings, 32 for the second looks at each of the three kinds of key, and one for
// each call of Loop.Look.
//
// Each call, and each Save of a Row, has a deadline of 5 seconds and must return once its context ends. One that runs
// out of time counts as no answer, and can have landed all the same: the loop reads the row again before it decides.
// After two in a row a pass leaves the other rows to the next one, as it does with a store that gives no answer. What a
// reader has brought is worked on to its end.
//
// Each answer shows every save that ended before the call began: no cache, no read replica and no snapshot from
// before the call. An older answer can show an agent that sleeps as one that works, and complete would be written
// while its mark is missing.
//
// Sessions begins a pass. The program first compares its records with its runtime (see "The record and the runtime"). Then it
// names each session whose agent may not be at rest (marks.Agent.IsAtRest). It names a session whose row cannot be read too,
// and does not fail for it, since one such row would otherwise stop the pass for every agent. Load of that session fails, which
// holds complete back and nothing else. Sessions at rest may be among them.
//
// Where the runtime does not give the state of every agent, Sessions returns what it has with ErrUnknownState: the pass works
// on those sessions, and complete stays as it is. With any other error the pass ends.
//
// Load reads the record of the agent that has session. One that says that the agent runs or is suspending is compared with the
// runtime first, and is an error where the runtime does not say (see "The record and the runtime").
//
// isKnown is false only where the owner knows that it has no such agent any more and nothing is left to do for one: it has no
// row for session, and the runtime that runs the agents lists none. The loop then ends a mark that stands for it. A missing row
// proves nothing by itself, since the record can have come back from before the agent was made. The program then makes a row
// for an agent that its runtime lists, or answers with an error, and the mark stands. A record that could not be read is an
// error too. The row of an agent that the owner deletes stays, and is known, until it is at rest (marks.Agent.Delete), also
// where the runtime lists that agent no more: what the owner owes is in that row alone.
//
// row is one that Save makes where isKnown is false: its record is of an agent that the owner deletes, and it holds nothing but
// what is owed for that session. The loop asks for that where a mark or an answer for such a session is left, since nothing
// else would lead a later process to it. Its Label is empty. The program starts nothing for it, and removes it once it is at
// rest.
type Records interface {
	Sessions(ctx context.Context) ([]string, error)
	Load(ctx context.Context, session string) (row Row, isKnown bool, err error)
}

// Row is the record of one agent as Load read it.
//
// Label is what the agent's mark shows to people: the machine and the title. The loop makes both fit for a mark, which holds a
// limited length and no control characters.
//
// Save writes agent in place of what Load read, or returns ErrChanged where the row has changed since, in any field. The loop
// calls it once at most. why says what the loop found where it starts the agent, gives its suspend up or takes a mark that the
// record did not name, as "mail: refused: not_owner" or "mark: ended: operator", and is empty otherwise. A program that must
// act on a new state wakes itself in Save, and calls Loop.Look only after Save has returned.
type Row interface {
	Agent() marks.Agent
	Label() (host, title string)
	Save(ctx context.Context, agent marks.Agent, why string) error
}

// Keys is the owner's side of the marks and their answers: a markstore.Owner.
type Keys interface {
	Store(ctx context.Context) (string, error)
	Look(ctx context.Context, kind, session string) (markstore.Look, error)
	Changes(ctx context.Context, kind string, wait time.Duration) (markstore.Brought, error)
	Restart(ctx context.Context) error
	Set(ctx context.Context, store string, at markstore.Look, mark native.Mark) (uint64, error)
	SetComplete(ctx context.Context, store string, at markstore.Look) (uint64, error)
}

var _ Keys = (*markstore.Owner)(nil)
