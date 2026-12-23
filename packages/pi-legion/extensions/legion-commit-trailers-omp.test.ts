import { afterEach, expect, test } from "bun:test";
import { mkdir, readFile, symlink, writeFile } from "node:fs/promises";
import * as path from "node:path";
import type { LegionState } from "@legion/contracts/legion-api";
import { sessionIdFromTranscript } from "@legion/pi-shared/jj-attribution";
import {
  type Block,
  type Cleanup,
  call,
  deliveryFor,
  isRequestOf,
  isSelfCheck,
  messageStream,
  type OmpNatsRun,
  ompNatsGuard,
  ompRoot,
  type Request,
  serveStandin,
  spawnRpc,
  type ToolResult,
  toolResultsIn,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { shellQuote } from "@legion/pi-shared/test/test-paths";
import { observeAction } from "@legion/test-fixtures/action-observation";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { jjBinary } from "@legion/test-fixtures/version-control-tools";
import { until } from "@legion/test-fixtures/wait";

const { skip, setup } = ompNatsGuard();

const ROLES = ["implementer", "tester", "reviewer"] as const;
type Role = (typeof ROLES)[number];

const TREE = "TRAILERS-1";
const ISSUE = "TRAILERS-2";

const REGISTRATION_SECRET = fixtureSecret("reg");
const BOOT_TOKEN = fixtureSecret("boot");

const ASSIGNMENT_MARK = "TRAILERS-ROLE-ASSIGNMENT";

const COMMIT_MESSAGE = "subagent commit";

const SUBAGENT_REPORT = "TRAILERS-SUBAGENT-REPORT: the commit is made.";

const PRINTED = ["DISPATCH_HOST", "DISPATCH_SESSION_ID", "LEGION_ROLE"] as const;

const COLD_PANE_GUARD_MS = 300_000;

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

const isSubagentRequest = isRequestOf(
  path.resolve(import.meta.dir, "..", "agents", "deep-worker.md")
);

function isRoleTurn(request: Request): boolean {
  if (isSubagentRequest(request) || isSelfCheck(request)) return false;
  return JSON.stringify(request.body.messages ?? null).includes(ASSIGNMENT_MARK);
}

interface Held {
  readonly request: Request;
  reply(blocks: readonly Block[]): void;
}

async function waitFor<T>(
  what: string,
  probe: () => T | undefined,
  closed: { readonly error?: unknown }
): Promise<T> {
  const answered = await until(what, () => {
    if (closed.error !== undefined) throw closed.error;
    const value = probe();
    return value === undefined ? undefined : { value };
  });
  return answered.value;
}

interface RolePane {
  readonly requests: readonly Request[];
  readonly root: string;
  readonly home: string;
  readonly jj: string;
  next(what: string): Promise<Held>;
  until<T>(what: string, probe: () => T | undefined): Promise<T>;
}

async function startRolePane(run: OmpNatsRun, role: Role): Promise<RolePane> {
  const { binary, nats } = run;
  const registered: Record<string, unknown> = JSON.parse(
    await readFile(
      path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/register.json"),
      "utf8"
    )
  );
  const { root, home, workspace, sessions } = await ompRoot(binary, "legion-trailers-", cleanup);
  const state = path.join(root, "state");
  const bin = path.join(root, "bin");
  await mkdir(bin, { recursive: true });
  await mkdir(state, { recursive: true, mode: 0o700 });
  const jj = await jjBinary(root);
  await symlink(jj, path.join(bin, "jj"));

  const held: Held[] = [];
  let sides = 0;
  let roleTurns = 0;
  let grants = 0;
  const { requests, base } = serveStandin(cleanup, async (url, body) => {
    if (url.pathname === "/anthropic/v1/messages") {
      const request: Request = { path: url.pathname, body };
      if (isSubagentRequest(request) && !isSelfCheck(request)) {
        const answer = Promise.withResolvers<string>();
        const index = held.length;
        held.push({
          request,
          reply(blocks) {
            answer.resolve(messageStream(blocks, `msg_${index}`));
          },
        });
        return new Response(await answer.promise, {
          headers: { "content-type": "text/event-stream" },
        });
      }
      if (isRoleTurn(request)) {
        roleTurns += 1;
        return new Response(messageStream(roleReply(roleTurns), `role_${roleTurns}`), {
          headers: { "content-type": "text/event-stream" },
        });
      }
      sides += 1;
      return new Response(messageStream([{ type: "text", text: "PROCEEDING" }], `side_${sides}`), {
        headers: { "content-type": "text/event-stream" },
      });
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    if (url.pathname === "/legion/v1/claims/register") {
      return Response.json({
        ...registered,
        claimToken: `legion-trailers-${ISSUE.toLowerCase()}-${role}`,
        tree: TREE,
        issue: ISSUE,
        role,
        generation: 1,
        secret: REGISTRATION_SECRET,
      });
    }
    if (url.pathname === "/legion/v1/claims/ready") return new Response(null, { status: 204 });
    if (url.pathname === "/legion/v1/grants") {
      grants += 1;
      return Response.json({
        grantId: `trailers-grant-${grants}`,
        expiresAt: "2099-01-01T00:00:00Z",
      });
    }
    if (url.pathname === "/legion/v1/state") return Response.json(MERGING);
    if (url.pathname.startsWith("/legion/")) {
      return Response.json({ error: `no stand-in route ${url.pathname}` }, { status: 404 });
    }
    return Response.json({
      session_id: typeof body.session_id === "string" ? body.session_id : "",
      machine_id: "trailers-machine",
      dir: workspace,
      topics: [],
      ...deliveryFor(url.pathname, body, "ses_trailers"),
    });
  });
  cleanup.push(async () => {
    for (const request of held) request.reply([{ type: "text", text: "Case over." }]);
  });
  await writeStandinProfile(home, base, ["  deep: standin/standin-model"]);

  const closed: { error?: unknown } = {};
  const rpc = spawnRpc(
    binary,
    {
      extensions: [
        path.resolve(import.meta.dir, "../../pi-envoy/extensions/envoy.ts"),
        path.resolve(import.meta.dir, ".."),
      ],
      home,
      workspace,
      sessions,
      bin,
      env: {
        ENVOY_URL: base,
        ENVOY_NATS_URL: nats,
        LEGION_DAEMON_URL: base,
        LEGION_ROLE: role,
        LEGION_TREE: TREE,
        LEGION_ISSUE: ISSUE,
        LEGION_GENERATION: "1",
        LEGION_PROJECT: "trailers",
        LEGION_BOOT_TOKEN: BOOT_TOKEN,
        LEGION_STATE_DIR: state,
        LEGION_WORKSPACE: workspace,
        JJ_USER: "Legion Test",
        JJ_EMAIL: "legion-test@example.invalid",
      },
      onFrame: () => undefined,
    },
    cleanup
  );
  rpc.closed.catch((error: unknown) => {
    closed.error = error;
  });
  rpc.send({ type: "prompt", message: `Work ${ISSUE} as the ${role}. ${ASSIGNMENT_MARK}.` });

  let taken = 0;
  return {
    requests,
    root,
    home,
    jj,
    async next(what) {
      const request = await waitFor(what, () => held[taken], closed);
      taken += 1;
      return request;
    },
    until: (what, probe) => waitFor(what, probe, closed),
  };
}

function roleReply(turn: number): readonly Block[] {
  if (turn > 1) return [{ type: "text", text: "Noted." }];
  return [
    call("task", {
      context: `The commit check of ${ISSUE}.`,
      tasks: [
        {
          name: "DeepWorker",
          agent: "deep-worker",
          task: "Make one jj commit in a new repository and report what the shell printed.",
          solutionSpace: "one command: the command is given",
        },
      ],
    }),
  ];
}

async function committedDescription(pane: RolePane, repo: string): Promise<string> {
  const emptyConfig = path.join(pane.root, "empty-jj-config.toml");
  await writeFile(emptyConfig, "");
  const child = Bun.spawn(
    [
      pane.jj,
      "--ignore-working-copy",
      "--no-pager",
      "--color=never",
      "-R",
      repo,
      "log",
      "-r",
      "@-",
      "--no-graph",
      "-T",
      "description",
    ],
    {
      cwd: repo,
      env: {
        ...bunCacheOff,
        PATH: process.env.PATH ?? "",
        HOME: pane.home,
        JJ_CONFIG: emptyConfig,
      },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  if (code !== 0) throw new Error(`jj log in ${repo} exited ${code}:\n${stderr}`);
  return stdout;
}

const MERGING = {
  daemon: {
    project: "TRAILERS",
    schemaVersion: 1,
    boots: 1,
    firstBootAt: "2026-10-30T14:03:27Z",
    startedAt: "2026-10-31T09:15:02Z",
  },
  admission: { cap: 1, active: [TREE], waiting: [], trees: [TREE], blocked: [] },
  issues: {
    [ISSUE]: {
      key: ISSUE,
      generation: 1,
      phase: "merging",
      status: "in_progress",
      repo: "acme/widgets",
      defaultBranch: "main",
      workers: {},
    },
  },
  pendingStatusWrites: [],
  heldOutboxRows: [],
  strandedClaims: [],
  wakesWaiting: [],
  capabilities: [],
  repositories: {
    live: [{ repo: "acme/widgets", apps: { implement: true, review: true } }],
    withoutWebhookApp: [],
    caches: [],
  },
  settings: { review_round_cap: 3, worker_boot_timeout_seconds: 120 },
  consumers: [],
} satisfies LegionState;

const THIS_FILE = "packages/pi-legion/extensions/legion-commit-trailers-omp.test.ts";

interface SubagentCommit {
  readonly result: ToolResult;
  readonly description: { readonly text: string } | { readonly error: unknown };
  readonly registration: Record<string, unknown>;
  readonly rootResults: readonly ToolResult[];
}

async function observeSubagentCommit(run: OmpNatsRun, role: Role): Promise<SubagentCommit> {
  const pane = await startRolePane(run, role);
  const repo = path.join(pane.root, "subagent-repo");

  const first = await pane.next("the subagent's first model request");
  const command = [
    `jj git init ${shellQuote(repo)}`,
    `cd ${shellQuote(repo)}`,
    "printf 'probe\\n' > probe.txt",
    `jj commit -m '${COMMIT_MESSAGE}'`,
    "jj --no-pager --color=never log -r @- --no-graph -T description",
    ...PRINTED.map((name) => `printf '${name}=%s\\n' "$${name}"`),
  ].join(" && ");
  first.reply([call("bash", { command })]);

  const after = await pane.next("the subagent's request after its bash call");
  const result = toolResultsIn(after.request).at(-1);
  if (result === undefined) throw new Error("the subagent's request carried no tool result");
  const description = await committedDescription(pane, repo).then(
    (text) => ({ text }),
    (error: unknown) => ({ error })
  );
  const registration = await pane.until(
    "the pane's claim registration",
    () => pane.requests.find((request) => request.path === "/legion/v1/claims/register")?.body
  );

  after.reply([{ type: "text", text: SUBAGENT_REPORT }]);
  await pane.until("the role's turn that carries the subagent's report", () =>
    pane.requests.find(
      (request) =>
        isRoleTurn(request) &&
        JSON.stringify(request.body.messages ?? null).includes(SUBAGENT_REPORT)
    )
  );
  const rootResults = pane.requests
    .filter((request) => request.path === "/anthropic/v1/messages")
    .filter((request) => !isSubagentRequest(request))
    .flatMap(toolResultsIn);
  return { result, description, registration, rootResults };
}

for (const role of ROLES) {
  test.skipIf(skip)(
    `${role === "implementer" ? "an" : "a"} ${role}'s task subagent commits with the ${role}'s session and Legion-Role: ${role}`,
    async () => {
      useRowGuard(COLD_PANE_GUARD_MS);
      const run = setup();
      const {
        result,
        description: described,
        registration,
        rootResults,
      } = await observeAction(
        {
          file: THIS_FILE,
          name: `${role === "implementer" ? "an" : "a"} ${role}'s task subagent commits with the ${role}'s session and Legion-Role: ${role}`,
        },
        () => observeSubagentCommit(run, role)
      );

      expect(result.is_error).toBe(false);
      if ("error" in described) throw described.error;
      const description = described.text;
      expect(result.text).toContain(description.trimEnd());

      const transcript = registration.ompSessionFile;
      const sessionId =
        typeof transcript === "string" ? sessionIdFromTranscript(transcript) : undefined;
      const lines = description.split("\n");
      expect(lines).toContain(`Omp-Session: ${sessionId}`);
      expect(lines).toContain(`Legion-Role: ${role}`);
      expect(registration.sessionId).toBe(sessionId);

      const printed = Object.fromEntries(
        PRINTED.map((name) => [
          name,
          new RegExp(`^${name}=([^\\r\\n]*)`, "m").exec(result.text)?.[1],
        ])
      );
      expect(printed).toEqual({
        DISPATCH_HOST: "omp",
        DISPATCH_SESSION_ID: sessionId,
        LEGION_ROLE: role,
      });

      expect(
        rootResults.filter(
          (rootResult) =>
            rootResult.tool_use_id === result.tool_use_id ||
            rootResult.text.includes(description.trimEnd())
        )
      ).toEqual([]);
    },
    COLD_PANE_GUARD_MS
  );
}
