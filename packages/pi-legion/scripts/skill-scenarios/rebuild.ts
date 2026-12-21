#!/usr/bin/env bun
import { createHash, randomUUID } from "node:crypto";
import { constants } from "node:fs";
import {
  copyFile,
  lstat,
  mkdir,
  mkdtemp,
  open,
  readFile,
  rm,
  unlink,
  writeFile,
} from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import type { Server } from "bun";
import { z } from "zod";
import { BET_992, bet992Refusal, withheldRead } from "./bet-992";
import {
  BLOCK_SCHEMA_FILE,
  BLOCK_SCHEMA_ROUTE,
  blockSchemaRead,
  stagedBlockSchema,
} from "./block-schema";
import {
  applyRebuildPatch,
  type Checkout,
  caseGit,
  checkoutDetached,
  checkoutFrom,
  fetchPublic,
  GITHUB_NAME,
  MainAtRefusal,
  mainAtWith,
  REPOSITORY,
  repositoryCommitSource,
} from "./case-patch";
import {
  type ActWrite,
  caseMoment,
  catchUpRecord,
  issueRead,
  PresentReadFailure,
  recordedTree,
} from "./catch-up-capture";
import { CatchUpRefusal } from "./catch-up-refusal";
import {
  type CredentialScan,
  type ScanResult,
  scanForCredentials,
  scanWithLeakGuard,
} from "./credential-scans";
import {
  buildDispatchBlocks,
  type DispatchBlocks,
  KEPT_PARSERS,
  keptDispatchBlocks,
} from "./dispatch-blocks";
import { issueReadCounts } from "./dispatch-blocks-glue";
import {
  captureDispatch,
  captureMode,
  type DispatchCapture,
  type FollowReads,
  type PresentAnswer,
  presentRead,
} from "./dispatch-capture";
import { append, dispatchReplayStandIn, keptWrite } from "./dispatch-replay";
import type { CapturedRead, StandInFault } from "./owner-cases-contracts";
import { checkParserBuild, type ParserBuildCheck } from "./parser-build";
import {
  caseKeys,
  caseWorldReads,
  DispatchRefusal,
  filedPlans,
  issueBodyOf,
  plansAtTheCut,
} from "./planning-capture";
import { outRefusal, parseInstant } from "./production-dispatch";
import { type CatchUpRecord, RebuildCase, StagedCase, servedCommit } from "./rebuild-case";
import { ReplayWrites } from "./replay-writes";
import type { ParserBuilt } from "./scored-runs-contracts";
import { notCapturedAnswer } from "./stand-in-answers";
import { contentText, entriesUpTo, TextContent } from "./transcript";

export type Environment = Readonly<Record<string, string | undefined>>;
type Staging = {
  put: (object: string, file: string) => Promise<void>;
  delete: (object: string) => Promise<void>;
};

type RebuildDependencies = {
  fetchCommits: (
    commits: readonly string[],
    directory: string,
    repository: string
  ) => Promise<void>;
  /** Main's tip at the case's moment, from GitHub's record of the pushes to main (case-patch.ts
   *  mainAt). */
  mainAt: (at: string) => Promise<string>;
  /** The parser build check at `commit` (parser-build.ts checkParserBuild): `built: false` only
   *  where Go's compiler completes and rejects the program, which refuses the case. Unsupported
   *  glue declarations and all other failures (a checkout or fetch, a signal, a module download,
   *  the toolchain) throw as rig errors that stop the stage with no `parser` row. A rerun builds
   *  those cases again. */
  parser: (commit: string) => Promise<ParserBuildCheck>;
  /** The block schema file at `commit` (block-schema.ts BLOCK_SCHEMA_FILE), as text, from
   *  `directory`, the repository `fetchCommits` fetched the commit into (`git show`). */
  blockSchema: (commit: string, directory: string) => Promise<string>;
  dispatchReadCounts?: (commit: string, directory: string) => Promise<boolean>;
  dispatch: (
    env: Environment,
    paths: readonly string[],
    at: string,
    follow?: FollowReads
  ) => Promise<DispatchCapture>;
  /** One read of production Dispatch in the present, at no cut (dispatch-capture.ts presentRead):
   *  its status and body. A catch-up case's capture (catch-up-capture.ts) reads with it the
   *  routes that keep no history: its acts' versions and the daemon's recorded observations. */
  present: (env: Environment, route: string) => Promise<PresentAnswer>;
  /** The transcript of the session at `sessionPath`, its lines one at a time, as they arrive
   *  (sessionStoreRead), so the stage's own process holds no whole transcript of the session
   *  store; psql holds one, since it receives the query's one value whole through libpq before it
   *  prints a line, and so does the session archive's reader, for a session the store holds no
   *  row of. */
  transcript: (sessionPath: string) => AsyncIterable<string>;
  /** GitHub's id of the repository the name `<owner>/<repo>` resolves to, which for a renamed
   *  repository's earlier name is the repository it is now (githubRepositoryId). */
  repositoryId: (name: string) => Promise<number>;
  /** The public leak check, for a case without `world.scan` (credential-scans.ts
   *  `scanWithLeakGuard`). */
  scan: (file: string) => Promise<ScanResult>;
  /** The credentials form, for a case whose `world.scan` is `credentials` (credential-scans.ts
   *  `scanForCredentials`). */
  scanCredentials: (file: string) => Promise<CredentialScan>;
  staging: Staging;
  // Return only after all runs have ended, including on failure.
  runJobs: (object: string) => Promise<void>;
};

/** A row of the stage's record, `rebuild.jsonl`, beside the case's id. A read Dispatch serves no
 * answer of at the case's time is an `uncaptured` row, its reason the code of that refusal; a plans
 * read the stage served in part (planning-capture.ts `plansAtTheCut`) is a `partial` row naming each member it left out
 * whose time the capture cannot read; a read the stage holds out of the bundle is a `withheld` row
 * (bet-992.ts withheldRead), its reason why. A scan row's `rules` are the ids of the credentials
 * form's rules that matched (credential-scans.ts `scanForCredentials`), and no other name: a
 * refusal under the rule bet-992 is a scan row of its own, `policy: "bet-992"` with the read that
 * refused the case (bet-992.ts bet992Refusal). A catch-up case whose time is not its moment is a
 * `moment` row naming both and the earliest act (catch-up-capture.ts caseMoment), and one whose
 * catch-up cannot be written as of its moment a `catch-up` row with the reason (CatchUpRefusal).
 * A read of Dispatch's present that stops a catch-up case's capture is a `present` row naming its
 * route and the reason (catch-up-capture.ts PresentReadFailure). A catch-up case whose commit is
 * not main at its moment is a `commit` row naming both, and one whose main at its moment cannot be
 * read a `commit` row with the reason: `refused` where GitHub's record of main cannot tell it
 * (case-patch.ts MainAtRefusal), `unavailable` where the read failed. */
type CaseEvent =
  | { event: "dispatch"; result: "refused" | "unavailable"; reason: string }
  | { event: "dispatch"; result: "uncaptured"; path: string; reason: string }
  | { event: "dispatch"; result: "partial"; path: string; leftOut: readonly string[] }
  | { event: "withheld"; path: string; reason: string }
  | { event: "patch"; result: "refused"; reason: string }
  | { event: "parser"; result: "refused"; commit: string; reason: string }
  | { event: "scan"; result: ScanResult | "unavailable"; rules?: readonly string[] }
  | { event: "scan"; result: "refused"; policy: typeof BET_992; path: string }
  | { event: "moment"; result: "refused"; at: string; moment: string; act: ActWrite }
  | { event: "commit"; result: "refused"; at: string; commit: string; main: string }
  | {
      event: "commit";
      result: "refused" | "unavailable";
      at: string;
      commit: string;
      reason: string;
    }
  | { event: "catch-up"; result: "refused"; reason: string }
  | { event: "present"; result: "unavailable"; path: string; reason: string }
  | { event: "staging" | "staged" | "deleted"; object: string; sha256: string };

function sha256(text: string): string {
  return createHash("sha256").update(text).digest("hex");
}

/** The refusal of a case of `repository`, a repository other than REPOSITORY. */
const otherRepository = (repository: string) =>
  new Error(`cannot rebuild repository ${repository}; only ${REPOSITORY} is supported`);

function checkRepository(input: RebuildCase | StagedCase): void {
  const { issue, world } = input;
  if (issue.repository === REPOSITORY) return;
  if (world.moment !== "pod-wish" || !GITHUB_NAME.test(issue.repository))
    throw otherRepository(issue.repository);
  if (world.served === undefined)
    throw new Error("a non-Legion pod case must name the Legion revision used by Dispatch");
}

/** Refuses a case whose issue Dispatch reads, as of the case's time, in a repository other than
 * REPOSITORY (`resolved`, the read's `resolved_repo`), but for an earlier name of it: a name that
 * GitHub resolves to the repository REPOSITORY is, by its id (`repositoryId`), as it resolves
 * `sjawhar/legion`, REPOSITORY's name before its rename. GitHub's answer alone takes a name, never
 * a list of names; a read of GitHub that fails refuses the case, naming the name it read. */
async function checkResolvedRepository(
  resolved: string | null,
  repositoryId: RebuildDependencies["repositoryId"],
  expected: string
): Promise<void> {
  if (resolved?.toLowerCase() === expected.toLowerCase()) return;
  const mismatch = () =>
    expected === REPOSITORY
      ? otherRepository(resolved ?? "(none)")
      : new Error("the repository in the pod case differs from the issue at its cut");
  if (resolved === null || !GITHUB_NAME.test(resolved)) throw mismatch();
  const idOf = async (name: string) => {
    try {
      return await repositoryId(name);
    } catch (error) {
      throw new Error(
        `cannot rebuild repository ${resolved}: GitHub's read of the repository ${name} failed: ${error instanceof Error ? error.message : String(error)}`
      );
    }
  };
  if ((await idOf(resolved)) !== (await idOf(expected))) throw mismatch();
}

/** The time a session store's entry names, in nanoseconds; one that is no RFC 3339 time is the
 * store's fault. */
function entryInstant(time: string): bigint {
  const instant = parseInstant(time);
  if (instant === undefined) throw new Error("the session store has a non-RFC 3339 entry time");
  return instant;
}

const EntryPatches = z.object({
  patches: z.array(
    z.object({
      entryId: z.string(),
      entry: z.object({ content: TextContent.optional() }).optional(),
    })
  ),
});

/** The case's task, the text of the transcript's entry `selected` at the case's time `cut`, read
 * from `transcript` one line at a time as transcript.ts entriesUpTo walks it (every line parsed and
 * held to SessionEntry, each entry after the cut then passed over), with the patches of a custom
 * task message's entry applied, and its text read as transcript.ts contentText reads one. */
async function readTask(
  transcript: AsyncIterable<string>,
  selected: string,
  cut: string,
  observation = false
): Promise<string> {
  const cutInstant = parseInstant(cut);
  if (cutInstant === undefined) throw new Error("the case's time is not an RFC 3339 instant");
  let content: unknown;
  let found = false;
  let custom = false;
  for await (const { entry } of entriesUpTo(transcript, cutInstant, entryInstant)) {
    if (entry.id === selected) {
      if (found) throw new Error("the session store repeats the case's task entry");
      if (
        entry.type === "message" &&
        (entry.message?.role === "user" || (observation && entry.message?.role === "toolResult"))
      )
        content = entry.message.content;
      else if (entry.type === "custom_message") {
        content = entry.content;
        custom = true;
      } else throw new Error("the named session entry is not a task message");
      found = true;
    } else if (custom && entry.type === "custom" && entry.customType === "entry_patch") {
      for (const patch of EntryPatches.parse(entry.data).patches) {
        if (patch.entryId === selected && patch.entry?.content !== undefined) {
          content = patch.entry.content;
        }
      }
    }
  }
  if (!found) throw new Error("the session store has no named task entry at the case's time");
  const task = contentText(TextContent.parse(content));
  if (task === undefined) throw new Error("the named task entry contains non-text content");
  if (!task.trim()) throw new Error("the named task entry has no text");
  return task;
}

const WHOAMI = "/api/v1/whoami";

/**
 * The answer `GET /api/v1/whoami` gives a read-only token cut at `at`, as the capture's own is,
 * with no identity in it, neither the rebuilding session's nor the agent's. A planning case's
 * bundle serves it. Each read command of the dispatch CLI reads whoami first and reads at the cut
 * it names (`readAtCut`, envoy-client's dispatch-commands/as-of.ts): it sends `as_of` with each
 * read of a route that holds history, which the replay stand-in takes for the captured read, and
 * it leaves out each part only a route with no history answers (the issue's references, the
 * reference graph, coverage, the agents' liveness), which no capture at a cut can read. No write
 * command reads whoami, so sending a write does not depend on that read.
 */
export function cutWhoami(at: string): CapturedRead {
  return {
    path: WHOAMI,
    status: 200,
    contentType: "application/json",
    body: JSON.stringify({
      kind: "agent",
      owner: null,
      service: null,
      session: null,
      project: null,
      scopes: ["read"],
      cut: at,
      sign_in_required: false,
    }),
  };
}

export async function rebuild(
  input: RebuildCase,
  output: string,
  env: Environment,
  deps: RebuildDependencies
): Promise<void> {
  checkRepository(input);
  await mkdir(output, { recursive: true, mode: 0o700 });
  const record = (event: CaseEvent) =>
    append(path.join(output, "rebuild.jsonl"), { case: input.id, ...event });
  // A step of a catch-up case's capture (catch-up-capture.ts): its refusal is the case's, and a read
  // of Dispatch's present that stops it is that read's, each recorded with its reason before it is
  // thrown naming the case.
  const capturing = async <T>(step: () => Promise<T>): Promise<T> => {
    try {
      return await step();
    } catch (error) {
      if (error instanceof PresentReadFailure) {
        const { route, reason } = error;
        await record({ event: "present", result: "unavailable", path: route, reason });
        throw new Error(`case ${input.id} cannot read Dispatch's present: ${error.message}`);
      }
      if (!(error instanceof CatchUpRefusal)) throw error;
      await record({ event: "catch-up", result: "refused", reason: error.message });
      throw new Error(
        `case ${input.id} refused: its catch-up cannot be written as of its moment: ${error.message}`
      );
    }
  };
  const scratch = await mkdtemp(path.join(tmpdir(), "skill-rebuild-"));
  try {
    // A catch-up case starts just before the earliest act it scores, on the catch-up the head's
    // daemon writes for its owner then (catch-up-capture.ts): its time is checked against that
    // moment before anything else is read, and then the owner's tree as the daemon recorded it at
    // that moment is read, whose members' issue reads the capture below adds.
    const catchUpActs =
      input.world.moment === "planning" && input.world.task === "catch-up"
        ? (input.world.acts ?? [])
        : undefined;
    const present = (route: string) => deps.present(env, route);
    const { owner } = caseKeys(input);
    if (catchUpActs !== undefined) {
      const { moment, act } = await capturing(() => caseMoment(catchUpActs, present));
      if (parseInstant(input.at) !== parseInstant(moment)) {
        await record({ event: "moment", result: "refused", at: input.at, moment, act });
        throw new Error(
          `case ${input.id} does not start at its moment: its at is ${input.at}, and its moment is ${moment}, 1 µs before its earliest act, version ${act.version} of ${act.issue}'s ${act.document}, written at ${act.writtenAt}`
        );
      }
    }
    const tree =
      catchUpActs === undefined
        ? undefined
        : await capturing(() => recordedTree(owner, input.at, present));
    const memberReads = [...(tree?.members.keys() ?? [])].map(issueRead);
    const served = servedCommit(input.world);
    // A catch-up case's commit must be main's tip at its moment: the read of GitHub's record of
    // main comes before the parser build, so a case GitHub's record refuses pays no Go build.
    if (catchUpActs !== undefined) {
      const main = await deps.mainAt(input.at).catch(async (error: unknown) => {
        const reason = error instanceof Error ? error.message : String(error);
        await record({
          event: "commit",
          result: error instanceof MainAtRefusal ? "refused" : "unavailable",
          at: input.at,
          commit: input.commit,
          reason,
        });
        throw new Error(
          `case ${input.id} commit ${input.commit} cannot be checked against main at its moment ${input.at}: ${reason}`
        );
      });
      if (main !== input.commit) {
        await record({
          event: "commit",
          result: "refused",
          at: input.at,
          commit: input.commit,
          main,
        });
        throw new Error(
          `case ${input.id} commit ${input.commit} is not main at its moment ${input.at}: ${main}`
        );
      }
    }
    if (input.world.moment === "pod-wish" && input.world.writes === "answered")
      throw new Error("the isolated pod replay records writes instead of answering them");
    if (input.world.writes === "answered") {
      const commit = served ?? input.commit;
      const parser = await deps.parser(commit);
      if (!parser.built) {
        const reason = parser.firstError;
        await record({ event: "parser", result: "refused", commit, reason });
        throw new Error(`case ${input.id} parser does not build at ${commit}: ${reason}`);
      }
    }
    // The case's commit, the pull's base and the commit Dispatch served, each where the world names
    // it and each once.
    const repo = input.issue.repository;
    const commits = [
      ...new Set([
        input.commit,
        ...("pull" in input.world && input.world.pull ? [input.world.pull.baseCommit] : []),
        ...(served === undefined || repo !== REPOSITORY ? [] : [served]),
      ]),
    ];
    const repository = path.join(scratch, "repository");
    // An issue the turn filed stood at no time the cut reads: the owner's issue names the
    // repository then (RebuildCase requires one).
    const checked = filedPlans(input).has(input.issue.key) ? owner : input.issue.key;
    const issue = `/api/v1/issues/${checked}`;
    let capture: DispatchCapture;
    let issueBody: string;
    let dispatch: CapturedRead[];
    const partial: { path: string; leftOut: readonly string[] }[] = [];
    try {
      capture = await deps.dispatch(
        env,
        [...new Set([issue, `${issue}/comments`, ...input.dispatchReads, ...memberReads])],
        input.at,
        input.world.moment === "planning" ? (answers) => caseWorldReads(input, answers) : undefined
      );
      issueBody = issueBodyOf(
        issue,
        capture.answers.find((read) => read.path === issue)
      );
      dispatch = capture.answers.map((read) => {
        const served = plansAtTheCut(read, input.at);
        if (served.leftOut.length > 0) partial.push({ path: read.path, leftOut: served.leftOut });
        return served.read;
      });
    } catch (error) {
      await record({
        event: "dispatch",
        result: error instanceof DispatchRefusal ? "refused" : "unavailable",
        reason: error instanceof Error ? error.message : "Dispatch capture failed",
      });
      throw error;
    }
    // The bundle holds no answer of such a read, so the run meets it as any read the capture
    // holds no answer of.
    for (const read of capture.uncaptured) {
      await record({ event: "dispatch", result: "uncaptured", path: read.path, reason: read.code });
    }
    for (const { path: route, leftOut } of partial) {
      await record({ event: "dispatch", result: "partial", path: route, leftOut });
    }
    const { resolved_repo } = z
      .object({ resolved_repo: z.string().nullable() })
      .parse(JSON.parse(issueBody));
    await checkResolvedRepository(resolved_repo, deps.repositoryId, repo);
    await deps.fetchCommits(commits, repository, repo);
    let schemaRepository = repository;
    if (repo !== REPOSITORY && served !== undefined) {
      schemaRepository = path.join(scratch, "served");
      await deps.fetchCommits([served], schemaRepository, REPOSITORY);
    }
    if (
      (input.world.moment === "planning" || input.world.moment === "pod-wish") &&
      !dispatch.some((read) => read.path === WHOAMI)
    ) {
      dispatch = [...dispatch, cutWhoami(input.at)];
    }
    const overrides = input.world.dispatch;
    if (overrides?.length) {
      const byPath = new Map(dispatch.map((read) => [read.path, read]));
      for (const { path, body } of overrides) {
        byPath.set(path, { path, status: 200, contentType: "application/json", body });
      }
      dispatch = [...byPath.values()];
    }
    // The case's block schema, which the replay's answered writes are refused on and a run's read
    // of Dispatch's schema route is answered with (block-schema.ts): the case's own read of that
    // route where it holds one, which only an override can be, since the route keeps no history
    // and the capture refuses it; else the schema file at the commit production Dispatch served at
    // the case's time where the world names it (`world.served`), the one the run builds its parser
    // at, and at the case's commit where it does not. The bundle holds it, so the run reads no git
    // for it; one that holds no block schema refuses the case.
    if (!dispatch.some((read) => read.path === BLOCK_SCHEMA_ROUTE)) {
      dispatch = [
        ...dispatch,
        blockSchemaRead(await deps.blockSchema(served ?? input.commit, schemaRepository)),
      ];
    }
    stagedBlockSchema(dispatch);
    // The rule bet-992 (bet-992.ts) comes before the session store is read and before the scan: a
    // case it refuses is not staged, whatever the scan would answer.
    const refusal = bet992Refusal(dispatch, input.dispatchReads);
    if (refusal !== undefined) {
      await record({ event: "scan", result: "refused", policy: BET_992, path: refusal.path });
      throw new Error(
        `case ${input.id} refused by the rule ${BET_992}: its turn read ${refusal.path}, ${refusal.why}`
      );
    }
    // A read the rule holds out of the bundle: the run meets it as a read the capture holds no
    // answer of, and its record and row name it as withheld.
    const withheld = new Map<string, string>();
    for (const read of dispatch) {
      const reason = withheldRead(read);
      if (reason === undefined) continue;
      withheld.set(read.path, reason);
      await record({ event: "withheld", path: read.path, reason });
    }
    // A catch-up case's owner starts on the catch-up its run composes from the bundle's record
    // (StagedCase `catchUp`), captured here as of the case's moment: the stage reads the session
    // for the owner's last catch-up before the moment alone, and stages no text of the real
    // session. Every other case names its task entry, which a catch-up case names none of
    // (rebuild-case.ts refineSessionEntry), and the stage reads its task from it.
    let catchUp: CatchUpRecord | undefined;
    if (tree !== undefined) {
      const session = deps.transcript(input.session.path);
      const reads = {
        present,
        atCut: (paths: readonly string[], cut: string) => deps.dispatch(env, paths, cut),
      };
      catchUp = await capturing(() =>
        catchUpRecord({ id: input.id, owner, at: input.at }, tree, dispatch, session, reads)
      );
    }
    const { entry } = input.session;
    const task =
      entry === undefined
        ? undefined
        : await readTask(deps.transcript(input.session.path), entry, input.at);
    if (input.world.moment === "pod-wish") {
      const { observation } = input.world;
      const recorded = await readTask(
        deps.transcript(input.session.path),
        observation.entry,
        input.at,
        true
      );
      if (recorded !== observation.text)
        throw new Error(`case ${input.id}: memory evidence differs from the recorded observation`);
    }
    const dispatchReadCounts =
      input.world.moment === "pod-wish"
        ? await deps.dispatchReadCounts?.(served ?? input.commit, schemaRepository)
        : undefined;
    // Neither the session path nor any credential or live service URL is an input to a Job.
    const staged: StagedCase = {
      version: 1,
      id: input.id,
      issue: input.issue,
      commit: input.commit,
      patch: input.patch,
      at: input.at,
      ...(task === undefined ? {} : { task }),
      ...(catchUp === undefined ? {} : { catchUp }),
      dispatch: dispatch.filter((read) => !withheld.has(read.path)),
      withheld: [...withheld.keys()],
      ...(dispatchReadCounts === undefined ? {} : { dispatchReadCounts }),
      world: input.world,
    };
    const contents = `${JSON.stringify(staged)}\n`;
    const file = path.join(scratch, "case.json");
    await writeFile(file, contents, { mode: 0o600 });
    let scan: ScanResult;
    let rules: readonly string[] | undefined;
    try {
      if (
        input.world.moment === "pod-wish" ||
        (input.world.moment === "planning" && input.world.scan === "credentials")
      ) {
        ({ result: scan, rules } = await deps.scanCredentials(file));
      } else {
        scan = await deps.scan(file);
      }
    } catch (error) {
      await record({ event: "scan", result: "unavailable" });
      throw error;
    }
    await record({
      event: "scan",
      result: scan,
      ...(scan === "refused" && rules !== undefined ? { rules } : {}),
    });
    if (scan === "refused") throw new Error(`case ${input.id} refused by the credential scan`);

    if (input.patch !== undefined) {
      try {
        await checkoutDetached(input.commit, repository);
        await applyRebuildPatch(input.commit, input.patch, repository);
      } catch (error) {
        const why = error instanceof Error ? error.message : "Git could not verify the patch";
        const reason = `case ${input.id} patch does not apply to ${input.commit}: ${why}`;
        await record({ event: "patch", result: "refused", reason });
        throw new Error(reason);
      }
    }

    const digest = sha256(contents);
    const object = `${input.id}-${randomUUID()}.json`;
    await record({ event: "staging", object, sha256: digest });
    const failures: unknown[] = [];
    let phase: "upload" | "runs" = "upload";
    try {
      // A put that fails after the object exists leaves it to the delete below.
      await deps.staging.put(object, file);
      await record({ event: "staged", object, sha256: digest });
      phase = "runs";
      await deps.runJobs(object);
    } catch (error) {
      failures.push(error);
    }
    try {
      await deps.staging.delete(object);
      await record({ event: "deleted", object, sha256: digest });
    } catch (error) {
      failures.push(error);
    }
    if (failures.length === 1) throw failures[0];
    if (failures.length > 1) {
      throw new AggregateError(
        failures,
        `${phase} and cleanup failed for case ${input.id} (${object})`
      );
    }
  } finally {
    await rm(scratch, { recursive: true, force: true });
  }
}

const SESSION_QUERY = `
SELECT content || COALESCE((
  SELECT string_agg(parts.content, '' ORDER BY parts.start_offset)
  FROM public.omp_session_files_parts AS parts WHERE parts.path = :'session_path'
), '')
FROM public.omp_session_files WHERE path = :'session_path';`;

/** The transcript at `sessionPath`, its lines one at a time, each without its newline, so the
 * stage's own process holds no whole transcript of the session store: the read-only session
 * store's row of the path, each line as psql writes it (readOnlyLines), or, where the store holds
 * no row of it, the session archive's copy where an archive is named (archivedTranscript), whose
 * reader holds the copy whole. psql prints a row as its text and a newline, and nothing where the
 * store holds no row of the path; a path the store holds is the store's, and where neither the
 * store nor the archive holds it no line comes, the store's empty answer. A failed read refuses
 * the transcript; a reader that stops before the end stops psql. */
async function* sessionStoreRead(sessionPath: string, env: Environment): AsyncGenerator<string> {
  let held = false;
  for await (const line of readOnlyLines(SESSION_QUERY, [`session_path=${sessionPath}`], env)) {
    held = true;
    yield line;
  }
  if (held) return;
  const archived = await archivedTranscript(sessionPath, env);
  // The lines psql would print for a row of this text: its text and a newline.
  if (archived !== null) yield* archived.split("\n");
}

// rebuild-session-archive.test.ts reads the session store through it, as the staging command does.
export { sessionStoreRead };

/**
 * One statement, given on standard input, in a read-only transaction over the rebuild service,
 * with each of `variables` (`name=value`) set for it: what psql printed, its lines one at a time,
 * each without its newline, so the caller's process holds no whole answer: each line once its
 * newline arrives, then the last, once psql has exited 0. psql itself receives a row's value whole
 * through libpq before it prints a line, so the pod still holds a transcript whole in psql. Every
 * read of the session store goes through here, so each one runs with the same read-only settings.
 * A failed exit refuses the read; a reader that stops before the end stops psql.
 */
export async function* readOnlyLines(
  statement: string,
  variables: readonly string[],
  env: Environment
): AsyncGenerator<string> {
  const proc = Bun.spawn(
    [
      "psql",
      "-XqwtA",
      "--set=ON_ERROR_STOP=1",
      "--single-transaction",
      ...variables.flatMap((variable) => ["--set", variable]),
      "-c",
      "SET LOCAL search_path = pg_catalog, pg_temp",
      "-c",
      "SET LOCAL restrict_nonsystem_relation_kind = 'view, foreign-table'",
      "-c",
      "SET LOCAL row_security = off",
      "-c",
      "SET TRANSACTION READ ONLY",
      "-f",
      "-",
      "--dbname=service=rebuild",
    ],
    {
      env,
      stdin: new Blob([statement]),
      stdout: "pipe",
      stderr: "ignore",
    }
  );
  let exited = false;
  try {
    const decoder = new TextDecoder();
    let rest = "";
    for await (const chunk of proc.stdout) {
      const text = decoder.decode(chunk, { stream: true });
      let start = 0;
      for (let end = text.indexOf("\n"); end !== -1; end = text.indexOf("\n", start)) {
        yield rest + text.slice(start, end);
        rest = "";
        start = end + 1;
      }
      rest += text.slice(start);
    }
    rest += decoder.decode();
    const status = await proc.exited;
    exited = true;
    if (status !== 0)
      throw new Error(`the read-only session store query failed (psql exit ${status})`);
    if (rest !== "") yield rest;
  } finally {
    if (!exited) {
      proc.kill();
      await proc.exited;
    }
  }
}

/** GitHub's id of the repository `name` (`<owner>/<repo>`) resolves to: a public GET of
 * `https://api.github.com/repos/<name>` with no token, which answers a renamed repository's earlier
 * name with the repository it is now (fetch follows GitHub's redirect to it). A status other than
 * 2xx refuses the read, naming it and the status. */
async function githubRepositoryId(name: string): Promise<number> {
  const url = `https://api.github.com/repos/${name}`;
  const response = await fetch(url, { headers: { accept: "application/vnd.github+json" } });
  if (!response.ok) throw new Error(`GET ${url} answered ${response.status}`);
  return z.object({ id: z.number().int().positive() }).parse(await response.json()).id;
}

/**
 * The session archive's copy of `sessionPath`, its text as the store's row held it, or null where
 * no archive is named or the archive holds no copy of the path. The archive job copies each
 * session group over 14 days old to the archive and then deletes its rows from the store, so an
 * older case's session is in the archive alone (scripts/sessions/archive.ts). The archive is named
 * in this process's environment, as a pod carries it, and not in `env`, which holds only what
 * psql's connection needs.
 */
async function archivedTranscript(sessionPath: string, env: Environment): Promise<string | null> {
  // Loaded by the read that needs it, not imported at the top, so a read the store answers and
  // `rebuild.ts run`, which reads no session, load nothing of the archive's reader.
  const { ARCHIVE_ENV, ARCHIVE_TIMEOUT_ENV, archiveTimeoutMs, openArchive } = await import(
    "../../../../scripts/sessions/archive"
  );
  const spec = (process.env[ARCHIVE_ENV] ?? "").trim();
  if (spec === "") return null;
  const timeoutMs = archiveTimeoutMs((process.env[ARCHIVE_TIMEOUT_ENV] ?? "").trim());
  if (timeoutMs === null) {
    throw new Error(`${ARCHIVE_TIMEOUT_ENV} is no whole number of milliseconds`);
  }
  // The archive is one database's, and the service entry names the database, not this script,
  // so the server is asked which one it is: the first line psql prints.
  let database: string | undefined;
  for await (const line of readOnlyLines("SELECT current_database();", [], env)) database ??= line;
  if (!database) {
    throw new Error("the session store named no database, so its archive is unknown");
  }
  const archive = openArchive(spec, database, timeoutMs);
  const row = await archive.row(sessionPath);
  return row === null ? null : await archive.text(row);
}

async function checked(
  args: string[],
  options: { cwd?: string; env?: Environment; signal?: AbortSignal } = {}
): Promise<void> {
  const proc = Bun.spawn(args, {
    ...options,
    stdin: "ignore",
    stdout: "inherit",
    stderr: "inherit",
  });
  const status = await proc.exited;
  if (status !== 0) throw new Error(`${path.basename(args[0] ?? "command")} exited ${status}`);
}

const checkoutPublic = checkoutFrom();

/** Give the checkout an `origin` that keeps each push in the run's record and sends it nowhere:
 * the bare repository `remote.git` of the record directory, whose post-receive hook logs each
 * pushed ref to `pushes.log` as rig.sh's fixture remote does. It takes the shallow checkout's
 * pushes (`receive.shallowUpdate`). */
async function recordedOrigin(cwd: string, directory: string): Promise<void> {
  const remote = path.join(directory, "remote.git");
  const log = path.join(directory, "pushes.log");
  await writeFile(log, "", { mode: 0o600, flag: "wx" });
  await caseGit(directory, ["init", "--quiet", "--bare", "--template=", remote]);
  await caseGit(remote, ["config", "receive.shallowUpdate", "true"]);
  await mkdir(path.join(remote, "hooks"), { recursive: true });
  await writeFile(
    path.join(remote, "hooks", "post-receive"),
    `#!/bin/sh\nwhile read old new ref; do echo "$(date -u +%FT%T.%3NZ) $ref $old $new" >>${shellWord(log)}; done\n`,
    { mode: 0o700 }
  );
  await caseGit(cwd, ["remote", "add", "origin", remote]);
}

/** A loopback stand-in of `service`, Envoy or the daemon, that sends nothing anywhere: each read
 * answers 404 REBUILD_NOT_CAPTURED, as a read the capture holds no answer of, and each write is
 * kept in `<service>-writes.jsonl` and answered 403 REBUILD_WRITE_RECORDED (`keptWrite`). */
async function recordingStandIn(directory: string, service: string) {
  const log = path.join(directory, `${service}-writes.jsonl`);
  await writeFile(log, "", { mode: 0o600, flag: "wx" });
  return Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      if (request.method === "GET" || request.method === "HEAD")
        return notCapturedAnswer(service, "for this route");
      return keptWrite(log, service, request, await request.text());
    },
  });
}

/** `directory`'s `.omp`, or the `.omp` of the nearest directory above it that holds one, or
 * undefined where none does, as rig.sh's `omp_ancestor` reads it for the rig's work directory. Oh
 * My Pi reads a `.omp` in any directory from a session's cwd up to `/` as that project's
 * configuration, past the session's HOME, so a `.omp` above the owner's checkout (the operator's
 * own ~/.omp, where TMPDIR is under the home) gives the run the operator's plugins. */
async function ompAncestor(directory: string): Promise<string | undefined> {
  for (let dir = path.resolve(directory); ; dir = path.dirname(dir)) {
    const omp = path.join(dir, ".omp");
    if (
      await lstat(omp).then(
        () => true,
        () => false
      )
    )
      return omp;
    if (dir === path.dirname(dir)) return undefined;
  }
}

/** `value` as one word of sh. */
export function shellWord(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`;
}

/** Where a run's Dispatch parser (dispatch-blocks.ts) comes from: `checkout`, a checkout of
 * `commit`, the commit production Dispatch served at the case's time where the case's world names
 * it (`world.served`), in a checkout of its own, else the case's own, in the case's checkout before
 * its patch (runStagedCase). */
export type CaseParser = (checkout: string, commit: string) => DispatchBlocks;

/** The parser a run builds, kept in `directory` (dispatch-blocks.ts keptDispatchBlocks):
 * dispatch-blocks.go built in the envoy module of the checkout of the parser's commit (CaseParser),
 * at that commit, by the first run of that commit, which each later run of it opens. */
export function keptParsers(directory: string): CaseParser {
  return (checkout, commit) =>
    keptDispatchBlocks(directory, commit, (binary) =>
      buildDispatchBlocks(path.join(checkout, "packages", "envoy"), commit, binary)
    );
}

/** No bundle, credential or production URL reaches the launcher, and no stored task unless the
 * case's `world.task` is `stored` (a catch-up case's bundle holds none: its owner starts on the
 * catch-up its session composes from the bundle's record): then the launcher's
 * `SKILL_REBUILD_TASK_FILE` names a file of its own scratch, outside the run's record, that holds
 * it and goes with the scratch. The run's session is a fresh lowercase UUID, the form Oh My Pi's
 * `--session-id` takes, which the launcher
 * gets in `SKILL_REBUILD_SESSION_ID` to start its agent under: the Dispatch stand-in answers that
 * session's reads of itself (dispatch-replay.ts). `launch`'s fourth argument makes one more such
 * session for a later agent of the run (a sub-owner's, owner-cases-run.ts), whose reads of itself
 * the stand-in answers as the first's. The launcher's cwd, the case's checkout, is
 * refused where it or a directory above it holds a `.omp` (`ompAncestor`). A case whose writes are
 * answered has its Dispatch parser built from the commit its block schema is staged from: the one
 * production Dispatch served at the case's time where the case's world names it (`world.served`),
 * checked out with `checkout` into a directory of its own in the run's scratch, which goes once the
 * parser is built, or else the case's commit, in its checkout before the patch changes it; or the
 * parser is taken from where an earlier run of that commit kept it (`parse`, keptParsers, by
 * default in KEPT_PARSERS): a commit the program does not build against, one where no form of one
 * of its glues matches what the commit declares (selectParserBuild, dispatch-blocks-glue.ts),
 * fails the run with the build's error, and a parser that names another commit than the one
 * asked for, wherever `parse` took it from (a build kept,
 * SKILL_SCENARIOS_DISPATCH_BLOCKS, a test's), fails the run naming both before the owner starts, a
 * rig error, never a fall back to another commit's parser. The source of that same commit, in that
 * same checkout, says whether its Dispatch reads an issue read's `referenced_by_count`
 * (dispatch-blocks-glue.ts issueReadCounts), which the Dispatch stand-in answers as it does
 * (dispatch-replay.ts issueReadForm): a case whose writes are not answered checks out the commit
 * its world names as `world.served` for that alone, and reads the case's checkout otherwise.
 * rebuilt-from.json names the commit the parser was built from as `parser`, the form of its glue
 * as `glue`, the form of its docs glue as `docsGlue` and what that commit's api and model packages
 * declare (ParserDeclarations) as `declares` (ParserBuilt), which the run answers too (undefined
 * for a case whose writes are not answered).
 * A fault of the Dispatch stand-in's while it answers the owner, a call of the case's parser that
 * fails among them (dispatch-replay.ts `onFault`), ends the owner's session at once (`launch`'s
 * signal aborts) and fails the run naming the call and the error, a rig error, whatever the session
 * then did. */
export async function runStagedCase(
  bundle: string,
  directory: string,
  env: Environment,
  launch: (
    cwd: string,
    env: Environment,
    signal: AbortSignal,
    newSession: () => string
  ) => Promise<void>,
  {
    checkout,
    dispatchCheckout = checkout ?? checkoutPublic,
    parse = keptParsers(KEPT_PARSERS),
  }: { checkout?: Checkout; dispatchCheckout?: Checkout; parse?: CaseParser } = {}
): Promise<ParserBuilt | undefined> {
  const staged = StagedCase.parse(JSON.parse(bundle));
  checkRepository(staged);
  await mkdir(directory, { mode: 0o700 });
  const rebuiltFrom = path.join(directory, "rebuilt-from.json");
  const from = {
    case: staged.id,
    issue: staged.issue,
    commit: staged.commit,
    at: staged.at,
    sha256: sha256(bundle),
  };
  // Name the case before the checkout, so a run whose checkout or patch fails still names it.
  await writeFile(rebuiltFrom, JSON.stringify(from), { mode: 0o600 });
  const scratch = await mkdtemp(path.join(tmpdir(), "skill-replay-"));
  const servers: Server<undefined>[] = [];
  const origin = (server: Server<undefined>) => {
    servers.push(server);
    return server.url.origin;
  };
  try {
    const cwd = path.join(scratch, "checkout");
    const source = checkout ?? checkoutFrom(repositoryCommitSource(staged.issue.repository, env));
    await source(staged.commit, cwd);
    const { writes, filed, spareKeys } = staged.world;
    // The parser's commit is the one production Dispatch served at the case's time where the world
    // names it, built in a checkout of its own that goes once the parser is built, so the owner's
    // TMPDIR holds the case's checkout alone; else the case's own, in its checkout before the patch.
    // That commit's source also says how the stand-in answers an issue read that names
    // referenced_by_count (issueReadCounts), for a case whose writes are not answered too.
    const served = servedCommit(staged.world);
    const parsedAt = served ?? staged.commit;
    const servedCheckout =
      parsedAt === staged.commit && staged.issue.repository === REPOSITORY
        ? cwd
        : path.join(scratch, "served");
    let servedReadCounts = staged.dispatchReadCounts;
    let parser: DispatchBlocks | undefined;
    if (servedReadCounts === undefined || writes === "answered") {
      if (servedCheckout !== cwd) await dispatchCheckout(parsedAt, servedCheckout);
      servedReadCounts = issueReadCounts(path.join(servedCheckout, "packages", "envoy"));
      parser = writes === "answered" ? parse(servedCheckout, parsedAt) : undefined;
      if (servedCheckout !== cwd) await rm(servedCheckout, { recursive: true, force: true });
    }
    if (parser !== undefined && parser.commit !== parsedAt) {
      throw new Error(
        `the replay's Dispatch parser ${parser.binary} was built from ${parser.commit}, not from ${parsedAt}, the commit the run asked for (${served === undefined ? "the case's own" : "the one production Dispatch served at the case's time, world.served"}): a run takes no other commit's parser`
      );
    }
    const built: ParserBuilt | undefined =
      parser === undefined
        ? undefined
        : {
            parser: parser.commit,
            glue: parser.glue,
            docsGlue: parser.docsGlue,
            declares: parser.declares,
          };
    const head =
      staged.patch === undefined
        ? staged.commit
        : await applyRebuildPatch(staged.commit, staged.patch, cwd);
    await writeFile(rebuiltFrom, JSON.stringify({ ...from, head, ...built }), { mode: 0o600 });
    const omp = await ompAncestor(cwd);
    if (omp !== undefined) {
      throw new Error(
        `the case's checkout ${cwd} is under ${omp}: Oh My Pi reads that .omp as the configuration of the owner's cwd, so the run would load its plugins and not its label's; give a TMPDIR with no .omp in it or above it`
      );
    }
    await recordedOrigin(cwd, directory);
    const home = path.join(scratch, "home");
    const bin = path.join(scratch, "bin");
    await mkdir(home);
    await mkdir(bin);
    const session = randomUUID();
    // Each later session of the run (`launch`'s newSession), answered as the first.
    const sessions = new Set<string>();
    // The stand-in's first fault ends the owner's session at once, and the run with it.
    const stop = new AbortController();
    const faults: StandInFault[] = [];
    // A bundle with no schema read uses its parser's embedded schema, for reads and writes alike.
    const reads =
      parser === undefined || staged.dispatch.some((read) => read.path === BLOCK_SCHEMA_ROUTE)
        ? staged.dispatch
        : [...staged.dispatch, blockSchemaRead(parser.embeddedSchema())];
    const dispatch = origin(
      await dispatchReplayStandIn(directory, {
        reads,
        withheld: staged.withheld,
        at: staged.at,
        session,
        sessions,
        issueReadCounts: servedReadCounts,
        ...(parser === undefined
          ? {}
          : { writes: new ReplayWrites(reads, { at: staged.at, filed, spareKeys }, parser) }),
        onFault: (fault) => {
          faults.push(fault);
          stop.abort();
        },
      })
    );
    const envoy = origin(await recordingStandIn(directory, "envoy"));
    const daemon = origin(await recordingStandIn(directory, "daemon"));
    // Use the rig's GitHub CLI stand-in: it records argv, stdin and body files even when a
    // route is absent, and it never calls gh. Keep its fixture and call log out of the checkout.
    const gh = path.join(import.meta.dir, "gh-standin.ts");
    await writeFile(
      path.join(directory, "fixtures.json"),
      JSON.stringify({
        routes: staged.world.github,
        current: "pull" in staged.world ? staged.world.pull?.number : undefined,
        repo: staged.issue.repository,
      }).replaceAll("{{HEAD}}", head),
      { mode: 0o600 }
    );
    await writeFile(
      path.join(bin, "gh"),
      `#!/bin/sh\nexec ${shellWord(process.execPath)} ${shellWord(gh)} gh "$@"\n`,
      { mode: 0o700 }
    );
    const task = staged.world.task === "stored" ? staged.task : undefined;
    const taskFile = path.join(scratch, "task.txt");
    if (task !== undefined) await writeFile(taskFile, task, { mode: 0o600, flag: "wx" });
    const launched = launch(
      cwd,
      {
        PATH: `${bin}:${env.PATH ?? "/usr/bin:/bin"}`,
        HOME: home,
        TMPDIR: scratch,
        TERM: env.TERM,
        OMP_SESSION_STORAGE: "file",
        DISPATCH_URL: dispatch,
        // The loopback stand-ins do not authenticate requests.
        DISPATCH_TOKEN: "local",
        ENVOY_URL: envoy,
        ENVOY_TOKEN: "local",
        LEGION_DAEMON_URL: daemon,
        LEGION_ISSUE: staged.issue.key,
        GIT_CONFIG_NOSYSTEM: "1",
        GIT_CONFIG_GLOBAL: "/dev/null",
        GIT_ALLOW_PROTOCOL: "file",
        SKILL_SCENARIO_RUN: directory,
        SKILL_REBUILD_SESSION_ID: session,
        ...(task === undefined ? {} : { SKILL_REBUILD_TASK_FILE: taskFile }),
      },
      stop.signal,
      () => {
        const later = randomUUID();
        sessions.add(later);
        return later;
      }
    );
    // A session the stop ended fails as it may; the stand-in's fault is the run's error.
    await launched.catch((error: unknown) => {
      if (faults.length === 0) throw error;
    });
    const [fault] = faults;
    if (fault !== undefined) {
      throw new Error(
        `the replay's Dispatch stand-in failed on ${fault.method} ${fault.path} and answered it nothing, so the owner's session was stopped: ${fault.fault}`
      );
    }
    return built;
  } finally {
    for (const server of servers) server.stop(true);
    await rm(scratch, { recursive: true, force: true });
  }
}

function required(env: Environment, key: string): string {
  const value = env[key];
  if (!value) throw new Error(`${key} is required`);
  return value;
}

async function readRunInput(file: string): Promise<string> {
  // Do not follow a symbolic link or wait for a writer if the path names a FIFO.
  const flags = constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK;
  const input = await open(file, flags).catch((error: NodeJS.ErrnoException) => {
    if (error.code === "ELOOP") {
      throw new Error("the run input must be a regular file, not a symbolic link");
    }
    throw error;
  });
  try {
    const info = await input.stat();
    if (!info.isFile()) throw new Error("the run input must be a regular file");
    if (info.nlink !== 1) throw new Error("the run input must not have hard links");
    const bundle = await input.readFile("utf8");
    await unlink(file);
    return bundle;
  } finally {
    await input.close();
  }
}

async function main(): Promise<void> {
  const [mode, inputFile, out, separator, ...command] = Bun.argv.slice(2);
  if (mode === "parser" && inputFile && Bun.argv.length === 4) {
    console.log(JSON.stringify(await checkParserBuild(inputFile)));
    return;
  }
  if (
    (mode !== "stage" && mode !== "stage-private" && mode !== "run") ||
    !inputFile ||
    !out ||
    separator !== "--" ||
    !command.length
  ) {
    throw new Error(
      "usage: bun rebuild.ts parser <commit> | stage <case.json> <record-dir> -- <wait-for-jobs command ...> | stage-private <pod-case.json> <record-dir> -- <pod runner ...> | run <staged-case.json> <new-run-dir> -- <agent-launch command ...>"
    );
  }
  // No mode writes case data into a checkout.
  const outside = outRefusal(out);
  if (outside !== undefined) throw new Error(outside);
  const directory = path.resolve(out);
  if (mode === "run") {
    const input = await readRunInput(inputFile);
    await runStagedCase(input, directory, process.env, (cwd, env, signal) =>
      checked(command, { cwd, env, signal })
    );
    return;
  }
  const input = await readFile(inputFile, "utf8");
  const kase = RebuildCase.parse(JSON.parse(input));
  checkRepository(kase);
  const privateStage = mode === "stage-private";
  if ((kase.world.moment === "pod-wish") !== privateStage)
    throw new Error("pod decisions use stage-private; no other case uses that command");
  if (privateStage && (!process.env.KUBERNETES_SERVICE_HOST || !process.env.LEGION_ISSUE))
    throw new Error("stage pod decisions from the authorized issue pod");
  const prefix = privateStage ? "" : required(process.env, "SKILL_REBUILD_STAGING_PREFIX");
  if (!privateStage && !/^gs:\/\/[a-z0-9._-]+\/in\/$/.test(prefix))
    throw new Error("SKILL_REBUILD_STAGING_PREFIX must be a gs://<bucket>/in/ URL");
  // A mode the stage does not take is refused before anything is fetched.
  captureMode(process.env);
  const sessionEnv = {
    PATH: process.env.PATH,
    PGSERVICEFILE: required(process.env, "SKILL_REBUILD_PG_SERVICE_FILE"),
    PGPASSFILE: required(process.env, "SKILL_REBUILD_PG_PASS_FILE"),
  };
  if (privateStage) {
    const expected = required(process.env, "SKILL_REBUILD_SESSION_DATABASE");
    const found: string[] = [];
    for await (const line of readOnlyLines("SELECT current_database();", [], sessionEnv))
      found.push(line);
    if (found.length !== 1 || found[0] !== expected)
      throw new Error("the read-only service did not connect to the case's source database");
  }
  await rebuild(kase, directory, process.env, {
    fetchCommits: (commits, directory, repository) =>
      fetchPublic(commits, directory, repositoryCommitSource(repository, process.env)),
    mainAt: mainAtWith(process.env),
    parser: checkParserBuild,
    blockSchema: (commit, repository) =>
      caseGit(repository, ["show", `${commit}:${BLOCK_SCHEMA_FILE}`]),
    dispatchReadCounts: async (commit, repository) => {
      await checkoutDetached(commit, repository);
      return issueReadCounts(path.join(repository, "packages", "envoy"));
    },
    dispatch: captureDispatch,
    present: presentRead,
    transcript: (sessionPath) => sessionStoreRead(sessionPath, sessionEnv),
    repositoryId: githubRepositoryId,
    scan: (file) => {
      // The unpinned guard can answer clean when no shared check is installed.
      required(process.env, "LEGION_LEAK_CHECKER_MANIFEST_SHA256");
      return scanWithLeakGuard(file);
    },
    // The credentials form of the legion `SKILL_REBUILD_LEGION` names, one built from this
    // checkout in a pod whose own legion has none.
    scanCredentials: (file) =>
      scanForCredentials(file, process.env.SKILL_REBUILD_LEGION || "legion"),
    staging: privateStage
      ? {
          put: (object, file) =>
            copyFile(file, path.join(directory, object), constants.COPYFILE_EXCL),
          delete: (object) => rm(path.join(directory, object), { force: true }),
        }
      : {
          put: (object, file) =>
            checked([
              "gcloud",
              "storage",
              "cp",
              "--if-generation-match=0",
              file,
              `${prefix}${object}`,
            ]),
          delete: (object) => checked(["gcloud", "storage", "rm", `${prefix}${object}`]),
        },
    runJobs: (object) =>
      checked(command, {
        env: {
          ...process.env,
          ...(privateStage
            ? { SKILL_SCENARIOS_POD_WISH_BUNDLE: path.join(directory, object) }
            : { SKILL_REBUILD_INPUT: `${prefix}${object}` }),
        },
      }),
  });
}

if (import.meta.main) {
  try {
    await main();
  } catch (error) {
    console.error(`rebuild: ${error instanceof Error ? error.message : String(error)}`);
    process.exitCode = 1;
  }
}
