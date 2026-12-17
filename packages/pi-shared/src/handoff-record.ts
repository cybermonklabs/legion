import { execFile } from "node:child_process";
import { posix as path } from "node:path";
import { promisify } from "node:util";
import { DISPATCH_KEY_PATTERN, type LegionRole, type LegionStepRole } from "@legion/contracts";
import { LEGION_PHASES, type LegionIssue, type LegionPhase } from "@legion/contracts/legion-api";
import { DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http";
import { messageFor } from "@legion/envoy-client/errors";
import {
  type SessionConfigFile,
  sessionDispatchSettings,
} from "@legion/envoy-client/session-settings";
import { staleGitLockNote } from "./git-lock";

/**
 * What a `handoff_complete` reports beside its summary, found in the pane before anything is
 * posted: the Dispatch handoff record the phase ended with, and the commit the completion is of.
 * The daemon reads the record back from Dispatch and holds it to the issue, the phase, the version
 * and the claim's session. Two agents of one role can work two tasks of the issue at one time,
 * each in its own session, and both write the issue's one handoff of the phase, so the record read
 * here is the newest of the phase that this pane's own session wrote (`paneLatestOwnHandoff`): the
 * author the daemon holds a completion's record to.
 *
 * The phase a completion is of is the one the daemon's record of the issue names for the
 * session's claim (`completionPhase`: the phase of the stored run that claim runs or last ran,
 * else for an architect's claim the phase its task stands in), which the daemon's completion route
 * reads the completion against:
 * the issue's own phase where the claim's run stands there, and otherwise the phase that run has
 * left, where the daemon records a completion that arrives once the issue moved on: the
 * reviewer's, whose review moves the issue on before it completes, is one. Nothing here works that
 * phase out from the role or the issue's phase. A record that names none is refused before
 * Dispatch or the workspace is read (`completionPhaseOf`): a daemon before the completion-phase
 * entry (`20261207105549_completion-phase`) names none, which its upgrade cures, and a daemon from
 * that entry names none for a claim, other than an architect's, that has no run of a known phase at
 * the issue's generation, or whose completion is of no task of the issue's plan. A
 * file-backed phase of the role's own (`FILE_BACKED`) ends with a handoff record on the issue,
 * which the worker writes with `dispatch handoff-write`; its completion reports the newest record
 * of the phase's word, `handoffId` and `handoffVersion`, read from Dispatch here. No record of the
 * issue's own phase, where the claim's run stands, is refused naming the command that writes one.
 * A Dispatch that does not answer, or refuses the read, is refused with its answer in either
 * phase. The
 * completion's `commit` is the head that record names: every file-backed role's handoff body
 * carries `head`, the 40-character lower-case commit the work that handoff reports was done
 * against, and the daemon takes a completion of an earlier phase entry only at the head the record
 * holds. It is read from the record and never from the workspace, because a sibling role's push
 * moves `legion/<issue>@origin` under a worker whose evidence is older. A record whose body does
 * not parse, holds no `head`, or holds one of another shape reports no commit for the planner, the
 * tester and the reviewer, whose completion still goes; the daemon refuses it `HANDOFF_STALE_ENTRY`
 * when it is of an earlier phase entry, and `HANDOFF_HEAD_MERGED_FORWARD` when it is of planning,
 * testing or reviewing once a merge forward of the issue's pull request has landed, since a
 * completion naming no commit says nothing about a head. A role of the deployment or of the
 * issue's plan writes no record and reports `@-`, which the daemon refuses
 * `HANDOFF_HEAD_MERGED_FORWARD` when it is a head a merge forward replaced. The tester's `test`
 * record goes as it stands in testing too, and the tool relays what the daemon answers: that
 * record decides the testing move's source, so the daemon refuses a completion whose record
 * carries a check states serial and names no head (`TESTED_HEAD_REQUIRED`) or carries a verdict
 * (`VERDICT_NOT_TAKEN`), and one whose record carries no serial and no verdict
 * (`TESTER_VERDICT_REQUIRED`), and answers a completion the release before recorded, sent again
 * with its record unchanged, `HANDOFF_ALREADY_RECORDED`. Only the daemon's read of the record
 * tells those apart, so this module refuses none of them.
 *
 * While the step stands in implementing, the phase the implementer works, its round is the
 * commit its working copy stands on, `@-`, so its record and its branch are held to that commit:
 * `@-` must be on its step's branch at origin in the pane's jj (`stepCopy`: `legion/<issue>@origin`
 * for the task that holds the issue's own branch), at the branch's tip or behind it, and
 * the head the record names must be `@-` itself, which puts that head on the branch too. A record
 * naming no readable head is refused naming what to write. A workspace whose `@-` the branch does
 * not carry is refused naming the push, and saying that the record's head must name that pushed
 * commit, since a round that forgot its push wrote its record against the branch's tip at origin,
 * a head the branch carries while the round's own work is under `@-` alone. A pushed `@-` the
 * record does not name is refused naming the rewrite of the record at `@-`: a head other than the
 * commit the round's work stands on is not the head that work was done against, whether the
 * branch carries it or not. A branch GitHub deleted is the one exception: where the daemon's
 * record holds the pull request of the step's branch merged at a head (`StepCopy.pullRequest`)
 * and that branch is on origin at no commit at all, that head is the round's commit, since no
 * push to a deleted branch reaches the pull request. A workspace standing on it whose record
 * names it reports it; a workspace standing on another commit is refused naming the merged head,
 * and one standing on it whose record names another head is told to write the record at that
 * head, with no push, since a
 * push would make the branch again. The daemon applies an implementing completion with no open
 * pull request when its record holds that pull request merged, except one merged into another
 * issue's branch (`record.LetsImplementationMove`, `MergedIntoIssueBase`), which the record serves
 * as `merged` too: the pane lets that one through, and the daemon refuses it
 * `HANDOFF_NO_PULL_REQUEST` (`packages/daemon/internal/api/handoff.go`,
 * `implementationPullRequest`). This deleted-branch exception completes the already merged work.
 * It does not resolve a next change that opened no own pull request and corrected only an external
 * record. That change takes the route the refusal's own message names, without a completion claim.
 * These checks hold in the phase the implementer works alone.
 *
 * A completion of a phase its task has left never checks the workspace. Later roles share that
 * task's working copy, so their commits are not the completing worker's evidence. The worker
 * reports its own session's record as written. A left phase with no record, or an implementer's
 * left record with no readable head, reports the workspace commit and lets the daemon refuse it
 * `409 HANDOFF_NOT_CURRENT_PHASE` where its `leftItsPhase` would not record it (the role's
 * completion of that phase already stands, or no role works the issue's phase) and
 * `409 HANDOFF_RECORD_REQUIRED` where it would. So no worker is told here to write a record the
 * daemon would not read, and the daemon never records a sibling's `@-` as the role's handoff
 * commit.
 *
 * Every other phase completion — retro, the merger's, a step of a role the deployment or the
 * issue's plan defines, the architect's — reports the commit the workspace stands on, `@-`, and
 * no record. A report with `check_opened_at` resolves neither: `legion-phase-ops.ts` bypasses this
 * module for it, and so
 * does a completion with a rating and no verdict whose record says the claim serves a retro of no
 * phase (`completionRetroReport`). Without either, even a call on a done issue follows the phase
 * path and asks this module.
 *
 * The module also reads the head of the step's branch at origin that a `ready_for_update` signal
 * reports (`findPushedBranchHead`): `legion/<issue>@origin` for the task that holds the issue's own
 * branch, and the task's own branch for any other, with the same jj and the same revset the
 * completion's push check uses.
 */

/** Runs the pane's jj with `args` against the workspace at `cwd` and answers its trimmed stdout;
 * throws on a non-zero exit. */
export type JjRunner = (args: readonly string[], cwd: string) => Promise<string>;

/** A handoff record as `LatestOwnHandoff` answers it (envoy-client's `Handoff` carries these
 * fields among others). `body` is the record's exact text, the JSON object the phase's role wrote,
 * which names the head its work was done against. */
export interface LatestHandoffRecord {
  readonly id: string;
  readonly version: number;
  readonly body: string;
}

/** The newest handoff record of `issue`'s phase `word` that the pane's own session wrote, its
 * author a `session` of that id (the daemon's `HandoffAuthor.IsSession`, which a completion's
 * record must meet for the claim's session), or `undefined` when that session wrote none of the
 * phase. Throws Dispatch's answer to a read it refuses. */
export type LatestOwnHandoff = (
  issue: string,
  word: string
) => Promise<LatestHandoffRecord | undefined>;

/** The fields a completion adds to its request (`LegionHandoffCompleteRequest`), each present only
 * when the completion carries it. */
export interface HandoffReport {
  readonly commit?: string;
  readonly handoffId?: string;
  readonly handoffVersion?: number;
}

export interface HandoffReportInput {
  /** The phase the completion's step stands at: the step's (`StepCopy.phase`) where one is given,
   * and the issue's own (`read_record`'s `phase`) for a session that knows no step. */
  readonly phase: LegionPhase;
  /** The phase the claim's completion is of, as the daemon's record of the issue names it for the
   * claim (`completionPhase`, the record route read with `?claim=`): the phase of the run that
   * claim runs or last ran, else for an architect's claim the phase its task stands in. Absent
   * from a daemon before the completion-phase entry, for another claim that has no run of a known
   * phase at the issue's generation, and where the claim's completion is of no task of the
   * issue's plan; the report is refused then (`completionPhaseOf`). */
  readonly completionPhase?: LegionIssue["completionPhase"];
  /** The claim's delivered step and its working copy, as the daemon's task state names them. */
  readonly step?: StepCopy;
  /** The session's claim role: one of Legion's six, a role of the deployment or a role of the issue's plan. */
  readonly role: LegionStepRole;
  /** The pull request of the step's branch as the daemon's record holds it, absent where the
   * record holds none. A supplied `step` carries its own pull request instead. */
  readonly pullRequest?: StepCopy["pullRequest"];
  /** The pane's environment: `LEGION_WORKSPACE` and `LEGION_ISSUE`. */
  readonly env: NodeJS.ProcessEnv;
  /** This session's newest record of a phase in the pane's Dispatch (`paneLatestOwnHandoff`). */
  readonly latestHandoff: LatestOwnHandoff;
  /** PATH's jj by default, the one the pane's own shell runs. */
  readonly jj?: JjRunner;
  /** The directory the completion's work stands in, in place of the pane's `LEGION_WORKSPACE`
   * and of the step's working copy (`step.workspace`): a running fix's working copy beside the
   * workspace (the issue record's `fix.dir`), where the fix's round stands and pushes from.
   * Absent for every other completion. */
  readonly dir?: string;
}

/** What the daemon's record of the issue gives a completion's report, as each harness's `legion`
 * tool hands it (`findHandoffReport`). The daemon's completion phase remains authoritative; step
 * selects only task-local state. `dir`, where given, takes the place of the pane's
 * `LEGION_WORKSPACE` and of the step's working copy in every read of the workspace
 * (`HandoffReportInput.dir`): a running fix's working copy, whose `@-` and push are the fix's
 * round. */
export type HandoffRecordFields = Pick<
  HandoffReportInput,
  "phase" | "completionPhase" | "pullRequest" | "step" | "dir"
>;

export type HandoffReporter = (
  issue: HandoffRecordFields,
  role: LegionStepRole
) => Promise<HandoffReport>;

/** The handoff a file-backed phase ends with, by the phase's word, and the role that works it:
 * the daemon's `phase.Handoff` table (each phase's word and writer), mirrored. */
const FILE_BACKED: Readonly<Partial<Record<LegionPhase, { word: string; role: LegionRole }>>> = {
  planning: { word: "plan", role: "planner" },
  implementing: { word: "implement", role: "implementer" },
  testing: { word: "test", role: "tester" },
  reviewing: { word: "review", role: "reviewer" },
};

const execFileAsync = promisify(execFile);

/** PATH's jj, run as `jj -R <workspace> …` from the workspace, so a revset names the same commits
 * from any directory. The stderr of a failure is the error, followed by a note on each stale git
 * lock it names (`staleGitLockNote`). */
export const pathJj: JjRunner = async (args, cwd) => {
  try {
    const { stdout } = await execFileAsync("jj", ["-R", cwd, ...args], {
      cwd,
      maxBuffer: 16 * 1024 * 1024,
    });
    return stdout.trim();
  } catch (error) {
    const detail =
      error !== null && typeof error === "object" && "stderr" in error
        ? String(error.stderr).trim()
        : error instanceof Error
          ? error.message
          : String(error);
    const note = await staleGitLockNote(detail);
    throw new Error(`jj ${args.join(" ")} failed: ${detail}${note === "" ? "" : `\n${note}`}`);
  }
};

/**
 * This session's newest handoff of a phase in the pane's Dispatch, as its `dispatch` command
 * reaches it: `file` is the session's envoy.json (the one its plugin hands its shell as
 * `ENVOY_CONFIG_FILE`), read again on each call with `env`, so a file that moved its server takes
 * effect without a restart. A pane whose Dispatch is off throws why. `session` is the session this
 * pane acts as, which a broker trade writes under and which the pane's `dispatch handoff-write`
 * writes a record as: the claim's session, which the daemon holds a completion's record to.
 * `userAgent` is what the read names its program as: the plugin that calls says which it is.
 */
export function paneLatestOwnHandoff(
  file: SessionConfigFile,
  env: NodeJS.ProcessEnv,
  cwd: string,
  session: string,
  userAgent: string,
  fetchImpl: typeof fetch = fetch
): LatestOwnHandoff {
  return async (issue, word) => {
    const { dispatch } = await sessionDispatchSettings(file, env, { cwd, session });
    if (!dispatch.enabled) {
      throw new Error(`Dispatch is off for this pane: ${dispatch.error ?? dispatch.notice}`);
    }
    const client = new DispatchClient(dispatch.url, dispatch.credential, fetchImpl, { userAgent });
    // The issue's handoffs come newest first and without bodies: the first of the phase that this
    // session wrote is its newest, which is then read with its body.
    const own = (await client.listHandoffs(issue)).find(
      (summary) =>
        summary.phase === word && summary.author.kind === "session" && summary.author.id === session
    );
    return own === undefined ? undefined : client.handoff(own.id);
  };
}

/** Builds this session's report using the daemon's completion phase and its own Dispatch author,
 * read in `issue.dir` where the tool names one (a running fix's working copy). */
export function paneHandoffReport(
  file: SessionConfigFile,
  env: NodeJS.ProcessEnv,
  cwd: string,
  session: string,
  userAgent: string
): HandoffReporter {
  return (issue, role) =>
    findHandoffReport({
      phase: issue.phase,
      completionPhase: issue.completionPhase,
      pullRequest: issue.pullRequest,
      ...(issue.step === undefined ? {} : { step: issue.step }),
      role,
      env,
      latestHandoff: paneLatestOwnHandoff(file, env, cwd, session, userAgent),
      ...(issue.dir === undefined ? {} : { dir: issue.dir }),
    });
}

/** A variable the pane's jj is run with, or an error naming what the caller cannot do without it
 * (`purpose`, a clause after `so`). */
function requiredVariable(env: NodeJS.ProcessEnv, name: string, purpose: string): string {
  const value = env[name];
  if (value === undefined || value === "") {
    throw new Error(`${name} is not set, so ${purpose}`);
  }
  return value;
}

const FOR_HANDOFF = "handoff_complete cannot find what to report";

/** The issue the pane works and the branch it names, `legion/<issue>`: the key is the worker's own
 * environment, so a value carrying `#` or `/` would otherwise name another reference or path.
 * `purpose` is what the caller cannot do without the key. */
function issueBranch(env: NodeJS.ProcessEnv, purpose: string): { issue: string; bookmark: string } {
  const issue = requiredVariable(env, "LEGION_ISSUE", purpose);
  if (!DISPATCH_KEY_PATTERN.test(issue)) {
    throw new Error(
      `LEGION_ISSUE ${JSON.stringify(issue)} is not a Dispatch issue key like LEGION-1`
    );
  }
  return { issue, bookmark: `legion/${issue}` };
}

/** The step a session's claim works, as `stepCopy` finds it: the working copy its jj runs in
 * (`""` where the pane names none, which leaves it to `LEGION_WORKSPACE`), the branch it pushes,
 * the phase it stands at and that branch's pull request. */
export interface StepCopy {
  readonly workspace: string;
  readonly bookmark: string;
  readonly phase: LegionPhase;
  readonly pullRequest?: NonNullable<LegionIssue["tasks"]>[number]["pullRequest"];
}

const FOR_STEP = "the working copy of this session's step cannot be found";

/** Find the task whose step the daemon names `token`'s claim as working (`tasks[].claim`), which is
 * not the plan's agent where the step is of another role than its agent's own, and not an
 * undelivered step waiting for the same claim. */
export function stepCopy(
  env: NodeJS.ProcessEnv,
  record: Pick<LegionIssue, "phase" | "tasks" | "pullRequest">,
  token: string
): StepCopy {
  const own = issueBranch(env, FOR_STEP);
  // biome-ignore lint/complexity/useLiteralKeys: claude-envoy disallows dot access on ProcessEnv.
  const workspace = env["LEGION_WORKSPACE"] ?? "";
  const task = record.tasks?.find(
    (task) =>
      task.claim === token &&
      (task.state === "held" || (task.state === "running" && task.wait === undefined))
  );
  if (task === undefined) {
    return {
      workspace,
      bookmark: own.bookmark,
      phase: record.phase,
      ...(record.pullRequest === undefined ? {} : { pullRequest: record.pullRequest }),
    };
  }
  const dir = requiredVariable(env, "LEGION_WORKSPACE", FOR_STEP);
  const phase =
    task.state === "held" ? "held" : LEGION_PHASES.find((value) => value === task.phase);
  if (phase === undefined) {
    throw new Error(
      `the daemon serves a step at phase ${JSON.stringify(task.phase ?? "")}, which this plugin does not know`
    );
  }
  const bookmark = task.branch ?? own.bookmark;
  return {
    workspace: taskDir(dir, own, bookmark),
    bookmark,
    phase,
    ...(task.pullRequest === undefined ? {} : { pullRequest: task.pullRequest }),
  };
}

/** Mirror workspace.TaskDir: derive a task's copy only from the issue's own working copy. */
function taskDir(
  workspace: string,
  own: { readonly issue: string; readonly bookmark: string },
  bookmark: string
): string {
  const repositoryDir = path.dirname(workspace);
  const ownerDir = path.dirname(repositoryDir);
  const owner = path.basename(ownerDir);
  const repository = path.basename(repositoryDir);
  const name = own.issue.toLowerCase();
  const stateDir = path.dirname(path.dirname(ownerDir));
  const issueWorkspace = path.join(stateDir, "workspaces", owner, repository, name);
  if (
    !/^[A-Za-z0-9][A-Za-z0-9_-]{0,38}$/.test(owner) ||
    !/^[A-Za-z0-9._-]{1,100}$/.test(repository) ||
    repository === "." ||
    repository === ".." ||
    repository.endsWith(".git") ||
    issueWorkspace !== workspace
  ) {
    throw new Error(
      `LEGION_WORKSPACE ${JSON.stringify(workspace)} is not the issue's working copy`
    );
  }
  if (bookmark === own.bookmark) return workspace;
  const prefix = `${own.bookmark}.`;
  const part = bookmark.slice(prefix.length);
  const match = /^([a-z0-9][a-z0-9-]{0,39})(?:\.([2-9]|[1-9][0-9]+))?$/.exec(part);
  if (
    !bookmark.startsWith(prefix) ||
    match === null ||
    ["lock", "removing", "join"].includes(match[1] ?? "")
  ) {
    throw new Error(
      `the daemon serves the step on ${JSON.stringify(bookmark)}, which is not a branch of ${own.bookmark}`
    );
  }
  return `${workspace}.${part}`;
}

function stepWorkspace(
  env: NodeJS.ProcessEnv,
  step: StepCopy | undefined,
  purpose: string
): string {
  if (step?.workspace) return step.workspace;
  return requiredVariable(env, "LEGION_WORKSPACE", purpose);
}

/** The revset of `<bookmark>@origin`: the branch head as the remote has it, which the
 * implementer's completion in implementing holds the commit its workspace stands on to, and which
 * `ready_for_update` reports. */
function pushedBranch(bookmark: string): string {
  return `remote_bookmarks(exact:${JSON.stringify(bookmark)}, exact:"origin")`;
}

/** The head of `<bookmark>@origin` as the pane's jj reads it in `workspace`, and `""` when the
 * branch is not on the remote at all. It takes no snapshot of the working copy
 * (`--ignore-working-copy`): a remote bookmark does not depend on it, and every role reads the
 * issue's workspace, so a read by one role must not snapshot another role's unsaved work. */
function readPushedBranch(jj: JjRunner, bookmark: string, workspace: string): Promise<string> {
  return jj(
    ["log", "--ignore-working-copy", "-r", pushedBranch(bookmark), "--no-graph", "-T", "commit_id"],
    workspace
  );
}

/** The jj command that answers the commit the workspace stands on, `@-`. */
const STANDING = ["log", "-r", "@-", "--no-graph", "-T", "commit_id"] as const;

/** A commit as a handoff record names it: 40 lower-case hexadecimal characters, the shape every
 * role's prompt asks for and the one the daemon compares a completion's head against. */
export const RECORD_HEAD = /^[0-9a-f]{40}$/;

/** The head a handoff record's `body` names, the commit the work that record reports was done
 * against, or `undefined` when the body is no JSON object, carries no `head`, or carries one of
 * another shape. A body this cannot read throws nothing: what a completion whose record names no
 * readable head sends is the module doc's to say, for the role's own phase and for one it left. */
function recordHead(body: string): string | undefined {
  let parsed: unknown;
  try {
    parsed = JSON.parse(body);
  } catch {
    return undefined;
  }
  if (parsed === null || typeof parsed !== "object" || !("head" in parsed)) return undefined;
  const head = parsed.head;
  return typeof head === "string" && RECORD_HEAD.test(head) ? head : undefined;
}

/** The head of the step's branch at origin (`legion/<issue>@origin` where no step names another),
 * as `ready_for_update` reports it: the commit the pane's jj reads for that branch at the remote,
 * and `""` when the branch is not on the remote at all — a planner step that runs before the
 * branch's first push has none, which is no error. */
export async function findPushedBranchHead(input: {
  readonly env: NodeJS.ProcessEnv;
  readonly step?: StepCopy;
  readonly jj?: JjRunner;
}): Promise<string> {
  const { env } = input;
  const jj = input.jj ?? pathJj;
  const purpose = "ready_for_update cannot find the branch head to report";
  const workspace = stepWorkspace(env, input.step, purpose);
  const bookmark = input.step?.bookmark ?? issueBranch(env, purpose).bookmark;
  return readPushedBranch(jj, bookmark, workspace);
}

/**
 * The phase a completion is of: the daemon's `completionPhase` for the claim.
 * Its completion route reads that completion against this phase.
 * A daemon before the completion-phase entry names none and needs an upgrade.
 * A daemon from that entry names none for a claim, other than an architect's, that has no run of a
 * known phase at the issue's generation, and for a claim whose completion is of no task of the plan.
 * Nothing here reads a phase from the role or the issue's phase: a record that names none is
 * refused, explaining both cases, before Dispatch or the workspace is read.
 */
function completionPhaseOf(input: HandoffReportInput): LegionPhase {
  if (input.completionPhase !== undefined) return input.completionPhase;
  throw new Error(
    `handoff_complete cannot tell which phase the ${input.role}'s completion is of: the daemon's record of the issue, which stands in ${input.phase}, names no completionPhase for this claim. A daemon before contract entry 20261207105549_completion-phase names none: upgrade the Legion daemon, then complete again. A daemon from that entry names none where this claim has no run of a known phase at the issue's generation, or its completion is of no task of the issue's plan, which has no phase to complete`
  );
}

/** The commit a completion reports when it names no record. */
async function standingReport(input: HandoffReportInput, jj: JjRunner): Promise<HandoffReport> {
  return { commit: await jj(STANDING, stepWorkspace(input.env, input.step, FOR_HANDOFF)) };
}

/** `input` with every read of the workspace moved into `input.dir` where it names one: the pane's
 * `LEGION_WORKSPACE` and the step's working copy both become that directory, since a fix's round
 * stands in the fix's own working copy and never in the one its step or the pane names. */
function inDir(input: HandoffReportInput): HandoffReportInput {
  const { dir } = input;
  if (dir === undefined) return input;
  return {
    ...input,
    env: { ...input.env, LEGION_WORKSPACE: dir },
    ...(input.step === undefined ? {} : { step: { ...input.step, workspace: dir } }),
  };
}

/** Reports the authoritative completion phase, on this session's delivered working copy, or in a
 * running fix's own working copy where the input names its `dir`. */
export async function findHandoffReport(given: HandoffReportInput): Promise<HandoffReport> {
  const input = inDir(given);
  const { role, env } = input;
  const jj = input.jj ?? pathJj;
  const at = input.step?.phase ?? input.phase;
  const of = completionPhaseOf(input);
  const handoff = FILE_BACKED[of];
  if (handoff === undefined || handoff.role !== role) return standingReport(input, jj);
  const works = of === at;
  const own = issueBranch(env, FOR_HANDOFF);
  const { issue } = own;
  const bookmark = input.step?.bookmark ?? own.bookmark;
  let record: LatestHandoffRecord | undefined;
  try {
    record = await input.latestHandoff(issue, handoff.word);
  } catch (error) {
    const answer =
      error instanceof DispatchServiceError && error.fromDispatch
        ? `${error.status} ${error.code}: ${error.message}`
        : messageFor(error);
    throw new Error(
      `handoff_complete could not read ${issue}'s newest ${handoff.word} handoff from Dispatch: ${answer}; complete again once Dispatch answers`
    );
  }
  if (record === undefined) {
    // A left phase with no record of this session's sends `@-` alone (the module doc's left-phase
    // rule).
    if (!works) return standingReport(input, jj);
    throw new Error(
      `${issue} has no ${handoff.word} handoff in Dispatch that this session wrote: write it with \`dispatch handoff-write --issue ${issue} --phase ${handoff.word} --body-file <file>\`, then complete again`
    );
  }
  const report = { handoffId: record.id, handoffVersion: record.version };
  const head = recordHead(record.body);
  // A left phase's record goes as it stands, and an implementer's left record that names no
  // readable head goes as `@-` alone (the module doc's left-phase rule). Only the implementer's
  // round, while the issue stands in implementing, runs the workspace checks.
  if (role !== "implementer" || !works) {
    if (head !== undefined) return { commit: head, ...report };
    if (role !== "implementer") return report;
    return standingReport(input, jj);
  }

  // In implementing, the implementer's round is the commit its working copy stands on, `@-`: its
  // step's branch at origin must carry that commit, at the branch's tip or behind it, and the
  // record must name it. A record that names no readable head is refused before the workspace is
  // read, since the record is what has to change.
  const copyArg =
    bookmark === own.bookmark ? "" : ` -R '${input.step?.workspace.replaceAll("'", "'\\''")}'`;
  if (head === undefined) {
    throw new Error(
      `the newest ${handoff.word} handoff of ${issue} (version ${record.version}) names no head: write the handoff again with \`head\` set to the 40-character lower-case commit you pushed as \`@-\`, as \`jj${copyArg || ' -R "$LEGION_WORKSPACE"'} log -r @- --no-graph -T commit_id\` prints it once the push succeeded (\`dispatch handoff-write --issue ${issue} --phase ${handoff.word} --body-file <file>\`), then complete again`
    );
  }
  const workspace = stepWorkspace(env, input.step, FOR_HANDOFF);
  const stands = await jj(STANDING, workspace);
  // The branch's tip at origin when `@-` is on it, and nothing when it is not. A round that forgot
  // its push and wrote its record against the branch's tip at origin is refused here, and told of
  // its record too: once `@-` is pushed, a record naming that older tip names a commit the round's
  // work is not.
  const tip = await jj(
    ["log", "-r", `${pushedBranch(bookmark)} & ${stands}::`, "--no-graph", "-T", "commit_id"],
    workspace
  );
  if (tip === "") {
    // The module doc's deleted-branch exception.
    const pullRequest = (input.step ?? input).pullRequest;
    const merged =
      pullRequest?.state === "merged" &&
      pullRequest.head !== undefined &&
      RECORD_HEAD.test(pullRequest.head)
        ? pullRequest.head
        : undefined;
    const mergedHead =
      merged !== undefined && (await readPushedBranch(jj, bookmark, workspace)) === ""
        ? merged
        : undefined;
    if (mergedHead !== undefined) {
      if (stands !== mergedHead) {
        const copy = copyArg === "" ? '"$LEGION_WORKSPACE"' : copyArg.slice(" -R ".length);
        // The merged head is fetched into a local tag because a workspace built after GitHub
        // deleted the branch does not hold it and jj imports no fetch to FETCH_HEAD alone, and
        // because the daemon's release and update-round read of the workspace (`WorkRevset`,
        // `packages/daemon/internal/workspace/work.go`) subtracts `::tags()`, so a pod standing on
        // the tagged head holds no unpushed work. The refspec is forced because a clone can hold
        // that tag at an earlier merged head. Every change of the workspace goes on a bookmark
        // first: once `jj new` moves the workspace, the old working copy and the commits under it
        // are reached by no working copy and no bookmark, and `WorkRevset` keeps no pod for such a
        // side head. A bookmark on `@` reaches `@-` too, and on a clean `@` it rests on an empty
        // commit that `WorkRevset` leaves out.
        throw new Error(
          `the pull request on ${bookmark} merged at ${mergedHead}, as the daemon's record of ${issue} holds it, and ${bookmark} is not on origin, so this round's commit is ${mergedHead}, not the commit this workspace stands on, ${stands}. Work beyond ${mergedHead} does not reach the default branch through this pull request: first keep every change of this workspace on a bookmark of its own with \`jj -R ${copy} bookmark create <name> -r @\`, which holds the working copy and every commit under it, and carry any work of yours there in a new pull request from the default branch. Then stand on ${mergedHead} with no push of ${bookmark}: fetch it into a local tag with \`git -C ${copy} fetch origin +${mergedHead}:refs/tags/legion-merged/${bookmark.slice("legion/".length)}\` and run \`jj -R ${copy} new ${mergedHead}\`; write the handoff again with \`head\` set to ${mergedHead} where it names another commit (\`dispatch handoff-write --issue ${issue} --phase ${handoff.word} --body-file <file>\`), then complete again`
        );
      }
      // No push: it would make again the branch GitHub deleted, so the record alone changes.
      if (head !== mergedHead) {
        throw new Error(
          `the newest ${handoff.word} handoff of ${issue} (version ${record.version}) names ${head} as its head, not the merged head this workspace stands on, ${mergedHead}, at which the pull request on ${bookmark} merged, as the daemon's record of ${issue} holds it: write the handoff again with \`head\` set to ${mergedHead} (\`dispatch handoff-write --issue ${issue} --phase ${handoff.word} --body-file <file>\`), then complete again`
        );
      }
      return { commit: mergedHead, ...report };
    }
    throw new Error(
      `the commit this workspace stands on, ${stands}, is not on ${bookmark}@origin: push it with \`jj${copyArg} bookmark set ${bookmark} -r @- && jj${copyArg} git push --bookmark ${bookmark}\`; the handoff's \`head\` must name that pushed commit, and the newest ${handoff.word} handoff of ${issue} (version ${record.version}) names ${head}, so when that is another commit, write the handoff again with \`head\` set to ${stands} (\`dispatch handoff-write --issue ${issue} --phase ${handoff.word} --body-file <file>\`); then complete again`
    );
  }
  // `@-` is pushed, so the record must name it: any other head, on the branch or not, is not the
  // commit this round's work stands on. Equal to `@-`, the head is on the branch as well.
  if (head !== stands) {
    throw new Error(
      `the newest ${handoff.word} handoff of ${issue} (version ${record.version}) names ${head} as its head, not the commit this workspace stands on, ${stands}, which ${bookmark}@origin carries: write the handoff again with \`head\` set to ${stands} (\`dispatch handoff-write --issue ${issue} --phase ${handoff.word} --body-file <file>\`), then complete again`
    );
  }
  return { commit: head, ...report };
}
