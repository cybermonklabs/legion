import { mkdirSync, renameSync, writeFileSync } from "node:fs";
import { mkdtemp, rm, utimes } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { isDeepStrictEqual } from "node:util";
import type {
  GitHubReviewDelivery,
  WorkItem,
} from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry, type ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import type { WakeResult } from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";
import { githubArchitectureFixture } from "./github-wire-architecture.fixture.ts";
import { type GitHubWireFault, withGitHubFixtureDate } from "./github-wire-fixture.ts";
import type { FixtureClock } from "./github-wire-wake-clock.fixture.ts";
import type { RelayedGitHubRequest } from "./github-wire-wake-fetch.fixture.ts";
import {
  fixtureBrokerSelf,
  type RelayedDispatchRequest,
} from "./github-wire-wake-process.fixture.ts";

const scriptRoot = join(import.meta.dir, "../../../skills/owner-proxy/scripts");
const githubUser = "https://api.github.com/user";
const githubBearer = "wire-github-fixture";
const reportIssue = "dispatch://FIXTURE-9";

type Command = "wake" | "judge";
type Outcome = "pending" | "responded" | "cancelled" | "unexpected";

export interface GithubWireResponse {
  status?: number;
  json?: unknown;
  body?: string | Uint8Array;
  headers?: Record<string, string>;
  pauseMs?: number;
  fault?: GitHubWireFault;
}

export interface GithubWireRoute {
  method: string;
  url: string;
  responses: readonly GithubWireResponse[];
}

export interface GithubWireTrace extends RelayedGitHubRequest {
  sequence: number;
  command: Command;
  status?: number;
  fault?: GitHubWireFault;
  outcome: Outcome;
}

export interface GithubWireReceipt {
  run: number;
  command: Command;
  key: string;
  id: string;
  body: string;
  status: "created" | "replayed";
}

interface NoticeAttempt {
  run: number;
  command: Command;
  judgePid?: number;
  key?: string;
  body: string;
}

interface HeldNotice {
  entered: Promise<NoticeAttempt>;
  discard(): void;
}

export interface GithubWireWakeOptions {
  routes: readonly GithubWireRoute[];
  now?: string | number;
  owner?: ProxyConfig["owner"];
  github?: Partial<ProxyConfig["github"]>;
  kinds?: Partial<ProxyConfig["kinds"]>;
  projects?: ProxyConfig["projects"];
  projectRepositories?: Readonly<Record<string, string>>;
  reportTo?: string | null;
  dispatchReads?: Readonly<Record<string, unknown>>;
  modelResponses?: readonly unknown[];
  inProcessGitHubRead?: boolean;
  inProcessGitHubBroker?: boolean;
  dispatchRelaySocket?: string;
  executableDirectory?: string;
  parallelJudges?: boolean;
}

interface CliResult<T> {
  run: number;
  data: T | { error: string };
  exitCode: number;
  signal: string | null;
  stdout: string;
  stderr: string;
  trace: GithubWireTrace[];
}

interface JudgeLaunch {
  session: string;
  pid: number;
}

interface ActiveInvocation {
  command: Command;
  pid: number;
  clock: FixtureClock;
  clockPath: string;
  kill(): void;
}

export interface GithubWireWakeDriver {
  directory: string;
  ledgerPath: string;
  wake(
    args?: readonly string[],
    input?: GitHubReviewDelivery
  ): Promise<CliResult<WakeResult> & { work: WorkItem[]; wakePath: "named" | "periodic" }>;
  judge(work: WorkItem): Promise<CliResult<JudgeLaunch> & { terminal?: ProxyEntry }>;
  holdNextNotice(): HeldNotice;
  killJudge(pid: number): void;
  setRoute(route: GithubWireRoute): void;
  waitForRequest(
    method: string,
    url: string,
    afterSequence?: number
  ): { promise: Promise<GithubWireTrace>; cancel(): void };
  advance(ms: number, run: number): void;
  advanceWall(ms: number): void;
  trace(): GithubWireTrace[];
  receipts(): GithubWireReceipt[];
  ledger(): Promise<ProxyEntry[]>;
  close(): Promise<void>;
}

const broker = `#!/bin/sh
if [ "$1" = self ]; then
  printf '%s\n' '${fixtureBrokerSelf}'
  exit 0
fi
assignment="$1"
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done
[ "$1" = -- ] || exit 90
shift
case "$assignment" in
  WIRE_GITHUB=OWNER_PROXY_GITHUB_READ_TOKEN)
    [ "$#" -eq 5 ] && [ "$1" = "$GITHUB_WIRE_WAKE_BUN" ] && [ "$2" = "$GITHUB_WIRE_WAKE_TRANSPORT" ] || exit 91
    OWNER_PROXY_GITHUB_READ_TOKEN=wire-github-fixture exec "$1" --preload "$GITHUB_WIRE_WAKE_FETCH" "$2" "$3" "$4" "$5"
    ;;
  WIRE_DISPATCH=DISPATCH_TOKEN)
    [ "$1" = dispatch ] || exit 92
    exec "$@"
    ;;
  *) printf 'Unexpected fixture broker assignment %s\n' "$assignment" >&2; exit 93 ;;
esac
`;

const flock = `#!/bin/sh
if [ "$1" = -n ] && [ "$2" = -F ] && [ "$4" = "$GITHUB_WIRE_WAKE_BUN" ] && [ "$5" = "$GITHUB_WIRE_WAKE_JUDGE_WORKER" ]; then
  if [ -n "$GITHUB_WIRE_WAKE_BROKER_PRELOAD" ]; then
    exec /usr/bin/flock "$1" "$2" "$3" "$4" --preload "$GITHUB_WIRE_WAKE_CLOCK_PRELOAD" --preload "$GITHUB_WIRE_WAKE_BROKER_PRELOAD" "$5" "$6"
  fi
  exec /usr/bin/flock "$1" "$2" "$3" "$4" --preload "$GITHUB_WIRE_WAKE_CLOCK_PRELOAD" "$5" "$6"
fi
exec /usr/bin/flock "$@"
`;

function writeFixtureExecutables(directory: string) {
  for (const [name, contents] of Object.entries({
    "agent-secrets": broker,
    flock,
    dispatch: `#!/bin/sh\nexec "$GITHUB_WIRE_WAKE_BUN" "$GITHUB_WIRE_WAKE_PROCESS" dispatch "$@"\n`,
    omp: `#!/bin/sh
set -- "$GITHUB_WIRE_WAKE_MODEL" "$@"
if [ -n "$GITHUB_WIRE_WAKE_BROKER_PRELOAD" ]; then
  set -- --preload "$GITHUB_WIRE_WAKE_BROKER_PRELOAD" "$@"
fi
exec "$GITHUB_WIRE_WAKE_BUN" --preload "$GITHUB_WIRE_WAKE_CLOCK_PRELOAD" "$@"
`,
    envoy: `#!/bin/sh\ncase "$1" in role) exit 1 ;; send|notify|broadcast) cat >/dev/null ;; *) exit 77 ;; esac\n`,
  })) {
    writeFileSync(join(directory, name), contents, { mode: 0o700 });
  }
}

export async function createGithubWireExecutables() {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-wire-bin-"));
  const close = () => rm(directory, { recursive: true, force: true });
  try {
    writeFixtureExecutables(directory);
    return { directory, close };
  } catch (error) {
    await close();
    throw error;
  }
}

const requestKey = (method: string, url: string) => `${method} ${url}`;

function processExited(pid: number) {
  try {
    process.kill(pid, 0);
    return false;
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ESRCH") return true;
    throw error;
  }
}

export async function createGithubWireWakeDriver(
  options: GithubWireWakeOptions
): Promise<GithubWireWakeDriver> {
  const wallOrigin = Date.now();
  const clock: FixtureClock = {
    wall: typeof options.now === "string" ? Date.parse(options.now) : (options.now ?? wallOrigin),
    wallOrigin,
    elapsed: 0,
  };
  if (!Number.isSafeInteger(clock.wall)) throw new Error("Invalid fixture wall clock");
  const owner = options.owner ?? { github: "example-owner", email: "owner@example.test" };
  const issue = options.reportTo === undefined ? reportIssue : options.reportTo;
  if (issue !== null && !/^dispatch:\/\/FIXTURE-\d+$/.test(issue)) {
    throw new Error("Fixture reports must address a synthetic Dispatch issue");
  }
  const scripts = new Map<string, { responses: readonly GithubWireResponse[]; index: number }>();
  function setRoute({ method, url, responses }: GithubWireRoute) {
    if (!responses.length || new URL(url).href !== url) {
      throw new Error(`Missing an exact absolute URL or a response for ${method} ${url}`);
    }
    scripts.set(requestKey(method, url), { responses, index: 0 });
  }
  setRoute({ method: "GET", url: githubUser, responses: [{ json: { login: owner.github } }] });
  for (const route of options.routes) setRoute(route);

  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-wire-wake-"));
  const ledgerPath = join(directory, "ledger.md");
  const state = join(directory, "state");
  const bin = join(directory, "bin");
  const configPath = join(directory, "proxy.yaml");
  const session = crypto.randomUUID();
  const configGitHub = { orgs: ["example"], ...options.github };
  const ledger = openLedger(ledgerPath);
  const observations: GithubWireTrace[] = [];
  const notices: GithubWireReceipt[] = [];
  const savedNotices = new Map<string, { id: string; body: string }>();
  const legacyComments: { id: string; body: string }[] = [];
  const waitingReads = new Map<number, { run: number; at: number; finish(): void }>();
  const requestListeners = new Set<(entry: GithubWireTrace) => void>();
  const problems: { run: number; message: string }[] = [];
  const reportPath = issue && `/api/v1/issues/${issue.slice("dispatch://".length)}/comments`;
  const active = new Map<number, ActiveInvocation>();
  let holdNotice: ((attempt: NoticeAttempt) => Promise<void>) | undefined;
  let closed = false;
  let sequence = 0;
  let run = 0;

  function unexpected(run: number, message: string): Response {
    problems.push({ run, message });
    return Response.json({ error: message }, { status: 418 });
  }

  async function githubReply(request: Request) {
    const message: RelayedGitHubRequest = await request.json();
    const invocation = active.get(message.run);
    if (!invocation) return unexpected(message.run, "GitHub request has no active CLI invocation");
    const entry: GithubWireTrace = {
      ...message,
      command: invocation.command,
      sequence: ++sequence,
      outcome: "pending",
    };
    observations.push(entry);
    const authorization = entry.requestHeaders.authorization;
    const expectedAuth =
      new URL(entry.url).origin === "https://api.github.com" ? `Bearer ${githubBearer}` : undefined;
    const script = scripts.get(requestKey(entry.method, entry.url));
    if (!script || authorization !== expectedAuth) {
      entry.outcome = "unexpected";
      return unexpected(
        entry.run,
        !script
          ? `Unscripted GitHub request ${entry.method} ${entry.url}`
          : `Unexpected authorization on ${entry.method} ${entry.url}`
      );
    }
    const response = script.responses[Math.min(script.index, script.responses.length - 1)];
    script.index += 1;
    entry.fault = response.fault;
    for (const listener of requestListeners) listener(entry);
    if (response.pauseMs !== undefined) {
      const { promise, resolve } = Promise.withResolvers<void>();
      const abort = () => resolve();
      waitingReads.set(entry.sequence, {
        run: message.run,
        at: invocation.clock.elapsed + response.pauseMs,
        finish: resolve,
      });
      request.signal.addEventListener("abort", abort, { once: true });
      try {
        if (!request.signal.aborted) await promise;
      } finally {
        request.signal.removeEventListener("abort", abort);
        waitingReads.delete(entry.sequence);
      }
      if (request.signal.aborted || entry.outcome !== "pending" || closed) {
        entry.outcome = "cancelled";
        return new Response(null, { status: 499 });
      }
    }
    const { status = 200, headers } = response;
    const reply =
      "json" in response
        ? Response.json(response.json, { status, headers })
        : new Response(
            response.body instanceof Uint8Array ? Buffer.from(response.body) : response.body,
            { status, headers }
          );
    withGitHubFixtureDate(reply);
    entry.outcome = "responded";
    entry.status = reply.status;
    return reply;
  }

  async function dispatchReply(request: Request) {
    const call: RelayedDispatchRequest = await request.json();
    const invocation = active.get(call.run);
    if (!invocation) {
      return unexpected(
        active.keys().next().value ?? call.run,
        "Dispatch request has no active CLI invocation"
      );
    }
    const { command } = invocation;
    if (call.method === "GET") {
      const url = new URL(call.path, "http://127.0.0.1");
      if (Object.hasOwn(options.dispatchReads ?? {}, call.path)) {
        return Response.json(options.dispatchReads?.[call.path]);
      }
      if (call.path === "/api/v1/projects") {
        return Response.json(
          Object.entries(options.projectRepositories ?? {}).map(([key, default_repo]) => ({
            key,
            default_repo,
          }))
        );
      }
      if (call.path === "/auth/whoami") {
        return Response.json({ kind: "user", login: owner.email, event_head: "0" });
      }
      if (url.pathname === "/api/v1/events/log") return Response.json([]);
      if (url.pathname === "/api/v1/search") return Response.json({ results: [] });
      if (call.path === reportPath) {
        const keyed = [...savedNotices.values()];
        return Response.json([...legacyComments, ...keyed]);
      }
    }
    if (call.method === "POST" && call.path === reportPath) {
      const payload = call.body as
        | { body?: unknown; actor?: { kind?: string; id?: string } }
        | undefined;
      const legacy = call.command === "comment" && typeof call.body === "string";
      const body = legacy ? call.body : payload?.body;
      const keyed =
        call.keyed &&
        call.key &&
        payload?.actor?.kind === "session" &&
        payload.actor.id === session;
      if (typeof body !== "string" || (!legacy && !keyed)) {
        return unexpected(call.run, "Dispatch report POST lacked its body, key or fixture actor");
      }
      if (holdNotice) {
        if (!keyed) return unexpected(call.run, "The held Dispatch report must carry a valid key");
        const hold = holdNotice;
        holdNotice = undefined;
        const judgePid = command === "judge" ? invocation.pid : undefined;
        await hold({ run: call.run, command, judgePid, key: call.key, body });
        return Response.json(
          { error: "Fixture discarded the unacknowledged notice" },
          { status: 503 }
        );
      }
      if (legacy) {
        const comment = { id: `legacy-${legacyComments.length + 1}`, body };
        legacyComments.push(comment);
        return Response.json(comment, { status: 201 });
      }
      if (call.key) {
        const previous = savedNotices.get(call.key);
        if (previous && previous.body !== body) {
          return unexpected(call.run, "A keyed Dispatch notice changed its body on replay");
        }
        const saved = previous ?? { id: crypto.randomUUID(), body };
        savedNotices.set(call.key, saved);
        const status = previous ? "replayed" : "created";
        notices.push({
          run: call.run,
          command,
          key: call.key,
          id: saved.id,
          body: saved.body,
          status,
        });
        return Response.json({ status, receipt: { id: saved.id, body: saved.body } });
      }
    }
    return unexpected(call.run, `Unscripted Dispatch fixture request ${call.method} ${call.path}`);
  }

  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    idleTimeout: 30,
    fetch(request) {
      const { pathname } = new URL(request.url);
      if (request.method === "POST") {
        if (pathname === "/github") return githubReply(request);
        if (pathname === "/dispatch") return dispatchReply(request);
      }
      return new Response(null, { status: 404 });
    },
  });

  function saveClock(path: string, value: FixtureClock) {
    const next = `${path}.next`;
    writeFileSync(next, JSON.stringify(value), { mode: 0o600 });
    renameSync(next, path);
  }

  function advanceClock(value: FixtureClock, ms: number, field: "elapsed" | "wall") {
    if (!Number.isSafeInteger(ms) || ms < 0 || !Number.isSafeInteger(value[field] + ms)) {
      throw new Error("Advance the fixture clock by a nonnegative integer in milliseconds");
    }
    value[field] += ms;
  }

  let env: Record<string, string>;
  try {
    for (const path of [bin, state, join(directory, "tmp")]) mkdirSync(path, { mode: 0o700 });
    const localGit = join(directory, ".git");
    mkdirSync(join(localGit, "objects"), { recursive: true, mode: 0o700 });
    mkdirSync(join(localGit, "refs"), { mode: 0o700 });
    writeFileSync(join(localGit, "HEAD"), "ref: refs/heads/main\n", { mode: 0o600 });
    writeFileSync(
      join(localGit, "config"),
      '[remote "origin"]\n\turl = https://example.invalid/owner-proxy-fixture.git\n',
      { mode: 0o600 }
    );
    const processFixture = join(import.meta.dir, "github-wire-wake-process.fixture.ts");
    const architecture = githubArchitectureFixture(options.routes);
    const architecturePath = join(directory, "github-architecture.json");
    if (options.inProcessGitHubBroker) {
      writeFileSync(architecturePath, JSON.stringify(architecture.replies), { mode: 0o600 });
    }
    const executables = options.executableDirectory ?? bin;
    if (!options.executableDirectory) writeFixtureExecutables(executables);
    writeFileSync(join(bin, "gh"), architecture.executable, { mode: 0o700 });
    writeFileSync(
      configPath,
      JSON.stringify({
        owner,
        model: "fixture",
        ledger: ledgerPath,
        github: configGitHub,
        report_to: issue ?? `file:${join(directory, "reports.jsonl")}`,
        kinds: {
          approvals: "off",
          questions: "off",
          code_owner_reviews: "shadow",
          deployments: "off",
          ...options.kinds,
        },
        projects: options.projects,
        credentials: {
          github: Object.fromEntries(
            configGitHub.orgs.map((org) => [org, { read: "WIRE_GITHUB" }])
          ),
          dispatch: { read: "WIRE_DISPATCH" },
        },
        sample: 0,
      }),
      { mode: 0o600 }
    );
    const started = new Date(clock.wall - 1_000);
    await utimes(configPath, started, started);
    await ledger.append(
      newEntry({
        type: "start",
        kind: "proxy",
        state: "running",
        session,
        actor: session,
        at: started.toISOString(),
        event_cursor: 0,
        grants: [],
      })
    );
    env = {
      ...attestDispatchFixture(directory, server.url.origin),
      HOME: directory,
      PATH: [bin, options.executableDirectory, "/usr/bin", "/bin"].filter(Boolean).join(":"),
      TMPDIR: join(directory, "tmp"),
      XDG_STATE_HOME: state,
      XDG_CONFIG_HOME: join(directory, "config"),
      XDG_CACHE_HOME: join(directory, "cache"),
      OMP_SESSION_ID: session,
      OWNER_PROXY_OMP: join(executables, "omp"),
      GITHUB_WIRE_WAKE_ORIGIN: server.url.origin,
      GITHUB_WIRE_WAKE_BEARER: githubBearer,
      ...(options.inProcessGitHubRead && { GITHUB_WIRE_WAKE_FIXED_CLOCK: "1" }),
      ...(options.inProcessGitHubRead &&
        process.env.LEGION_CASE_CAP_TARGET === "//scripts/owner-proxy:bun_test_github_wire" && {
          GITHUB_WIRE_WAKE_INLINE_DISPATCH: "1",
        }),
      GITHUB_WIRE_WAKE_BUN: process.execPath,
      GITHUB_WIRE_WAKE_SCRIPT_ROOT: scriptRoot,
      GITHUB_WIRE_WAKE_TRANSPORT: join(scriptRoot, "kinds/github/transport.ts"),
      GITHUB_WIRE_WAKE_JUDGE_WORKER: join(scriptRoot, "lib/judge-run.ts"),
      GITHUB_WIRE_WAKE_FETCH: join(import.meta.dir, "github-wire-wake-fetch.fixture.ts"),
      GITHUB_WIRE_WAKE_CLOCK_PRELOAD: join(import.meta.dir, "github-wire-wake-clock.fixture.ts"),
      ...(options.inProcessGitHubBroker && {
        GITHUB_WIRE_WAKE_ARCHITECTURE: architecturePath,
        GITHUB_WIRE_WAKE_BROKER_PRELOAD: join(
          import.meta.dir,
          "github-wire-wake-broker.fixture.ts"
        ),
      }),
      ...(options.dispatchRelaySocket && {
        GITHUB_WIRE_WAKE_DISPATCH_SOCKET: options.dispatchRelaySocket,
      }),
      GITHUB_WIRE_WAKE_PROCESS: processFixture,
      GITHUB_WIRE_WAKE_MODEL: join(import.meta.dir, "github-wire-wake-model.fixture.ts"),
      GITHUB_WIRE_WAKE_MODEL_RESPONSES: JSON.stringify(options.modelResponses ?? []),
    };
  } catch (error) {
    server.stop(true);
    throw error;
  }

  async function cli<T>(
    command: Command,
    args: readonly string[],
    input?: unknown
  ): Promise<CliResult<T>> {
    const parallelJudge =
      options.parallelJudges &&
      command === "judge" &&
      [...active.values()].every((invocation) => invocation.command === "judge");
    if (closed || (active.size > 0 && !parallelJudge)) {
      throw new Error("The wire driver only overlaps independent judge invocations");
    }
    const current = ++run;
    try {
      advanceClock(clock, 1, "wall");
      const invocationClock = { ...clock };
      const clockPath = join(directory, `clock-${current}.json`);
      saveClock(clockPath, invocationClock);
      const child = Bun.spawn(
        [
          process.execPath,
          "--preload",
          env.GITHUB_WIRE_WAKE_CLOCK_PRELOAD,
          ...(env.GITHUB_WIRE_WAKE_BROKER_PRELOAD
            ? ["--preload", env.GITHUB_WIRE_WAKE_BROKER_PRELOAD]
            : []),
          command === "wake" && options.inProcessGitHubRead
            ? join(import.meta.dir, "github-wire-smoke-wake.fixture.ts")
            : join(scriptRoot, "owner-proxy.ts"),
          command,
          "--config",
          configPath,
          ...args,
        ],
        {
          cwd: directory,
          env: {
            ...env,
            GITHUB_WIRE_WAKE_RUN: String(current),
            GITHUB_WIRE_WAKE_CLOCK: clockPath,
          },
          stdin: input === undefined ? "ignore" : new Blob([JSON.stringify(input)]),
          stdout: "pipe",
          stderr: "pipe",
        }
      );
      active.set(current, {
        command,
        pid: child.pid,
        clock: invocationClock,
        clockPath,
        kill: () => child.kill("SIGKILL"),
      });
      const [exitCode, stdout, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      for (const entry of observations) {
        if (
          !options.inProcessGitHubBroker &&
          entry.run === current &&
          entry.outcome === "pending" &&
          processExited(entry.pid)
        ) {
          entry.outcome = "cancelled";
          waitingReads.get(entry.sequence)?.finish();
        }
      }
      const failed = problems.filter((problem) => problem.run === current);
      if (failed.length) throw new Error(failed.map(({ message }) => message).join("\n"));
      return {
        run: current,
        exitCode,
        signal: child.signalCode,
        stdout,
        stderr,
        data:
          child.signalCode && !stdout
            ? { error: `The ${command} CLI exited on ${child.signalCode}` }
            : JSON.parse(stdout),
        trace: observations.filter((entry) => entry.run === current).map((entry) => ({ ...entry })),
      };
    } finally {
      active.delete(current);
    }
  }

  return {
    directory,
    ledgerPath,
    async wake(args = [], input) {
      const result = await cli<WakeResult>("wake", args, input);
      return {
        ...result,
        work: "work" in result.data ? result.data.work : [],
        wakePath: args.includes("--github-event-json") ? "named" : "periodic",
      };
    },
    async judge(work) {
      const result = await cli<JudgeLaunch>("judge", ["--work-json", "-"], work);
      if (result.exitCode !== 0) return result;
      if (
        !("session" in result.data) ||
        !result.data.session ||
        !Number.isInteger(result.data.pid)
      ) {
        throw new Error(
          `The judge CLI did not identify its worker: ${result.stdout} ${result.stderr}`
        );
      }
      const { session } = result.data;
      const terminal = (await ledger.readDays()).findLast(
        (row) =>
          row.judge_session === session &&
          row.kind === work.kind &&
          row.item === work.item &&
          row.project === work.project &&
          isDeepStrictEqual(row.revision, work.revision) &&
          typeof row.finished === "string" &&
          (row.type === "verdict" || row.type === "retry" || row.type === "cancelled")
      );
      if (!terminal) {
        throw new Error(
          `Judge ${session} produced no terminal ledger row for ${work.item}: ${result.stderr}`
        );
      }
      return { ...result, terminal };
    },
    holdNextNotice() {
      if (holdNotice) throw new Error("A fixture notice is already scheduled to pause");
      const { promise: entered, resolve, reject } = Promise.withResolvers<NoticeAttempt>();
      const { promise: discarded, resolve: discard } = Promise.withResolvers<void>();
      const intercept = (attempt: NoticeAttempt) => {
        clearTimeout(timeout);
        resolve(attempt);
        return discarded;
      };
      const timeout = setTimeout(() => {
        if (holdNotice === intercept) holdNotice = undefined;
        reject(new Error("The CLI did not attempt the held owner notice"));
      }, 60_000);
      holdNotice = intercept;
      return {
        entered,
        discard() {
          clearTimeout(timeout);
          if (holdNotice === intercept) holdNotice = undefined;
          discard();
        },
      };
    },
    killJudge(pid) {
      const judge = [...active.values()].find(
        (value) => value.command === "judge" && value.pid === pid
      );
      if (!judge) {
        throw new Error("Only the active fixture judge CLI may be killed");
      }
      judge.kill();
    },
    setRoute,
    waitForRequest(method, url, afterSequence = 0) {
      const matches = (entry: GithubWireTrace) =>
        entry.sequence > afterSequence && entry.method === method && entry.url === url;
      const prior = observations.find(matches);
      if (prior) return { promise: Promise.resolve({ ...prior }), cancel() {} };
      const { promise, resolve, reject } = Promise.withResolvers<GithubWireTrace>();
      const timeout = setTimeout(() => {
        requestListeners.delete(onRequest);
        reject(new Error(`The CLI did not send ${method} ${url} after request ${afterSequence}`));
      }, 60_000);
      const onRequest = (entry: GithubWireTrace) => {
        if (!matches(entry)) return;
        cancel();
        resolve({ ...entry });
      };
      const cancel = () => {
        requestListeners.delete(onRequest);
        clearTimeout(timeout);
      };
      requestListeners.add(onRequest);
      return { promise, cancel };
    },
    advance(ms, run) {
      const invocation = active.get(run);
      if (!invocation) throw new Error("Advance the elapsed clock of an active CLI invocation");
      advanceClock(invocation.clock, ms, "elapsed");
      advanceClock(clock, ms, "elapsed");
      saveClock(invocation.clockPath, invocation.clock);
      for (const pending of waitingReads.values()) {
        if (pending.run === run && pending.at <= invocation.clock.elapsed) pending.finish();
      }
    },
    advanceWall(ms) {
      if (active.size) throw new Error("Advance the fixture wall clock between CLI invocations");
      advanceClock(clock, ms, "wall");
    },
    trace: () => observations.map((entry) => ({ ...entry })),
    receipts: () => notices.map((notice) => ({ ...notice })),
    ledger: () => ledger.readDays(),
    async close() {
      if (active.size) throw new Error("Wait for the fixture CLIs before closing the driver");
      closed = true;
      for (const pending of waitingReads.values()) pending.finish();
      server.stop(true);
      await rm(directory, { recursive: true, force: true });
    },
  };
}
