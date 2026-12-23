// What the module's record of this Oh My Pi process's own events (`OmpLiveRuns`) gives the reader
// of one session's records (`OmpAgentStreamTools`): its subagents' runs and reads, the work the
// serving process saw start, and what the process keeps of the servings it left.
import type { AgentWorkOwned, AgentWorkServed } from "@legion/pi-shared/agent-work";
import type { OmpLiveRun } from "./omp-jobs";
import type { OmpLiveProgress } from "./omp-live-binding";
import type { OmpLiveCut } from "./omp-live-ended";
import type { OmpLiveEarlier } from "./omp-live-records";
import type { CallResult } from "./omp-turn-rules";

/** What this process's own events say of one session (`OmpLiveRuns.source`). */
export interface OmpLiveSource {
  /** The runs of the child `id`, oldest first: empty for one whose own binding took its session
   *  but started none, undefined for one no event of this process reported. */
  readonly runs: (id: string) => readonly OmpLiveRun[] | undefined;
  /** The active branch of the child `id`'s own session, read off its binding in this process;
   *  undefined where none reports it. */
  readonly entries: (id: string) => readonly unknown[] | undefined;
  /** Any entry of the child `id`'s own session by its id, one off its branch included, read off
   *  its binding's session manager (`getEntry`); undefined where no binding reports the session.
   *  It throws where the release refuses the read (an entry behind the newest compaction's
   *  cut). */
  readonly entry: (id: string, entryId: string) => unknown;
  /** When the child `id`'s own session's header was written, read off its binding in this
   *  process; undefined where none reports it. */
  readonly openedAt: (id: string) => number | undefined;
  /** Whether a binding of this process reports the child `id`'s own session (`entries`), asked
   *  without reading its branch. */
  readonly reported: (id: string) => boolean;
  /** The call results the binding of the child `id` heard end that its branch may not hold
   *  yet. */
  readonly results: (id: string) => Iterable<CallResult>;
  /** A read of the child `id`'s branch found there the result of its call `toolCallId`, which
   *  `results` then leaves out. */
  readonly confirmed: (id: string, toolCallId: string) => void;
  /** Whether work under the session's call `rootCall`, and under the children `ids`, is work the
   *  serving process saw start, or work a run of a child above it that this process saw start
   *  began while that run ran, by `at`, from its start until it settled, after its last reply's
   *  calls ran, or on past that while nothing ended it or the release parked it at a terminal
   *  `yield`: a run in the serving, which holds every such run of a subagent's own subagent an
   *  earlier serving saw, or a later run, a wake's or a revive's, in any serving of the session,
   *  since the release runs a subagent on across the host's moves, with the work it started;
   *  `child` is the work's own id, the last of `ids`, where it is a child. */
  readonly owned: AgentWorkOwned;
  /** The newest progress of each `task` call of the session's own (`agent` undefined), or of its
   *  child `agent`, that the serving process saw, which no journal keeps an entry of. */
  readonly progress: (agent?: string) => Iterable<OmpLiveProgress>;
  /** The session's work forgot the child `id` past its limit: its facts go with those of every
   *  subagent below it, and no later fact of it is kept, one that comes before any other
   *  included. */
  readonly forgotten: (id: string) => void;
  /** The times this process served the session (`AgentWorkServed`): the start of the serving it
   *  is in now, `Infinity` while the host is on another session, a view kept of this one
   *  included, and each earlier serving, to the move that left it, oldest first, under whatever
   *  id it was served, which a heal moved to this one. A record dated in one of them is this
   *  process's own, and so is one of a subagent's own file dated after one of them where this
   *  process ran that subagent since, and work this process ran in an earlier one that no record
   *  ended ended as the move left it. */
  readonly served: () => AgentWorkServed;
  /** The cut that ended the job `id` the host's list gives with `startTime`, made by a move of
   *  this process away from the session that job was of (`OmpLiveBinding.cut`): when, whether
   *  that session is this one, and whether the job ran a later run of its subagent. The host lists
   *  the jobs of every session the process served under its one agent
   *  (`session/async-job-views.ts:32-44`), whose ids name work within one session, so a job
   *  another session's move cut is none of this session's work. Undefined for a job no move cut
   *  here. */
  readonly cutOf: (id: string, startTime: number | undefined) => OmpLiveCut | undefined;
  /** What this process's events gave the last run of the child `id` in a serving of the session
   *  whose facts went, the end frame of a run a move cut that came after them included; undefined
   *  where the current serving's facts hold a run of the child, or none was heard. A take-up of
   *  the session in this process gives it, since no record need hold it; so does a serving whose
   *  facts hold the child with no run of it, as a binding that stops there leaves them. */
  readonly earlierEnd: (id: string) => OmpLiveEarlier | undefined;
}
