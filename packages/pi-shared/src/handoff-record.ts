import { type ExecFileException, execFile } from "node:child_process";
import { existsSync } from "node:fs";
import { posix as path } from "node:path";
import { promisify } from "node:util";
import { DISPATCH_KEY_PATTERN, type LegionRole, type LegionStepRole } from "@legion/contracts";
import {
  COMMIT_ID_PATTERN,
  COMMIT_ID_RULE_WORDS,
} from "@legion/contracts/dispatch-tools-constants";
import { LEGION_PHASES, type LegionIssue, type LegionPhase } from "@legion/contracts/legion-api";
import { staleGitLockNote } from "./git-lock";

export type JjRunner = (args: readonly string[], cwd: string) => Promise<string>;

export interface HandoffReport {
  readonly commit?: string;
  readonly report?: string;
}

export interface HandoffReportInput {
  readonly phase: LegionPhase;
  readonly completionPhase?: LegionIssue["completionPhase"];
  readonly step?: StepCopy;
  readonly role: LegionStepRole;
  readonly env: NodeJS.ProcessEnv;
  readonly report?: string;
  readonly deferMissingBookmark?: boolean;
  readonly mergedPullForBranch?: (
    branch: string,
    head: string
  ) => Promise<{ state: "merged"; head: string } | { state: "unverified" } | undefined>;
  readonly jj?: JjRunner;
}

export type HandoffRecordFields = Pick<
  HandoffReportInput,
  "phase" | "completionPhase" | "step" | "deferMissingBookmark" | "mergedPullForBranch"
>;

export type HandoffReporter = (
  issue: HandoffRecordFields,
  role: LegionStepRole,
  report: string | undefined
) => Promise<HandoffReport>;

const FILE_BACKED: Readonly<Partial<Record<LegionPhase, { word: string; role: LegionRole }>>> = {
  planning: { word: "plan", role: "planner" },
  implementing: { word: "implement", role: "implementer" },
  testing: { word: "test", role: "tester" },
  reviewing: { word: "review", role: "reviewer" },
};

const execFileAsync = promisify(execFile);

class MissingDirectoryError extends Error {}

function failureDetail(error: unknown): string {
  if (!(error instanceof Error)) return String(error);
  const { stderr, code, signal }: ExecFileException = error;
  const said = stderr?.trim();
  if (said) return said;
  const ended = signal ? ` (${signal})` : typeof code === "number" ? ` (exit code ${code})` : "";
  return `${error.message.trim()}${ended}`;
}

export function jjWithin(limitMs: number): JjRunner {
  return async (args, cwd) => {
    const limit = AbortSignal.timeout(limitMs);
    try {
      const { stdout } = await execFileAsync("jj", ["-R", cwd, ...args], {
        cwd,
        maxBuffer: 16 * 1024 * 1024,
        signal: limit,
      });
      return stdout.trim();
    } catch (error) {
      if (limit.aborted) {
        throw new Error(
          `jj ${args.join(" ")} in ${cwd} did not end within ${limitMs / 1_000} seconds and was stopped. ` +
            "jj waits without end for a watchman that does not answer. If a watchman process runs, end it by its process ID; in an issue's pod it starts again by itself. " +
            "Then send this call again. If jj is stopped again, tell the issue's architect."
        );
      }
      if (!existsSync(cwd)) {
        throw new MissingDirectoryError(
          `jj ${args.join(" ")} failed: the directory ${cwd} does not exist`
        );
      }
      const detail = failureDetail(error);
      const note = await staleGitLockNote(detail);
      throw new Error(`jj ${args.join(" ")} failed: ${detail}${note === "" ? "" : `\n${note}`}`);
    }
  };
}

function inStepCopy(jj: JjRunner, step: StepCopy | undefined): JjRunner {
  if (step === undefined) return jj;
  return async (args, cwd) => {
    try {
      return await jj(args, cwd);
    } catch (error) {
      if (!(error instanceof MissingDirectoryError)) throw error;
      throw new Error(
        `${error.message}. It is the working copy of your task's branch, ${step.bookmark}: run the \`legion working-copy --branch ${step.bookmark}\` command of your brief, which makes it and prints its path, commit and push your work there, then send this call again`
      );
    }
  };
}

export const pathJj = jjWithin(120_000);

export function paneHandoffReport(env: NodeJS.ProcessEnv, jj: JjRunner = pathJj): HandoffReporter {
  return (issue, role, report) =>
    findHandoffReport({
      phase: issue.phase,
      completionPhase: issue.completionPhase,
      ...(issue.deferMissingBookmark ? { deferMissingBookmark: true } : {}),
      ...(issue.mergedPullForBranch === undefined
        ? {}
        : { mergedPullForBranch: issue.mergedPullForBranch }),
      ...(issue.step === undefined ? {} : { step: issue.step }),
      role,
      env,
      jj,
      ...(report === undefined ? {} : { report }),
    });
}

function requiredVariable(env: NodeJS.ProcessEnv, name: string, purpose: string): string {
  const value = env[name];
  if (value === undefined || value === "") {
    throw new Error(`${name} is not set, so ${purpose}`);
  }
  return value;
}

const FOR_HANDOFF = "handoff_complete cannot find what to report";

function issueBranch(env: NodeJS.ProcessEnv, purpose: string): { issue: string; bookmark: string } {
  const issue = requiredVariable(env, "LEGION_ISSUE", purpose);
  if (!DISPATCH_KEY_PATTERN.test(issue)) {
    throw new Error(
      `LEGION_ISSUE ${JSON.stringify(issue)} is not a Dispatch issue key like LEGION-1`
    );
  }
  return { issue, bookmark: `legion/${issue}` };
}

export interface StepCopy {
  readonly workspace: string;
  readonly bookmark: string;
  readonly phase: LegionPhase;
  readonly pullRequest?: NonNullable<LegionIssue["tasks"]>[number]["pullRequest"];
}

const FOR_STEP = "the working copy of this session's step cannot be found";

export function stepCopy(
  env: NodeJS.ProcessEnv,
  record: Pick<LegionIssue, "phase" | "tasks">,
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
    return { workspace, bookmark: own.bookmark, phase: record.phase };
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
  return { workspace: taskDir(dir, own, bookmark), bookmark, phase };
}

export function taskReportStepCopy(
  env: NodeJS.ProcessEnv,
  phase: LegionPhase,
  branch: string | undefined,
  pullRequest: StepCopy["pullRequest"]
): StepCopy {
  const own = issueBranch(env, FOR_STEP);
  const bookmark = branch ?? own.bookmark;
  // biome-ignore lint/complexity/useLiteralKeys: claude-envoy disallows dot access on ProcessEnv.
  const dir = env["LEGION_WORKSPACE"] ?? "";
  return {
    workspace:
      phase === "reviewing" || dir === "" || bookmark === own.bookmark
        ? dir
        : taskDir(dir, own, bookmark),
    bookmark,
    phase,
    pullRequest,
  };
}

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
  if (stateDir === "/vws") {
    return path.join("/legion", "workspaces", owner, repository, `${name}.${part}`);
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

function pushedBranch(bookmark: string): string {
  return `remote_bookmarks(exact:${JSON.stringify(bookmark)}, exact:"origin")`;
}

function readPushedBranch(jj: JjRunner, bookmark: string, workspace: string): Promise<string> {
  return jj(
    ["log", "--ignore-working-copy", "-r", pushedBranch(bookmark), "--no-graph", "-T", "commit_id"],
    workspace
  );
}

const STANDING = ["log", "-r", "@-", "--no-graph", "-T", "commit_id"] as const;

/** The commit a workspace stands on, and the revision that names it in a command: `@-`, the
 * commit under the working copy, or `@` where the working copy is itself a merge, as a joiner's
 * `jj new <inputs>` makes it. `@-` of a merge names each input, and jj prints their ids with no
 * separator, which names no commit. */
async function standingCommit(
  jj: JjRunner,
  workspace: string
): Promise<{ readonly commit: string; readonly revision: "@" | "@-" }> {
  const under = await jj(STANDING, workspace);
  if (COMMIT_ID_PATTERN.test(under)) return { commit: under, revision: "@-" };
  const merge = await jj(["log", "-r", "@ & merges()", "--no-graph", "-T", "commit_id"], workspace);
  if (COMMIT_ID_PATTERN.test(merge)) return { commit: merge, revision: "@" };
  throw new Error(
    `jj log -r @- in ${workspace} printed ${JSON.stringify(under)}, which is not one commit id, and the working copy is no merge: check out the commit your work is on with \`jj new <commit>\`, then complete again`
  );
}

/** The words a refusal names a report's `head` in: the whole commit id, in the contracts' rule
 * for either object format (COMMIT_ID_PATTERN). */
const HEAD_WORDS = `its whole id of ${COMMIT_ID_RULE_WORDS}`;

function reportHead(report: string): string | undefined {
  let parsed: unknown;
  try {
    parsed = JSON.parse(report);
  } catch {
    return undefined;
  }
  if (parsed === null || typeof parsed !== "object" || !("head" in parsed)) return undefined;
  const head = parsed.head;
  return typeof head === "string" && COMMIT_ID_PATTERN.test(head) ? head : undefined;
}

export async function findPushedBranchHead(input: {
  readonly env: NodeJS.ProcessEnv;
  readonly step?: StepCopy;
  readonly jj?: JjRunner;
}): Promise<string> {
  const { env } = input;
  const jj = inStepCopy(input.jj ?? pathJj, input.step);
  const purpose = "ready_for_update cannot find the branch head to report";
  const workspace = stepWorkspace(env, input.step, purpose);
  const bookmark = input.step?.bookmark ?? issueBranch(env, purpose).bookmark;
  return readPushedBranch(jj, bookmark, workspace);
}

function completionPhaseOf(input: HandoffReportInput): LegionPhase {
  if (input.completionPhase !== undefined) return input.completionPhase;
  throw new Error(
    `handoff_complete cannot tell which phase the ${input.role}'s completion is of: the daemon's record of the issue, which stands in ${input.phase}, names no completionPhase for this claim. A daemon before contract entry 20261207105549_completion-phase names none: upgrade the Legion daemon, then complete again. A daemon from that entry names none where this claim has no run of a known phase at the issue's generation, or its completion is of no task of the issue's plan, which has no phase to complete`
  );
}

async function standingReport(input: HandoffReportInput, jj: JjRunner): Promise<HandoffReport> {
  const { commit } = await standingCommit(jj, stepWorkspace(input.env, input.step, FOR_HANDOFF));
  return { commit };
}

export async function findHandoffReport(input: HandoffReportInput): Promise<HandoffReport> {
  const { role, env, report } = input;
  const jj = inStepCopy(input.jj ?? pathJj, input.step);
  const at = input.step?.phase ?? input.phase;
  const of = completionPhaseOf(input);
  const handoff = FILE_BACKED[of];
  if (of === "step" && input.step?.phase === "step" && report !== undefined) {
    const head = reportHead(report);
    if (head === undefined) {
      throw new Error("Set report.head to the commit you checked.");
    }
    return { commit: head };
  }
  if (of === "reviewing" && input.step?.phase === "reviewing" && role === "implementer") {
    const head = report === undefined ? undefined : reportHead(report);
    if (report === undefined || head === undefined) {
      throw new Error("Set report.head to the commit you checked.");
    }
    return { commit: head, report };
  }
  if (handoff === undefined || handoff.role !== role) {
    return { ...(await standingReport(input, jj)), ...(report === undefined ? {} : { report }) };
  }
  const works = of === at;
  const own = issueBranch(env, FOR_HANDOFF);
  const bookmark = input.step?.bookmark ?? own.bookmark;
  if (report === undefined) {
    if (!works) return standingReport(input, jj);
    throw new Error(
      `the ${role}'s completion of ${of} carries its ${handoff.word} report: call handoff_complete again with \`report\`, the text of one JSON object holding \`head\`, the commit the work it reports was done against, ${HEAD_WORDS}, and the fields your role's instructions give`
    );
  }
  const head = reportHead(report);
  const copyArg =
    bookmark === own.bookmark ? "" : ` -R '${input.step?.workspace.replaceAll("'", "'\\''")}'`;
  if (head === undefined) {
    if (role !== "implementer") return { report };
    throw new Error(
      `your ${handoff.word} report names no head: complete again with the report's \`head\` set to the commit you pushed as \`@-\`, ${HEAD_WORDS}, as \`jj${copyArg || ' -R "$LEGION_WORKSPACE"'} log -r @- --no-graph -T commit_id\` prints it once the push succeeded`
    );
  }
  if (role !== "implementer" || !works) return { commit: head, report };

  const workspace = stepWorkspace(env, input.step, FOR_HANDOFF);
  const { commit: stands, revision: standing } = await standingCommit(jj, workspace);
  const tip = await jj(
    ["log", "-r", `${pushedBranch(bookmark)} & ${stands}::`, "--no-graph", "-T", "commit_id"],
    workspace
  );
  if (tip === "") {
    const known = input.step?.pullRequest;
    const knownHead =
      known?.state === "merged" && known.head !== undefined && COMMIT_ID_PATTERN.test(known.head)
        ? known.head
        : undefined;
    const origin =
      knownHead !== undefined ||
      input.deferMissingBookmark ||
      input.mergedPullForBranch !== undefined
        ? await readPushedBranch(jj, bookmark, workspace)
        : undefined;
    const lookup =
      origin === "" && knownHead === undefined
        ? await input.mergedPullForBranch?.(bookmark, stands)
        : undefined;
    const mergedHead =
      origin === ""
        ? (knownHead ?? (lookup?.state === "merged" ? lookup.head : undefined))
        : undefined;
    if (mergedHead !== undefined) {
      if (stands !== mergedHead) {
        throw new Error(
          `the pull request on ${bookmark} merged at ${mergedHead}, as this task's pull request names it, and ${bookmark} is not on origin, so this round's commit is ${mergedHead}, not the commit this workspace stands on, ${stands}. ` +
            `Preserve the newer work in its checkout. Record checkout ${JSON.stringify(workspace)}, branch ${bookmark}, and commit ${stands} in the task thread. ` +
            "Ask the architect for the assignment that covers that work. " +
            `When instructed to finish the original handoff, use its assigned checkout at ${mergedHead} and set report.head to that commit.`
        );
      }
      if (head !== mergedHead) {
        throw new Error(
          `your ${handoff.word} report names ${head} as its head, not the merged head this workspace stands on, ${mergedHead}, at which the pull request on ${bookmark} merged, as this task's pull request names it: complete again with the report's \`head\` set to ${mergedHead}`
        );
      }
      return { commit: mergedHead, report };
    }
    if (lookup?.state === "unverified") {
      throw new Error(
        `Dispatch has no verified merge for this launch on ${bookmark}. Nothing was recorded. Retry when Dispatch can verify its assigned pull request.`
      );
    }
    if (origin !== "" || !input.deferMissingBookmark) {
      throw new Error(
        `the commit this workspace stands on, ${stands}, is not on ${bookmark}@origin: push it with \`jj${copyArg} bookmark set ${bookmark} -r ${standing} && jj${copyArg} git push --bookmark ${bookmark}\`; the report's \`head\` must name that pushed commit, and your ${handoff.word} report names ${head}, so when that is another commit, set its \`head\` to ${stands}; then complete again`
      );
    }
  }
  if (head !== stands) {
    throw new Error(
      `your ${handoff.word} report names ${head} as its head, not the commit this workspace stands on, ${stands}${tip === "" ? "" : `, which ${bookmark}@origin carries`}: complete again with the report's \`head\` set to ${stands}`
    );
  }
  return { commit: head, report };
}
