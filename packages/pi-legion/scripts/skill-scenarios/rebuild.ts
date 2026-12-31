#!/usr/bin/env bun
import { createHash, randomUUID } from "node:crypto";
import { constants } from "node:fs";
import { lstat, mkdir, mkdtemp, open, readFile, rm, unlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import type { MeV2 } from "@legion/contracts/dispatch-api-v2";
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
  MainAtRefusal,
  mainAtWith,
  REPOSITORY,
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
  fetchCommits: (commits: readonly string[], directory: string) => Promise<void>;
  mainAt: (at: string) => Promise<string>;
  parser: (commit: string) => Promise<ParserBuildCheck>;
  blockSchema: (commit: string, directory: string) => Promise<string>;
  dispatch: (
    env: Environment,
    paths: readonly string[],
    at: string,
    follow?: FollowReads
  ) => Promise<DispatchCapture>;
  present: (env: Environment, route: string) => Promise<PresentAnswer>;
  transcript: (sessionPath: string) => AsyncIterable<string>;
  repositoryId: (name: string) => Promise<number>;
  scan: (file: string) => Promise<ScanResult>;
  scanCredentials: (file: string) => Promise<CredentialScan>;
  staging: Staging;
  runJobs: (object: string) => Promise<void>;
};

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

const otherRepository = (repository: string) =>
  new Error(`cannot rebuild repository ${repository}; only ${REPOSITORY} is supported`);

function checkRepository(repository: string): void {
  if (repository !== REPOSITORY) throw otherRepository(repository);
}

const GITHUB_NAME = /^[A-Za-z0-9-]+\/(?!\.\.?$)[A-Za-z0-9._-]+$/;

async function checkResolvedRepository(
  resolved: string | null,
  repositoryId: RebuildDependencies["repositoryId"]
): Promise<void> {
  if (resolved === REPOSITORY) return;
  if (resolved === null || !GITHUB_NAME.test(resolved)) throw otherRepository(resolved ?? "(none)");
  const idOf = async (name: string) => {
    try {
      return await repositoryId(name);
    } catch (error) {
      throw new Error(
        `cannot rebuild repository ${resolved}: GitHub's read of the repository ${name} failed: ${error instanceof Error ? error.message : String(error)}`
      );
    }
  };
  if ((await idOf(resolved)) !== (await idOf(REPOSITORY))) throw otherRepository(resolved);
}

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

async function readTask(
  transcript: AsyncIterable<string>,
  selected: string,
  cut: string
): Promise<string> {
  const cutInstant = parseInstant(cut);
  if (cutInstant === undefined) throw new Error("the case's time is not an RFC 3339 instant");
  let content: unknown;
  let found = false;
  let custom = false;
  for await (const { entry } of entriesUpTo(transcript, cutInstant, entryInstant)) {
    if (entry.id === selected) {
      if (found) throw new Error("the session store repeats the case's task entry");
      if (entry.type === "message" && entry.message?.role === "user")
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

const WHOAMI = "/api/v2/me";

export function cutWhoami(at: string): CapturedRead {
  return {
    path: WHOAMI,
    status: 200,
    contentType: "application/json",
    body: JSON.stringify({
      kind: "agent",
      person: null,
      session: null,
      service: null,
      project: null,
      project_scope: null,
      scopes: ["read"],
      cut: at,
      member_kind: null,
      sign_in_required: false,
      admin: false,
    } satisfies MeV2),
  };
}

export async function rebuild(
  input: RebuildCase,
  output: string,
  env: Environment,
  deps: RebuildDependencies
): Promise<void> {
  checkRepository(input.issue.repository);
  await mkdir(output, { recursive: true, mode: 0o700 });
  const record = (event: CaseEvent) =>
    append(path.join(output, "rebuild.jsonl"), { case: input.id, ...event });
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
    if (input.world.writes === "answered") {
      const commit = served ?? input.commit;
      const parser = await deps.parser(commit);
      if (!parser.built) {
        const reason = parser.firstError;
        await record({ event: "parser", result: "refused", commit, reason });
        throw new Error(`case ${input.id} parser does not build at ${commit}: ${reason}`);
      }
    }
    const commits = [
      ...new Set([
        input.commit,
        ...(input.world.moment === "planning" ? [] : [input.world.pull.baseCommit]),
        ...(served === undefined ? [] : [served]),
      ]),
    ];
    const repository = path.join(scratch, "repository");
    await deps.fetchCommits(commits, repository);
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
    for (const read of capture.uncaptured) {
      await record({ event: "dispatch", result: "uncaptured", path: read.path, reason: read.code });
    }
    for (const { path: route, leftOut } of partial) {
      await record({ event: "dispatch", result: "partial", path: route, leftOut });
    }
    const { resolved_repo } = z
      .object({ resolved_repo: z.string().nullable() })
      .parse(JSON.parse(issueBody));
    await checkResolvedRepository(resolved_repo, deps.repositoryId);
    if (input.world.moment === "planning" && !dispatch.some((read) => read.path === WHOAMI)) {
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
    if (!dispatch.some((read) => read.path === BLOCK_SCHEMA_ROUTE)) {
      dispatch = [
        ...dispatch,
        blockSchemaRead(await deps.blockSchema(served ?? input.commit, repository)),
      ];
    }
    stagedBlockSchema(dispatch);
    const refusal = bet992Refusal(dispatch, input.dispatchReads);
    if (refusal !== undefined) {
      await record({ event: "scan", result: "refused", policy: BET_992, path: refusal.path });
      throw new Error(
        `case ${input.id} refused by the rule ${BET_992}: its turn read ${refusal.path}, ${refusal.why}`
      );
    }
    const withheld = new Map<string, string>();
    for (const read of dispatch) {
      const reason = withheldRead(read);
      if (reason === undefined) continue;
      withheld.set(read.path, reason);
      await record({ event: "withheld", path: read.path, reason });
    }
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
      world: input.world,
    };
    const contents = `${JSON.stringify(staged)}\n`;
    const file = path.join(scratch, "case.json");
    await writeFile(file, contents, { mode: 0o600 });
    let scan: ScanResult;
    let rules: readonly string[] | undefined;
    try {
      if (input.world.moment === "planning" && input.world.scan === "credentials") {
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

async function* sessionStoreRead(sessionPath: string, env: Environment): AsyncGenerator<string> {
  let held = false;
  for await (const line of readOnlyLines(SESSION_QUERY, [`session_path=${sessionPath}`], env)) {
    held = true;
    yield line;
  }
  if (held) return;
  const archived = await archivedTranscript(sessionPath, env);
  if (archived !== null) yield* archived.split("\n");
}

async function* readOnlyLines(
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

async function githubRepositoryId(name: string): Promise<number> {
  const url = `https://api.github.com/repos/${name}`;
  const response = await fetch(url, { headers: { accept: "application/vnd.github+json" } });
  if (!response.ok) throw new Error(`GET ${url} answered ${response.status}`);
  return z.object({ id: z.number().int().positive() }).parse(await response.json()).id;
}

async function archivedTranscript(sessionPath: string, env: Environment): Promise<string | null> {
  const { ARCHIVE_ENV, ARCHIVE_TIMEOUT_ENV, archiveTimeoutMs, openArchive } = await import(
    "../../../../scripts/sessions/archive"
  );
  const spec = (process.env[ARCHIVE_ENV] ?? "").trim();
  if (spec === "") return null;
  const timeoutMs = archiveTimeoutMs((process.env[ARCHIVE_TIMEOUT_ENV] ?? "").trim());
  if (timeoutMs === null) {
    throw new Error(`${ARCHIVE_TIMEOUT_ENV} is no whole number of milliseconds`);
  }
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

export function shellWord(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`;
}

export type CaseParser = (checkout: string, commit: string) => DispatchBlocks;

export function keptParsers(directory: string): CaseParser {
  return (checkout, commit) =>
    keptDispatchBlocks(directory, commit, (binary) =>
      buildDispatchBlocks(path.join(checkout, "packages", "envoy"), commit, binary)
    );
}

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
    checkout = checkoutPublic,
    parse = keptParsers(KEPT_PARSERS),
  }: { checkout?: Checkout; parse?: CaseParser } = {}
): Promise<ParserBuilt | undefined> {
  const staged = StagedCase.parse(JSON.parse(bundle));
  checkRepository(staged.issue.repository);
  await mkdir(directory, { mode: 0o700 });
  const rebuiltFrom = path.join(directory, "rebuilt-from.json");
  const from = {
    case: staged.id,
    issue: staged.issue,
    commit: staged.commit,
    at: staged.at,
    sha256: sha256(bundle),
  };
  await writeFile(rebuiltFrom, JSON.stringify(from), { mode: 0o600 });
  const scratch = await mkdtemp(path.join(tmpdir(), "skill-replay-"));
  const servers: Server<undefined>[] = [];
  const origin = (server: Server<undefined>) => {
    servers.push(server);
    return server.url.origin;
  };
  try {
    const cwd = path.join(scratch, "checkout");
    await checkout(staged.commit, cwd);
    const { writes, filed, spareKeys } = staged.world;
    const served = servedCommit(staged.world);
    const parsedAt = served ?? staged.commit;
    const servedCheckout = parsedAt === staged.commit ? cwd : path.join(scratch, "served");
    if (servedCheckout !== cwd) await checkout(parsedAt, servedCheckout);
    const servedReadCounts = issueReadCounts(path.join(servedCheckout, "packages", "envoy"));
    const parser = writes === "answered" ? parse(servedCheckout, parsedAt) : undefined;
    if (servedCheckout !== cwd) await rm(servedCheckout, { recursive: true, force: true });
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
    const sessions = new Set<string>();
    const stop = new AbortController();
    const faults: StandInFault[] = [];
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
    const gh = path.join(import.meta.dir, "gh-standin.ts");
    await writeFile(
      path.join(directory, "fixtures.json"),
      JSON.stringify({
        routes: staged.world.github,
        current: staged.world.moment === "planning" ? undefined : staged.world.pull.number,
        repo: REPOSITORY,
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
    (mode !== "stage" && mode !== "run") ||
    !inputFile ||
    !out ||
    separator !== "--" ||
    !command.length
  ) {
    throw new Error(
      "usage: bun rebuild.ts parser <commit> | stage <case.json> <record-dir> -- <wait-for-jobs command ...> | run <staged-case.json> <new-run-dir> -- <agent-launch command ...>"
    );
  }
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
  checkRepository(kase.issue.repository);
  const prefix = required(process.env, "SKILL_REBUILD_STAGING_PREFIX");
  if (!/^gs:\/\/[a-z0-9._-]+\/in\/$/.test(prefix)) {
    throw new Error("SKILL_REBUILD_STAGING_PREFIX must be a gs://<bucket>/in/ URL");
  }
  captureMode(process.env);
  const sessionEnv = {
    PATH: process.env.PATH,
    PGSERVICEFILE: required(process.env, "SKILL_REBUILD_PG_SERVICE_FILE"),
    PGPASSFILE: required(process.env, "SKILL_REBUILD_PG_PASS_FILE"),
  };
  await rebuild(kase, directory, process.env, {
    fetchCommits: fetchPublic,
    mainAt: mainAtWith(process.env),
    parser: checkParserBuild,
    blockSchema: (commit, repository) =>
      caseGit(repository, ["show", `${commit}:${BLOCK_SCHEMA_FILE}`]),
    dispatch: captureDispatch,
    present: presentRead,
    transcript: (sessionPath) => sessionStoreRead(sessionPath, sessionEnv),
    repositoryId: githubRepositoryId,
    scan: (file) => {
      required(process.env, "LEGION_LEAK_CHECKER_MANIFEST_SHA256");
      return scanWithLeakGuard(file);
    },
    scanCredentials: (file) =>
      scanForCredentials(file, process.env.SKILL_REBUILD_LEGION || "legion"),
    staging: {
      put: (object, file) =>
        checked(["gcloud", "storage", "cp", "--if-generation-match=0", file, `${prefix}${object}`]),
      delete: (object) => checked(["gcloud", "storage", "rm", `${prefix}${object}`]),
    },
    runJobs: (object) =>
      checked(command, { env: { ...process.env, SKILL_REBUILD_INPUT: `${prefix}${object}` } }),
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
