// What one binding of the extension reports to the module's record of this Oh My Pi process's own
// events (`OmpLiveRuns.bind`): the release binds the extension's factory once for each session it
// runs, a subagent's included (`sdk.ts:2350-2380` at 18.18.6-sami.20261221-233719), and each
// binding hands its hooks to the record through a handle of its own.

/** The session a move left with a cancel of every job it owns, and when the move's first hook
 *  came, the cut of that session's work; `file`, that session's file, beside which its
 *  subagents' own files lie (`session/session-manager.ts:673-675`). */
export interface OmpLiveLeft {
  readonly left: string;
  readonly at: number;
  readonly file?: string;
}

/** What a binding's context names of its agent (`ctx.agent`, `extensibility/extensions/types.ts:
 *  635-658`). */
export interface OmpLiveAgent {
  readonly kind?: "main" | "sub";
  readonly id?: string;
  readonly parentId?: string;
}

/** The newest live progress of one `task` call, which no journal keeps an entry of. */
export interface OmpLiveProgress {
  readonly toolCallId: string;
  readonly toolName: string;
  /** The `tool_execution_update`'s `partialResult`, whose `details` the progress is. */
  readonly partialResult: unknown;
  readonly at: number;
}

/** The events of one binding of the extension, each hook's own entry: the agent its context
 *  names, the session id the hook reads, and the hook's event. */
export interface OmpLiveBinding {
  /** Its `session_start`; a subagent's binding passes the active branch of its own session, when
   *  that session's header was written, as the session was made for its first run, and the read
   *  of any of its entries by id. */
  sessionStarted(
    agent: OmpLiveAgent | undefined,
    session: string,
    subagent: boolean,
    entries?: () => readonly unknown[] | undefined,
    openedAt?: () => number | undefined,
    entry?: (entryId: string) => unknown
  ): void;
  /** Its `session_before_switch`, or its `session_before_branch` where `branch` says so, from
   *  `session`, whose file is `file`, at `at`, which comes before the release's awaits of the move
   *  (`session/agent-session.ts:20084-20200`, `:20717-20770`). */
  beforeSwitch(
    agent: OmpLiveAgent | undefined,
    session: string,
    branch: boolean,
    at: number,
    file?: string
  ): void;
  /** Its `session_switch` to `session` for `reason`: a new serving begins, but for a reload of the
   *  session it serves. The session left, where the release cancelled every job it owns first
   *  (`/new`, `/resume`), and when the move's first hook came. */
  switched(
    agent: OmpLiveAgent | undefined,
    session: string,
    reason: unknown
  ): OmpLiveLeft | undefined;
  /** Its `session_branch` to `session`: a new serving begins. The session left, whose every job
   *  the release cancelled as the branch made the new session (`session/agent-session.ts:20790`,
   *  `:20935`), and when the move's first hook came. */
  branched(agent: OmpLiveAgent | undefined, session: string): OmpLiveLeft | undefined;
  /** Its pass found the host serving `session`, with no event: a heal of the id. */
  served(agent: OmpLiveAgent | undefined, session: string): void;
  toolStarted(
    agent: OmpLiveAgent | undefined,
    session: string,
    event: { readonly toolCallId: string }
  ): void;
  toolUpdated(
    agent: OmpLiveAgent | undefined,
    session: string,
    event: {
      readonly toolCallId: string;
      readonly toolName: unknown;
      readonly partialResult: unknown;
    }
  ): void;
  toolEnded(
    agent: OmpLiveAgent | undefined,
    session: string,
    event: { readonly toolCallId: string }
  ): void;
  beforeAgentStart(agent: OmpLiveAgent | undefined, event: { readonly reason?: unknown }): void;
  agentStarted(agent: OmpLiveAgent | undefined, session: string): void;
  agentEnded(
    agent: OmpLiveAgent | undefined,
    event: {
      readonly willContinue?: unknown;
      readonly messages?: readonly {
        readonly role?: unknown;
        readonly stopReason?: unknown;
        readonly completedAt?: unknown;
        readonly content?: unknown;
      }[];
    }
  ): void;
  /** A frame on the binding's own bus (`TASK_SUBAGENT_LIFECYCLE`), at `at`, while the host is on
   *  the session file `hostFile`. */
  frame(data: unknown, at: number, hostFile?: string): void;
  /** Its `message_end` of `message`. The host queues a call's result for the session's journal
   *  behind that session's earlier writes before the extensions hear its `message_end`
   *  (`session/agent-session.ts:7165-7170`, then `:7222`), so the branch may not hold it yet when
   *  they do: a subagent's call takes its result from here, and its session's branch only
   *  confirms it. */
  messageEnded(agent: OmpLiveAgent | undefined, message: unknown): void;
  /** Its view of `session` was let go of while the host no longer serves that session: the
   *  session's facts go, with its subagents'. */
  dropped(session: string): void;
  /** The host left a session with a move that cancelled every job it owns (`left`), which `jobs`,
   *  the host's list at the move's event, give as cancelled: each such job was that session's,
   *  and its work ended at that cut in this process (`OmpLiveSource.cutOf`). */
  cut(
    left: OmpLiveLeft,
    jobs: readonly {
      readonly id: string;
      readonly agentId?: string;
      readonly status: string;
      readonly startTime?: number;
    }[]
  ): void;
  /** The binding stopped: every serving it began goes, with its subagents' facts. */
  stop(): void;
}
