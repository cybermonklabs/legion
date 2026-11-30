import { execFile } from "node:child_process";
import { promisify } from "node:util";
import { DISPATCH_KEY_PATTERN, type LegionRole, type LegionStepRole } from "@legion/contracts";
import type { LegionPhase } from "@legion/contracts/legion-api";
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
 * and the claim's session; this module compares no session itself.
 *
 * The phase a completion is of is the issue's (from its record) when the session's role works
 * it, and otherwise the phase the role left (`completedPhase`), where the daemon records a
 * completion that arrives once the issue moved on: the reviewer's, whose review moves the issue
 * on before it completes, is one. A file-backed phase of the role's own (`FILE_BACKED`) ends with
 * a handoff record on the issue, which the worker writes with `dispatch handoff-write`; its
 * completion reports the newest record of the phase's word, `handoffId` and `handoffVersion`,
 * read from Dispatch here. No record of the phase the role works is refused naming the command
 * that writes one. A Dispatch that does not answer, or refuses the read, is refused with its
 * answer in either phase. The completion's `commit` is the head that record names: every
 * file-backed role's handoff body carries `head`, the 40-character lower-case commit the work
 * that handoff reports was done against, and the daemon takes a completion of an earlier phase
 * entry only at the head the record holds. It is read from the record and never from the
 * workspace, because a sibling role's push moves `legion/<issue>@origin` under a worker whose
 * evidence is older. A record whose body does not parse, holds no `head`, or holds one of another
 * shape reports no commit for the planner, the tester and the reviewer, whose completion still
 * goes; the daemon refuses it `HANDOFF_STALE_ENTRY` when it is of an earlier phase entry, and
 * `HANDOFF_HEAD_MERGED_FORWARD` when it is of planning, testing or reviewing once a merge forward of the
 * issue's pull request has landed, since a completion naming no commit says nothing about a head.
 * A role of the deployment writes no record and always reports `@-` (`completedPhase`), which the
 * daemon refuses `HANDOFF_HEAD_MERGED_FORWARD` when it is a head a merge forward replaced.
 *
 * While the issue stands in implementing, the phase the implementer works, its round is the
 * commit its workspace stands on, `@-`, so its record and its branch are held to that commit:
 * `@-` must be on `legion/<issue>@origin` in the pane's jj, at the branch's tip or behind it, and
 * the head the record names must be `@-` itself, which puts that head on the branch too. A record
 * naming no readable head is refused naming what to write. A workspace whose `@-` the branch does
 * not carry is refused naming the push, and saying that the record's head must name that pushed
 * commit, since a round that forgot its push wrote its record against the branch's tip at origin,
 * a head the branch carries while the round's own work is under `@-` alone. A pushed `@-` the
 * record does not name is refused naming the rewrite of the record at `@-`: a head other than the
 * commit the round's work stands on is not the head that work was done against, whether the
 * branch carries it or not. These checks hold in the phase the implementer works alone.
 *
 * The left-phase rule, which every other comment of this module and its tests points at: a role
 * whose phase the issue has left never runs a workspace check, and where it holds a record of that
 * phase never reads `@-` as its own. The issue's workspace is one checkout every role of the issue
 * shares, so once the issue has moved on, `@-` is often a sibling role's commit (the tester
 * commits there); such a completion reports its record as it stands, with the head that record
 * names, and the daemon decides it. Two shapes send the workspace's `@-` by design, and no record:
 * a left phase with no record at all, which a role on a held or an admitted issue can meet, and an
 * implementer's left record that names no readable head (one written before records carried
 * `head`). Each goes as a completion that names no record goes, with the commit the workspace
 * stands on (`standingReport`), because the daemon's completion route requires a commit on every
 * implementer and merger completion (`packages/daemon/internal/api/handoff.go`, its
 * `requireFailureFields` call for `commit`). The daemon refuses each, so neither is recorded: the
 * workflow answers a completion of a left phase that names no record
 * `409 HANDOFF_NOT_CURRENT_PHASE` where its `leftItsPhase` would not record it (the role's
 * completion of that phase already stands, or no role works the issue's phase) and
 * `409 HANDOFF_RECORD_REQUIRED` where it would. So no worker is told here to write a record the
 * daemon would not read, and the daemon never records a sibling's `@-` as the role's handoff
 * commit.
 *
 * Every other phase completion — retro, the merger's, the architect's, which leaves no phase —
 * reports the commit the workspace stands on, `@-`, and no record. A report with
 * `check_opened_at` resolves neither: `legion-phase-ops.ts` bypasses this module for it. Without
 * that field, even a call on a done issue follows the phase path and asks this module.
 *
 * The module also reads the head of `legion/<issue>@origin` that a `ready_for_update` signal
 * reports (`findPushedBranchHead`), with the same jj and the same revset the completion's push
 * check uses.
 */

/** Runs the pane's jj with `args` against the workspace at `cwd` and answers its trimmed stdout;
 * throws on a non-zero exit. */
export type JjRunner = (args: readonly string[], cwd: string) => Promise<string>;

/** The newest handoff record of a phase as `LatestHandoff` answers it (envoy-client's `Handoff`
 * carries these fields among others). `body` is the record's exact text, the JSON object the
 * phase's role wrote, which names the head its work was done against. */
export interface LatestHandoffRecord {
  readonly id: string;
  readonly version: number;
  readonly body: string;
}

/** The newest handoff record of `issue`'s phase `word` (envoy-client's
 * `DispatchClient.latestHandoff`): throws Dispatch's answer, a `404 HANDOFF_NOT_FOUND` when the
 * phase has none. */
export type LatestHandoff = (issue: string, word: string) => Promise<LatestHandoffRecord>;

/** The fields a completion adds to its request (`LegionHandoffCompleteRequest`), each present only
 * when the completion carries it. */
export interface HandoffReport {
  readonly commit?: string;
  readonly handoffId?: string;
  readonly handoffVersion?: number;
}

export interface HandoffReportInput {
  /** The issue's phase, from its record (`read_record`'s `phase`). */
  readonly phase: LegionPhase;
  /** The session's claim role: one of Legion's six, a role of the deployment or a role of the issue's plan. */
  readonly role: LegionStepRole;
  /** The pane's environment: `LEGION_WORKSPACE` and `LEGION_ISSUE`. */
  readonly env: NodeJS.ProcessEnv;
  /** The pane's Dispatch (`paneLatestHandoff`). */
  readonly latestHandoff: LatestHandoff;
  /** PATH's jj by default, the one the pane's own shell runs. */
  readonly jj?: JjRunner;
  /** The commit the workspace stood on when the call began, `@-`, read before any read of the
   * daemon (legion-phase-ops' `stepReport`, for the implementer): the report takes it wherever it
   * reports or checks `@-`, and reads `@-` itself where it is not given. */
  readonly standing?: string;
}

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
 * The pane's Dispatch as its `dispatch` command reaches it: `file` is the session's envoy.json (the
 * one its plugin hands its shell as `ENVOY_CONFIG_FILE`), read again on each call with `env`, so a
 * file that moved its server takes effect without a restart. A pane whose Dispatch is off throws
 * why. `session` is the session this pane acts as, which a broker trade writes under. `userAgent`
 * is what the read names its program as: the plugin that
 * calls says which it is.
 */
export function paneLatestHandoff(
  file: SessionConfigFile,
  env: NodeJS.ProcessEnv,
  cwd: string,
  session: string,
  userAgent: string,
  fetchImpl: typeof fetch = fetch
): LatestHandoff {
  return async (issue, word) => {
    const { dispatch } = await sessionDispatchSettings(file, env, { cwd, session });
    if (!dispatch.enabled) {
      throw new Error(`Dispatch is off for this pane: ${dispatch.error ?? dispatch.notice}`);
    }
    return new DispatchClient(dispatch.url, dispatch.credential, fetchImpl, {
      userAgent,
    }).latestHandoff(issue, word);
  };
}

/** The reads of what a completion reports in a pane, the hook each harness's `legion` tool hands
 * the phase ops (`handoffReporter`). */
export interface HandoffReporter {
  /** What a completion by `role` reports while the issue stands at `phase` (`findHandoffReport`),
   * given the commit the workspace stood on when the call began where the caller read it first
   * (`HandoffReportInput.standing`). */
  readonly at: (
    phase: LegionPhase,
    role: LegionStepRole,
    standing?: string
  ) => Promise<HandoffReport>;
  /** What a completion by `role` reports of its own phase once the issue has left it, wherever
   * the issue stands (`leftPhaseReport`). */
  readonly left: (role: LegionStepRole) => Promise<HandoffReport>;
  /** The commit the workspace stands on, `@-`, alone (`standingReport`). */
  readonly standing: () => Promise<HandoffReport>;
}

/** What the reads of a `HandoffReporter` read in a pane: its environment, its Dispatch and its jj
 * (PATH's jj where none is given). */
export type PaneReads = Pick<HandoffReportInput, "env" | "latestHandoff" | "jj">;

/** The reads of what a completion reports in the pane `pane` (`HandoffReporter`). */
export function handoffReporter(pane: PaneReads): HandoffReporter {
  return {
    at: (phase, role, standing) =>
      findHandoffReport({ ...pane, phase, role, ...(standing === undefined ? {} : { standing }) }),
    left: (role) => leftPhaseReport({ ...pane, role }),
    standing: () => standingReport(pane.env, pane.jj ?? pathJj, undefined),
  };
}

/** The reads of what a completion reports in the pane (`handoffReporter`) with the pane's
 * environment `env` and its Dispatch, `paneLatestHandoff(file, env, cwd, session, userAgent)`, as
 * each harness's `legion` tool asks them. */
export function paneHandoffReport(
  file: SessionConfigFile,
  env: NodeJS.ProcessEnv,
  cwd: string,
  session: string,
  userAgent: string
): HandoffReporter {
  return handoffReporter({
    env,
    latestHandoff: paneLatestHandoff(file, env, cwd, session, userAgent),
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

/** The revset of `<bookmark>@origin`: the branch head as the remote has it, which the
 * implementer's completion in implementing holds the commit its workspace stands on to, and which
 * `ready_for_update` reports. */
function pushedBranch(bookmark: string): string {
  return `remote_bookmarks(exact:${JSON.stringify(bookmark)}, exact:"origin")`;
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

/** The head of `legion/<issue>@origin`, as `ready_for_update` reports it: the commit the pane's
 * jj reads for the issue branch at the remote, and `""` when the branch is not on the remote at
 * all — a planner step that runs before the branch's first push has none, which is no error. */
export async function findPushedBranchHead(input: {
  readonly env: NodeJS.ProcessEnv;
  readonly jj?: JjRunner;
}): Promise<string> {
  const { env } = input;
  const jj = input.jj ?? pathJj;
  const purpose = "ready_for_update cannot find the branch head to report";
  const workspace = requiredVariable(env, "LEGION_WORKSPACE", purpose);
  const { bookmark } = issueBranch(env, purpose);
  return jj(["log", "-r", pushedBranch(bookmark), "--no-graph", "-T", "commit_id"], workspace);
}

/**
 * The phase a completion by `role` is of while the issue stands at `at`: `at` when `role` works
 * it, and otherwise the phase `role` left, the one the daemon records a late completion on (one
 * that arrives after the issue moved on) and reads that completion's handoff record against. It
 * mirrors the daemon's `phase.Of`, as the completion route reads it
 * (`packages/daemon/internal/phase/phase.go`,
 * `packages/daemon/internal/api/handoff.go`): the planner, the tester, the reviewer and the
 * merger each work one phase, which is the answer wherever the issue stands; the implementer
 * works implementing and retro, and has left retro once the issue stands past it in the
 * workflow's order (`phase.MovesBack(at, retro)`, which merging alone answers) and implementing
 * anywhere else; the architect leaves no phase, so its answer is the issue's; and every other role,
 * a role of the deployment or of the plan, works `step` (`phase.LeftBy`), which ends with no
 * handoff record, so its completion reports the commit the workspace stands on. The role
 * acceptance works `step` too, but its report is empty: `findHandoffReport` returns it before it
 * reads this.
 */
function completedPhase(role: LegionStepRole, at: LegionPhase): LegionPhase {
  switch (role) {
    case "planner":
      return "planning";
    case "tester":
      return "testing";
    case "reviewer":
      return "reviewing";
    case "merger":
      return "merging";
    case "implementer":
      if (at === "implementing" || at === "retro") return at;
      return at === "merging" ? "retro" : "implementing";
    case "architect":
      return at;
    default:
      return "step";
  }
}

/** `pending`'s value, or its throw, read whenever the caller asks: the read is settled now, and its
 * failure is thrown only where its value is used. */
async function settled<T>(pending: Promise<T>): Promise<() => T> {
  try {
    const value = await pending;
    return () => value;
  } catch (error) {
    return () => {
      throw error;
    };
  }
}

/**
 * The report a step's `handoff_complete` by `role` on `issue` sends, read through `report` (the
 * pane's reads, `handoffReporter`) at the call, before any read of the daemon, and handed to each
 * attempt by the phase the issue's record names then (legion-phase-ops' `stepReport`): a handoff
 * record written again, or a working copy that moved, while the daemon restarts changes nothing a
 * retry sends. A read's throw is thrown where an attempt sends its report.
 *
 * Every role but the implementer reports the same wherever the issue stands, but in its own
 * file-backed phase with no record of it: the newest record of that phase with the head it names,
 * or, for a role with no such phase, the commit the workspace stands on. So its report is read as
 * the report of the phase it left (`HandoffReporter.left`), and an attempt that finds the issue in
 * the role's own file-backed phase, where the call found no record, is refused naming the record to
 * write, as `findHandoffReport` refuses it there; in a phase the role left, that report is the
 * commit the workspace stood on, by the module doc's left-phase rule.
 *
 * The implementer's report is of implementing or of its retro by the issue's phase, and takes the
 * commit its workspace stands on in both, so that commit is read at the call
 * (`HandoffReporter.standing`), and the report of the phase the first attempt finds is built on it
 * (`HandoffReportInput.standing`), which every later attempt sends: only the choice of the
 * implement record or none waits for the phase. A read at the call that fails refuses nothing by
 * itself: a report that uses no `@-`, as a late completion of implementing that sends its record's
 * head is, goes as it is, and one that uses `@-` reads it then and throws that read's failure.
 */
export async function reportAtCall(
  report: HandoffReporter,
  role: LegionStepRole,
  issue: string
): Promise<(at: LegionPhase) => Promise<HandoffReport>> {
  if (role === "implementer") {
    const standing = await report.standing().then(
      (found) => found.commit,
      () => undefined
    );
    let built: Promise<HandoffReport> | undefined;
    return (at) => {
      built ??= report.at(at, role, standing);
      return built;
    };
  }
  const read = await settled(report.left(role));
  return async (at) => {
    const found = read();
    const own = FILE_BACKED[at];
    if (own?.role === role && found.handoffId === undefined) {
      throw new Error(missingRecord(issue, own.word));
    }
    return found;
  };
}

/** The refusal of a completion of a file-backed phase its role works with no record of it. */
function missingRecord(issue: string, word: string): string {
  return `${issue} has no ${word} handoff in Dispatch: write it with \`dispatch handoff-write --issue ${issue} --phase ${word} --body-file <file>\`, then complete again`;
}

/** The report of a completion that names no record: the commit the workspace stands on, `@-`, or
 * the one it stood on when the call began where the caller read it then (`standing`). */
export async function standingReport(
  env: NodeJS.ProcessEnv,
  jj: JjRunner,
  standing: string | undefined
): Promise<HandoffReport> {
  if (standing !== undefined) return { commit: standing };
  return { commit: await jj(STANDING, requiredVariable(env, "LEGION_WORKSPACE", FOR_HANDOFF)) };
}

/** The newest record of the phase `word` of `issue` (`HandoffReportInput.latestHandoff`), or
 * undefined where Dispatch has none (its `404 HANDOFF_NOT_FOUND`); any other failure of the read
 * throws, naming Dispatch's answer. */
async function newestRecord(
  latestHandoff: LatestHandoff,
  issue: string,
  word: string
): Promise<LatestHandoffRecord | undefined> {
  try {
    return await latestHandoff(issue, word);
  } catch (error) {
    if (
      error instanceof DispatchServiceError &&
      error.fromDispatch &&
      error.code === "HANDOFF_NOT_FOUND"
    ) {
      return undefined;
    }
    const answer =
      error instanceof DispatchServiceError && error.fromDispatch
        ? `${error.status} ${error.code}: ${error.message}`
        : messageFor(error);
    throw new Error(
      `handoff_complete could not read ${issue}'s newest ${word} handoff from Dispatch: ${answer}; complete again once Dispatch answers`
    );
  }
}

/** What a completion by `input.role` reports of `handoff`, the role's own file-backed phase, once
 * the issue has left it (the module doc's left-phase rule): the newest record of the phase with the
 * head it names; that record alone where it names no readable head, but for the implementer, whose
 * report is `@-` alone then; and `@-` alone where the phase has no record. */
async function leftRecordReport(
  input: Omit<HandoffReportInput, "phase">,
  handoff: { readonly word: string },
  jj: JjRunner
): Promise<HandoffReport> {
  const { issue } = issueBranch(input.env, FOR_HANDOFF);
  const record = await newestRecord(input.latestHandoff, issue, handoff.word);
  if (record === undefined) return standingReport(input.env, jj, input.standing);
  const head = recordHead(record.body);
  const report = { handoffId: record.id, handoffVersion: record.version };
  if (head !== undefined) return { commit: head, ...report };
  if (input.role !== "implementer") return report;
  return standingReport(input.env, jj, input.standing);
}

/** What a completion by `input.role` reports of its own phase once the issue has left it,
 * wherever the issue stands, as `findHandoffReport` reports it at a phase the role left: the report
 * of its file-backed phase (`FILE_BACKED`, `leftRecordReport`), the commit the workspace stands on
 * for a role with none, and nothing for the fresh agent of acceptance. */
export async function leftPhaseReport(
  input: Omit<HandoffReportInput, "phase">
): Promise<HandoffReport> {
  if (input.role === "acceptance") return {};
  const jj = input.jj ?? pathJj;
  const handoff = Object.values(FILE_BACKED).find((own) => own?.role === input.role);
  if (handoff === undefined) return standingReport(input.env, jj, input.standing);
  return leftRecordReport(input, handoff, jj);
}

/** What a completion by `role` reports while the issue stands at `phase`: the report of the phase
 * the completion is of (`completedPhase`). The fresh agent of the role `acceptance` names the
 * commit it reviewed itself, in `handoff_complete`'s `commit`, and writes no handoff record, so its
 * report reads neither Dispatch nor the workspace, which can move between its review and its call:
 * it is empty. */
export async function findHandoffReport(input: HandoffReportInput): Promise<HandoffReport> {
  const { role, env, standing } = input;
  if (role === "acceptance") return {};
  const jj = input.jj ?? pathJj;
  const of = completedPhase(role, input.phase);
  const handoff = FILE_BACKED[of];
  if (handoff === undefined || handoff.role !== role) return standingReport(env, jj, standing);
  // A phase the role left is the module doc's left-phase rule.
  if (of !== input.phase) return leftRecordReport(input, handoff, jj);
  const { issue, bookmark } = issueBranch(env, FOR_HANDOFF);
  const record = await newestRecord(input.latestHandoff, issue, handoff.word);
  if (record === undefined) throw new Error(missingRecord(issue, handoff.word));
  const report = { handoffId: record.id, handoffVersion: record.version };
  const head = recordHead(record.body);
  // In the phase it works, a role's record goes as it stands. Only the implementer's round, while
  // the issue stands in implementing, runs the workspace checks.
  if (role !== "implementer") return head === undefined ? report : { commit: head, ...report };

  // In implementing, the implementer's round is the commit its workspace stands on, `@-`:
  // `legion/<issue>@origin` must carry that commit, at the branch's tip or behind it, and the
  // record must name it. A record that names no readable head is refused before the workspace is
  // read, since the record is what has to change.
  if (head === undefined) {
    throw new Error(
      `the newest ${handoff.word} handoff of ${issue} (version ${record.version}) names no head: write the handoff again with \`head\` set to the 40-character lower-case commit you pushed as \`@-\`, as \`jj -R "$LEGION_WORKSPACE" log -r @- --no-graph -T commit_id\` prints it once the push succeeded (\`dispatch handoff-write --issue ${issue} --phase ${handoff.word} --body-file <file>\`), then complete again`
    );
  }
  const workspace = requiredVariable(env, "LEGION_WORKSPACE", FOR_HANDOFF);
  const stands = standing ?? (await jj(STANDING, workspace));
  // The branch's tip at origin when `@-` is on it, and nothing when it is not. A round that forgot
  // its push and wrote its record against the branch's tip at origin is refused here, and told of
  // its record too: once `@-` is pushed, a record naming that older tip names a commit the round's
  // work is not.
  const tip = await jj(
    ["log", "-r", `${pushedBranch(bookmark)} & ${stands}::`, "--no-graph", "-T", "commit_id"],
    workspace
  );
  if (tip === "") {
    throw new Error(
      `the commit this workspace stands on, ${stands}, is not on ${bookmark}@origin: push it with \`jj bookmark set ${bookmark} -r @- && jj git push --bookmark ${bookmark}\`; the handoff's \`head\` must name that pushed commit, and the newest ${handoff.word} handoff of ${issue} (version ${record.version}) names ${head}, so when that is another commit, write the handoff again with \`head\` set to ${stands} (\`dispatch handoff-write --issue ${issue} --phase ${handoff.word} --body-file <file>\`); then complete again`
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
