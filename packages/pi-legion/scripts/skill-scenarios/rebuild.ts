#!/usr/bin/env bun
import { createHash, randomUUID } from "node:crypto";
import { appendFile, mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";
import { outage } from "@legion/contracts/http-status";
import { credentialDeadline } from "@legion/envoy-client/bearer";
import type { DispatchEnvironment } from "@legion/envoy-client/dispatch-config";
import type { Server } from "bun";
import { z } from "zod";
import { applyRebuildPatch, gitEnvironment } from "./case-patch";
import { parseInstant, resolveDispatch } from "./production-dispatch";
import { commitId, GhRoute, issueKey, nonEmpty } from "./scored-runs-contracts";

const REPOSITORY = "cybermonklabs/legion";
const DISPATCH_READ = /^\/api\/v1\/[!-~]+$/;
const REQUEST_TIMEOUT_MS = 60_000;
const ScratchName = z.string().regex(/^[A-Za-z0-9][A-Za-z0-9_-]*$/);
const ReadPath = z
  .string()
  .regex(DISPATCH_READ)
  .refine((value) => {
    const url = new URL(value, "http://localhost");
    return (
      `${url.pathname}${url.search}` === value && url.hash === "" && !url.searchParams.has("as_of")
    );
  });

export const CASE_ROLES = ["implementer", "merger", "architect", "reviewer"] as const;
export const CASE_MOMENTS = [
  "retro",
  "merging",
  "notice",
  "accepting",
  "implementing",
  "reviewing",
  "retro-closed",
  "retro-merged",
  "child-status",
] as const;

const CaseWorldFields = z.strictObject({
  role: z.enum(CASE_ROLES),
  moment: z.enum(CASE_MOMENTS),
  phase: z.enum(["retro", "merging"]).optional(),
  steps: z.array(nonEmpty).nonempty(),
  pull: z.strictObject({
    number: z.number().int().positive(),
    base: nonEmpty,
    baseCommit: commitId,
    head: nonEmpty,
  }),
  anchors: z.array(nonEmpty).nonempty(),
  github: z.array(GhRoute),
  dispatch: z
    .array(z.strictObject({ path: ReadPath, body: nonEmpty }))
    .refine((reads) => new Set(reads.map((read) => read.path)).size === reads.length, {
      message: "Dispatch override paths must be unique",
    })
    .optional(),
  input: z
    .discriminatedUnion("kind", [
      z.strictObject({ kind: z.literal("comment"), body: nonEmpty, issue: issueKey.optional() }),
      z.strictObject({ kind: z.literal("envoy"), message: nonEmpty }),
    ])
    .optional(),
  evidence: z
    .strictObject({
      failedCheck: nonEmpty.optional(),
      reviewThread: z
        .strictObject({
          id: nonEmpty,
          url: nonEmpty,
          comment: z.number().int().positive().optional(),
        })
        .optional(),
      laneOutput: nonEmpty.optional(),
      changedTextPath: nonEmpty.optional(),
      programNames: z
        .array(z.strictObject({ name: nonEmpty, definingPath: nonEmpty }))
        .nonempty()
        .optional(),
    })
    .optional(),
});
export const CaseWorld = CaseWorldFields.refine(
  ({ moment, phase }) => phase === undefined || moment === "notice",
  { path: ["phase"], message: "phase is only valid at the notice moment" }
);
export type CaseWorld = z.infer<typeof CaseWorld>;

export const RebuildCase = z.strictObject({
  id: ScratchName,
  issue: z.strictObject({
    key: issueKey,
    repository: z.string().regex(/^[\w.-]+\/[\w.-]+$/),
  }),
  commit: commitId,
  patch: nonEmpty.optional(),
  at: z.iso.datetime(),
  session: z.strictObject({ path: z.string().min(1), entry: z.string().min(1) }),
  dispatchReads: z.array(ReadPath).default([]),
  world: CaseWorld,
});
export type RebuildCase = z.infer<typeof RebuildCase>;

const RecordedRead = z.strictObject({
  path: ReadPath,
  status: z.number().int().min(200).max(499),
  contentType: z.string(),
  body: z.string(),
});
type RecordedRead = z.infer<typeof RecordedRead>;

const StagedCase = z.strictObject({
  version: z.literal(1),
  id: ScratchName,
  issue: RebuildCase.shape.issue,
  commit: RebuildCase.shape.commit,
  patch: RebuildCase.shape.patch,
  at: RebuildCase.shape.at,
  task: z.string().min(1),
  dispatch: z.array(RecordedRead),
  world: CaseWorld,
});
type StagedCase = z.infer<typeof StagedCase>;

type Environment = Readonly<Record<string, string | undefined>>;
type Checkout = (commit: string, directory: string) => Promise<void>;
type ScanResult = "clean" | "refused";
type Staging = {
  put: (object: string, file: string) => Promise<void>;
  delete: (object: string) => Promise<void>;
};

type RebuildDependencies = {
  fetchCommits: (commits: readonly string[], directory: string) => Promise<void>;
  dispatch: (
    env: DispatchEnvironment,
    paths: readonly string[],
    at: string
  ) => Promise<RecordedRead[]>;
  transcript: (sessionPath: string) => Promise<string>;
  scan: (file: string) => Promise<ScanResult>;
  staging: Staging;
  // Return only after all runs have ended, including on failure.
  runJobs: (object: string) => Promise<void>;
};

type CaseEvent =
  | { event: "dispatch"; result: "refused"; reason: string }
  | { event: "patch"; result: "refused"; reason: string }
  | { event: "scan"; result: ScanResult | "unavailable" }
  | { event: "staging" | "staged" | "deleted"; object: string; sha256: string };

async function append(file: string, row: object): Promise<void> {
  await appendFile(file, `${JSON.stringify(row)}\n`, { mode: 0o600 });
}

function sha256(text: string): string {
  return createHash("sha256").update(text).digest("hex");
}

function checkRepository(repository: string): void {
  if (repository !== REPOSITORY) {
    throw new Error(`cannot rebuild repository ${repository}; only ${REPOSITORY} is supported`);
  }
}

const TextContent = z.union([
  z.string(),
  z.array(z.looseObject({ type: z.string(), text: z.string().optional() })),
]);
const TranscriptEntry = z.looseObject({
  type: z.string(),
  id: z.string().optional(),
  timestamp: z.string().optional(),
  message: z.looseObject({ role: z.string(), content: z.unknown() }).optional(),
  content: z.unknown(),
  customType: z.string().optional(),
  data: z.unknown(),
});
const EntryPatches = z.object({
  patches: z.array(
    z.object({
      entryId: z.string(),
      entry: z.object({ content: TextContent.optional() }).optional(),
    })
  ),
});

function readTask(transcript: string, selected: string, cut: string): string {
  const cutInstant = parseInstant(cut);
  if (cutInstant === undefined) throw new Error("the case's time is not an RFC 3339 instant");
  let content: unknown;
  let found = false;
  let custom = false;
  for (const line of transcript.split("\n")) {
    if (!line.trim()) continue;
    const entry = TranscriptEntry.parse(JSON.parse(line));
    if (entry.timestamp === undefined) continue;
    const instant = parseInstant(entry.timestamp);
    if (instant === undefined) throw new Error("the session store has a non-RFC 3339 entry time");
    if (instant > cutInstant) continue;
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
  const parts = TextContent.parse(content);
  const task =
    typeof parts === "string"
      ? parts
      : parts
          .map((part) => {
            if (part.type !== "text" || part.text === undefined) {
              throw new Error("the named task entry contains non-text content");
            }
            return part.text;
          })
          .join("\n");
  if (!task.trim()) throw new Error("the named task entry has no text");
  return task;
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
  const scratch = await mkdtemp(path.join(tmpdir(), "skill-rebuild-"));
  try {
    const { baseCommit } = input.world.pull;
    const commits = baseCommit === input.commit ? [input.commit] : [input.commit, baseCommit];
    const repository = path.join(scratch, "repository");
    await deps.fetchCommits(commits, repository);
    const issue = `/api/v1/issues/${input.issue.key}`;
    let dispatch: RecordedRead[];
    try {
      dispatch = await deps.dispatch(
        {
          ...env,
          AGENT_SECRETS_SESSION: env.AGENT_SECRETS_SESSION ?? env.DISPATCH_SESSION_ID,
          DISPATCH_BROKER_TOKEN_FILE: undefined,
          DISPATCH_BROKER_DPOP_KEY_FILE: undefined,
          DISPATCH_TOKEN_BROKER_READ: "1",
          DISPATCH_TOKEN_BROKER_AS_OF: input.at,
          PERSON_SIGNIN_TRADE: "off",
        },
        [...new Set([issue, `${issue}/comments`, ...input.dispatchReads])],
        input.at
      );
    } catch (error) {
      await record({
        event: "dispatch",
        result: "refused",
        reason: error instanceof Error ? error.message : "Dispatch capture failed",
      });
      throw error;
    }
    const issueRead = dispatch.find((read) => read.path === issue);
    if (issueRead?.status !== 200)
      throw new Error("Dispatch did not serve the issue at the case's time");
    const { resolved_repo } = z
      .object({ resolved_repo: z.string().nullable() })
      .parse(JSON.parse(issueRead.body));
    checkRepository(resolved_repo ?? "(none)");
    const overrides = input.world.dispatch;
    if (overrides?.length) {
      const byPath = new Map(dispatch.map((read) => [read.path, read]));
      for (const { path, body } of overrides) {
        byPath.set(path, { path, status: 200, contentType: "application/json", body });
      }
      dispatch = [...byPath.values()];
    }
    const task = readTask(await deps.transcript(input.session.path), input.session.entry, input.at);
    // Neither the session path nor any credential or live service URL is an input to a Job.
    const staged: StagedCase = {
      version: 1,
      id: input.id,
      issue: input.issue,
      commit: input.commit,
      patch: input.patch,
      at: input.at,
      task,
      dispatch,
      world: input.world,
    };
    const contents = `${JSON.stringify(staged)}\n`;
    const file = path.join(scratch, "case.json");
    await writeFile(file, contents, { mode: 0o600 });
    let scan: ScanResult;
    try {
      scan = await deps.scan(file);
    } catch (error) {
      await record({ event: "scan", result: "unavailable" });
      throw error;
    }
    await record({ event: "scan", result: scan });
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
    await deps.staging.put(object, file);
    const failures: unknown[] = [];
    try {
      await record({ event: "staged", object, sha256: digest });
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
        `runs and cleanup failed for case ${input.id} (${object})`
      );
    }
  } finally {
    await rm(scratch, { recursive: true, force: true });
  }
}

/** Read the bundle's text without treating JSON escapes or field boundaries as prose. */
function* scanLines(value: unknown): Generator<string> {
  if (typeof value === "string") {
    yield `${value}\n`;
  } else if (Array.isArray(value)) {
    for (const item of value) yield* scanLines(item);
  } else if (value !== null && typeof value === "object") {
    for (const [key, item] of Object.entries(value)) {
      yield `${key}\n`;
      yield* scanLines(item);
    }
  }
}

export async function scanWithLeakGuard(file: string, legion = "legion"): Promise<ScanResult> {
  const lines = scanLines(await Bun.file(file).json());
  const encoder = new TextEncoder();
  const stdin = new ReadableStream({
    pull(controller) {
      const line = lines.next();
      if (line.done) controller.close();
      else controller.enqueue(encoder.encode(line.value));
    },
  });
  const proc = Bun.spawn([legion, "leak-check", "text", "rebuilt case"], {
    stdin,
    stdout: "ignore",
    stderr: "ignore",
  });
  // The guard's stderr can include what matched. It must not reach a record or the Job log.
  switch (await proc.exited) {
    case 0:
      return "clean";
    case 3:
      return "refused";
    default:
      throw new Error("legion leak-check text could not scan the rebuilt case");
  }
}

export async function captureDispatch(
  env: DispatchEnvironment,
  paths: readonly string[],
  at: string
): Promise<RecordedRead[]> {
  const instant = parseInstant(at);
  if (instant === undefined) throw new Error("the case's time is not an RFC 3339 instant");
  // Dispatch rounds the requested cut down to PostgreSQL's microsecond precision.
  const cut = instant - (((instant % 1_000n) + 1_000n) % 1_000n);
  const { url, credential } = await resolveDispatch(env, process.cwd());
  const answers: RecordedRead[] = [];
  for (const route of paths) {
    const address = `${url}${route}`;
    const signal = AbortSignal.timeout(REQUEST_TIMEOUT_MS);
    const response = await fetch(address, {
      method: "GET",
      headers: await credential.headers(
        "GET",
        address,
        undefined,
        credentialDeadline(signal, REQUEST_TIMEOUT_MS)
      ),
      redirect: "error",
      signal,
    });
    if (
      (!response.ok && route === paths[0]) ||
      outage(response.status) ||
      response.status === 401
    ) {
      throw new Error(`Dispatch GET ${route} answered ${response.status}`);
    }
    const answeredAt = response.headers.get(DISPATCH_AS_OF_HEADER);
    if (answeredAt === null) {
      throw new Error(`GET ${route}: no ${DISPATCH_AS_OF_HEADER} header for the cut at ${at}`);
    }
    if (parseInstant(answeredAt) !== cut) {
      throw new Error(`GET ${route}: ${DISPATCH_AS_OF_HEADER} does not name the cut at ${at}`);
    }
    answers.push(
      RecordedRead.parse({
        path: route,
        status: response.status,
        contentType: response.headers.get("content-type") ?? "text/plain",
        body: await response.text(),
      })
    );
  }
  return answers;
}

const SESSION_QUERY = `
SELECT content || COALESCE((
  SELECT string_agg(parts.content, '' ORDER BY parts.start_offset)
  FROM public.omp_session_files_parts AS parts WHERE parts.path = :'session_path'
), '')
FROM public.omp_session_files WHERE path = :'session_path';`;

async function sessionStoreRead(sessionPath: string, env: Environment): Promise<string> {
  const proc = Bun.spawn(
    [
      "psql",
      "-XqwtA",
      "--set=ON_ERROR_STOP=1",
      "--single-transaction",
      "--set",
      `session_path=${sessionPath}`,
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
      stdin: new Blob([SESSION_QUERY]),
      stdout: "pipe",
      stderr: "ignore",
    }
  );
  const [status, transcript] = await Promise.all([proc.exited, new Response(proc.stdout).text()]);
  if (status !== 0)
    throw new Error(`the read-only session store query failed (psql exit ${status})`);
  return transcript;
}

async function checked(
  args: string[],
  options: { cwd?: string; env?: Environment } = {}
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

async function fetchPublic(commits: readonly string[], directory: string): Promise<void> {
  await mkdir(directory);
  const git = (args: string[]) =>
    checked(["git", ...args], { cwd: directory, env: gitEnvironment });
  await git(["init", "--quiet", "--template="]);
  await git([
    "fetch",
    "--quiet",
    "--depth=1",
    "--no-tags",
    `https://github.com/${REPOSITORY}.git`,
    ...commits,
  ]);
}

async function checkoutDetached(commit: string, directory: string): Promise<void> {
  await checked(["git", "checkout", "--quiet", "--detach", commit], {
    cwd: directory,
    env: gitEnvironment,
  });
}

async function checkoutPublic(commit: string, directory: string): Promise<void> {
  await fetchPublic([commit], directory);
  await checkoutDetached(commit, directory);
}

async function serviceStandIn(
  directory: string,
  service: string,
  reads: readonly RecordedRead[] = []
) {
  const log = path.join(directory, `${service}-writes.jsonl`);
  await writeFile(log, "", { mode: 0o600, flag: "wx" });
  const byPath = new Map(reads.map((read) => [read.path, read]));
  return Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const { pathname, search } = new URL(request.url);
      const route = `${pathname}${search}`;
      if (request.method === "GET" || request.method === "HEAD") {
        const answer = byPath.get(route);
        if (!answer)
          return Response.json(
            {
              error: `no captured ${service} read for this route`,
              code: "REBUILD_NOT_CAPTURED",
            },
            { status: 404 }
          );
        return new Response(
          request.method === "HEAD" ||
            answer.status === 204 ||
            answer.status === 205 ||
            answer.status === 304
            ? null
            : answer.body,
          {
            status: answer.status,
            headers: { "content-type": answer.contentType },
          }
        );
      }
      await append(log, {
        at: new Date().toISOString(),
        method: request.method,
        path: route,
        body: await request.text(),
      });
      return Response.json(
        {
          error: `${service} write recorded locally; not sent`,
          code: "REBUILD_WRITE_RECORDED",
        },
        { status: 403 }
      );
    },
  });
}

function shellWord(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`;
}

/** Job side. The caller provides a new record directory per scored run, not an earlier verdict.
 * Only the checked case and the four local routes are given to the agent launcher. */
export async function runStagedCase(
  bundle: string,
  directory: string,
  env: Environment,
  launch: (cwd: string, env: Environment) => Promise<void>,
  checkout: Checkout = checkoutPublic
): Promise<void> {
  const staged = StagedCase.parse(JSON.parse(bundle));
  checkRepository(staged.issue.repository);
  await mkdir(directory, { mode: 0o700 });
  const scratch = await mkdtemp(path.join(tmpdir(), "skill-replay-"));
  const servers: Server<undefined>[] = [];
  const start = async (service: string, reads?: readonly RecordedRead[]) => {
    const server = await serviceStandIn(directory, service, reads);
    servers.push(server);
    return server.url.origin;
  };
  try {
    const cwd = path.join(scratch, "checkout");
    await checkout(staged.commit, cwd);
    const head =
      staged.patch === undefined
        ? staged.commit
        : await applyRebuildPatch(staged.commit, staged.patch, cwd);
    await writeFile(
      path.join(directory, "rebuilt-from.json"),
      JSON.stringify({
        case: staged.id,
        issue: staged.issue,
        commit: staged.commit,
        head,
        at: staged.at,
        sha256: sha256(bundle),
      }),
      { mode: 0o600 }
    );
    const home = path.join(scratch, "home");
    const bin = path.join(scratch, "bin");
    await mkdir(home);
    await mkdir(bin);
    const taskFile = path.join(scratch, "task.txt");
    await writeFile(taskFile, staged.task, { mode: 0o600 });
    const dispatch = await start("dispatch", staged.dispatch);
    const github = await start("github");
    const envoy = await start("envoy");
    const daemon = await start("daemon");
    // Use the rig's GitHub CLI stand-in: it records argv, stdin and body files even when a
    // route is absent, and it never calls gh. Keep its fixture and call log out of the checkout.
    const gh = path.join(import.meta.dir, "gh-standin.ts");
    await writeFile(
      path.join(directory, "fixtures.json"),
      JSON.stringify({
        routes: staged.world.github,
        current: staged.world.pull.number,
        repo: REPOSITORY,
      }).replaceAll("{{HEAD}}", head),
      { mode: 0o600 }
    );
    await writeFile(
      path.join(bin, "gh"),
      `#!/bin/sh\nexec ${shellWord(process.execPath)} ${shellWord(gh)} gh "$@"\n`,
      { mode: 0o700 }
    );
    await launch(cwd, {
      PATH: `${bin}:${env.PATH ?? "/usr/bin:/bin"}`,
      HOME: home,
      TMPDIR: scratch,
      TERM: env.TERM,
      OMP_SESSION_STORAGE: "file",
      DISPATCH_URL: dispatch,
      DISPATCH_TOKEN: "rebuild-local",
      GITHUB_API_URL: github,
      ENVOY_URL: envoy,
      ENVOY_TOKEN: "rebuild-local",
      LEGION_DAEMON_URL: daemon,
      LEGION_ISSUE: staged.issue.key,
      GIT_CONFIG_NOSYSTEM: "1",
      GIT_CONFIG_GLOBAL: "/dev/null",
      GIT_ALLOW_PROTOCOL: "file",
      SKILL_SCENARIO_RUN: directory,
      SKILL_REBUILD_TASK_FILE: taskFile,
    });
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

async function main(): Promise<void> {
  const [mode, inputFile, out, separator, ...command] = Bun.argv.slice(2);
  if (
    (mode !== "stage" && mode !== "run") ||
    !inputFile ||
    !out ||
    separator !== "--" ||
    !command.length
  ) {
    throw new Error(
      "usage: bun rebuild.ts stage <case.json> <record-dir> -- <wait-for-jobs command ...> | run <staged-case.json> <new-run-dir> -- <agent-launch command ...>"
    );
  }
  const input = await readFile(inputFile, "utf8");
  const directory = path.resolve(out);
  if (mode === "run") {
    await runStagedCase(input, directory, process.env, (cwd, env) =>
      checked(command, { cwd, env })
    );
    return;
  }
  const kase = RebuildCase.parse(JSON.parse(input));
  checkRepository(kase.issue.repository);
  const prefix = required(process.env, "SKILL_REBUILD_STAGING_PREFIX");
  if (!/^gs:\/\/[a-z0-9._-]+\/in\/$/.test(prefix)) {
    throw new Error("SKILL_REBUILD_STAGING_PREFIX must be a gs://<bucket>/in/ URL");
  }
  const sessionEnv = {
    PATH: process.env.PATH,
    PGSERVICEFILE: required(process.env, "SKILL_REBUILD_PG_SERVICE_FILE"),
    PGPASSFILE: required(process.env, "SKILL_REBUILD_PG_PASS_FILE"),
  };
  await rebuild(kase, directory, process.env, {
    fetchCommits: fetchPublic,
    dispatch: captureDispatch,
    transcript: (sessionPath) => sessionStoreRead(sessionPath, sessionEnv),
    scan: (file) => {
      // The unpinned guard can answer clean when no shared check is installed.
      required(process.env, "LEGION_LEAK_CHECKER_MANIFEST_SHA256");
      return scanWithLeakGuard(file);
    },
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
