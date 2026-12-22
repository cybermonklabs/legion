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

// On the real Oh My Pi: the `task` subagent of a Legion role pane makes a jj commit, and the
// commit carries the two trailers of the pane: `Omp-Session` with the session of the pane, and
// `Legion-Role` with its role. The plugin writes both lines into a jj config overlay when the
// claim registers (`exportJjSessionAttribution`, `@legion/pi-shared/jj-attribution`) and puts
// the overlay on `JJ_CONFIG`. A subagent runs in the process of its parent, so its shell gets the
// same overlay. Only the real binary can show that the shell of the subagent gets it. The case
// runs once for each of the implementer, the tester and the reviewer.
// The shell of the subagent also prints `DISPATCH_HOST`, `DISPATCH_SESSION_ID` and `LEGION_ROLE`.
// `legion git` (packages/daemon/cmd/legion/git_commit.go) reads these three to add the same two
// trailers to a `git commit`.
// The pane is a role session as a pod runs one: pi-envoy's extension and the root of this
// package (the root, so that Oh My Pi finds `agents/deep-worker.md`), the LEGION_* environment
// of the role against a stand-in daemon and listener, and real NATS. Its PATH holds the jj of
// this test process, and its LEGION_STATE_DIR is in the scratch root, so the plugin writes the
// overlay there. It has no LEGION_ISSUE_TRAILER, so the overlay has no `Dispatch:` line.
// LEGION_TEST_OMP names the binary and LEGION_TEST_NATS_URL the NATS server, as in
// legion-background-subagent-omp.test.ts. A run without both skips, except on GitHub Actions,
// where ci.yaml's test-x86_64 leg supplies both (`ompNatsGuard`).
const { skip, setup } = ompNatsGuard();

/** The roles whose subagents the case runs. */
const ROLES = ["implementer", "tester", "reviewer"] as const;
type Role = (typeof ROLES)[number];

/** The tree and the issue of the pane. The state of the daemon below puts the issue in a phase
 * that none of the three roles works. */
const TREE = "TRAILERS-1";
const ISSUE = "TRAILERS-2";

/** The registration secret the stand-in daemon answers, and the boot token the pane starts with. */
const REGISTRATION_SECRET = fixtureSecret("reg");
const BOOT_TOKEN = fixtureSecret("boot");

/**
 * The text that marks the assignment of the daemon, which the case sends as the RPC prompt. Each
 * turn of the role's own conversation carries it, and no other request that the pane sends to the
 * gateway does. So it tells a turn of the role from a turn of the subagent and from a side request.
 */
const ASSIGNMENT_MARK = "TRAILERS-ROLE-ASSIGNMENT";

/** The message of the commit that the subagent makes. */
const COMMIT_MESSAGE = "subagent commit";

/** What the subagent reports. The finished task brings it back to the role. */
const SUBAGENT_REPORT = "TRAILERS-SUBAGENT-REPORT: the commit is made.";

/** The variables that `legion git` reads, in the order that the subagent's shell prints them. */
const PRINTED = ["DISPATCH_HOST", "DISPATCH_SESSION_ID", "LEGION_ROLE"] as const;

// Each case starts a cold role pane (a pinned Oh My Pi binary spawning and registering over NATS,
// which reads 5-6 s) and then a subagent that commits, so it needs more than Bun's 5000 ms default
// in every mode: `bun run test`'s workers declare 300000 ms (`test-timeout-preload.ts`), but a run
// of this file alone takes no worker and keeps 5000 ms. Each case takes a guard of its own, as the
// cases of `legion-stall-watchdog-omp.test.ts` do: the case calls `useRowGuard` for the shared
// wait's deadline and passes the same value as `test`'s third argument for Bun's row kill, and the
// afterEach, whose cleanup kills a real Oh My Pi, passes it as its own hook timeout.
const COLD_PANE_GUARD_MS = 300_000;

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

/** Whether a Messages request is the subagent's own: only its system prompt carries the body of
 * agents/deep-worker.md, which the pane loads from this package's root. The body tells the
 * subagent's requests from the others, never their place in the order: the pane also sends side
 * requests (the task label, the run-end self-check), and those arrive among the turns. */
const isSubagentRequest = isRequestOf(
  path.resolve(import.meta.dir, "..", "agents", "deep-worker.md")
);

/** Whether a Messages request is a turn of the role's own conversation: it carries the assignment
 * of the daemon, and it is not a side turn (pi-envoy's run-end self-check, `isSelfCheck`). */
function isRoleTurn(request: Request): boolean {
  if (isSubagentRequest(request) || isSelfCheck(request)) return false;
  return JSON.stringify(request.body.messages ?? null).includes(ASSIGNMENT_MARK);
}

/** One Messages request of the subagent that the stand-in holds until the case answers it. */
interface Held {
  readonly request: Request;
  /** Answers the request with `blocks`. */
  reply(blocks: readonly Block[]): void;
}

/** Waits through the shared wait until `probe` returns a value; omp's exit ends it at once. The
 * pane is a real process with no event that the case can await, so the wait polls it. */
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

/** The role pane that the case runs, and what the case can do with it. */
interface RolePane {
  /** Each request that the stand-in served, in the order of arrival. */
  readonly requests: readonly Request[];
  /** The scratch root of the pane. The subagent makes its repository here, out of the workspace. */
  readonly root: string;
  /** The home of the pane, which its jj read and wrote. */
  readonly home: string;
  /** The jj of this test process, which the pane's PATH finds too. */
  readonly jj: string;
  /** Waits for the next Messages request of the subagent that the case has not taken. */
  next(what: string): Promise<Held>;
  /** Waits through the shared wait until `probe` returns a value, failing at the row's deadline
   * or when omp exits. */
  until<T>(what: string, probe: () => T | undefined): Promise<T>;
}

/**
 * Starts one Legion pane of `role` on the real Oh My Pi: pi-envoy's extension and the root of
 * this package, the LEGION_* environment of the role against a stand-in that is the model
 * gateway, the claim, grant and state routes of the daemon, and the Envoy listener, and the real
 * NATS server. The state of the daemon puts the issue in the merging phase, which none of the
 * three roles works. So the phase-stall follow-up (src/phase-stall.ts) sends no reminder and adds
 * no turn. The stand-in answers the turns of the role at once: the first one with the `task`
 * call, and each later one with text. It holds each Messages request of the subagent for the
 * case. It answers a side request at once with one word.
 */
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
  // The pane's PATH is the harness's fixed one and `bin`, and CI's jj is in ~/.local/bin
  // (.github/actions/install-jj). So the jj of this process goes in `bin`: the plugin finds it for
  // the base of the overlay chain (`userConfigChain`), and the subagent's shell commits with it.
  // It is the binary itself (`jjBinary`), not the first `jj` on this process's PATH.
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
    // The Envoy listener: the registration, the role claim, and each read, answered with an
    // interest. The answer to a registration gives a consumer on the session's own relay subject.
    // Without one the pane is deaf, and its claim boot fails (INFRA-771).
    return Response.json({
      session_id: typeof body.session_id === "string" ? body.session_id : "",
      machine_id: "trailers-machine",
      dir: workspace,
      topics: [],
      ...deliveryFor(url.pathname, body, "ses_trailers"),
    });
  });
  // A request that the stand-in still holds when the case ends gets an answer, so the stand-in
  // stops at once.
  cleanup.push(async () => {
    for (const request of held) request.reply([{ type: "text", text: "Case over." }]);
  });
  // The profile maps the `deep` model role, which agents/deep-worker.md asks for as `@deep`.
  await writeStandinProfile(home, base, ["  deep: standin/standin-model"]);

  const closed: { error?: unknown } = {};
  const rpc = spawnRpc(
    binary,
    {
      extensions: [
        path.resolve(import.meta.dir, "../../pi-envoy/extensions/envoy.ts"),
        // The package root, not its extension file: Oh My Pi finds the `agents/` of an extension
        // package from its root, and `deep-worker` is there.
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
        // The git identity that the daemon puts on each pane (runtime.GitIdentity), so the jj of
        // the subagent commits as a named author.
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

/** The answer to turn `turn` of the role: the first calls `task` with one `deep-worker` task, and
 * each later one is text. */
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

/**
 * The description of `@-` in `repo`, as this process's own jj reads it. `JJ_CONFIG` names an empty
 * file, so no config of the runner takes part in the read. `HOME` is the home of the pane, so jj
 * finds the config of the repository where the pane's jj put it, and writes nothing in the home of
 * the runner. It runs in `repo`, its `-R`, since jj reads the repository its working directory is
 * in before it applies `-R` (docs/testing/a-test-that-starts-jj-or-git-names-a-working-directory.md). `--ignore-working-copy` stops the read from making a
 * snapshot of its own.
 */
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

/** The state of the daemon: the issue is in the merging phase, which is the merger's. */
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

/** This file as a timing driver names its rows, from the repository's root. Each case hands
 * `observeAction` its own title, the full name the driver selects it by, and asserts on what the
 * action returned once the action's time is recorded. */
const THIS_FILE = "packages/pi-legion/extensions/legion-commit-trailers-omp.test.ts";

/** What one case's pane left, each part read where the case reads it: what the case asserts on,
 * and all it asserts on. */
interface SubagentCommit {
  /** The result of the subagent's bash call, as the subagent's next request carried it. */
  readonly result: ToolResult;
  /**
   * The description of the subagent's commit (`committedDescription`), read as soon as that result
   * came back and before anything drove the pane on, or the error the read threw: a bash call that
   * failed leaves no commit to read, and the case names that failure by the call's result first.
   */
  readonly description: { readonly text: string } | { readonly error: unknown };
  /** The body of the pane's claim registration. */
  readonly registration: Record<string, unknown>;
  /** Every tool result of the requests of the role's process other than the subagent's, read once
   * the role's turn that carries the subagent's report came. */
  readonly rootResults: readonly ToolResult[];
}

/**
 * The whole action of one case: starts the pane of `role`, answers the subagent's first request
 * with the bash call that commits, reads the call's result and the description of the commit,
 * waits for the pane's claim registration, lets the subagent end, waits for the role's turn that
 * carries its report, and reads the tool results of the role's own requests. It asserts nothing.
 */
async function observeSubagentCommit(run: OmpNatsRun, role: Role): Promise<SubagentCommit> {
  const pane = await startRolePane(run, role);
  const repo = path.join(pane.root, "subagent-repo");

  // The first turn of the role calls `task`. The first request of the subagent gets one bash
  // call. The call makes a new jj repository out of the workspace and commits one file in it.
  // Then it prints the description of the commit and the three variables of `PRINTED`.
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

  // The next request of the subagent carries the result of that call, and the description of the
  // commit is read before anything drives the pane on.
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

  // The subagent ends, and its report reaches the role.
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

      // (1) The subagent's request after its bash call carries the call's result: no error, and the
      // description of the commit. A read of the description that failed fails here, where the
      // case read it.
      expect(result.is_error).toBe(false);
      if ("error" in described) throw described.error;
      const description = described.text;
      expect(result.text).toContain(description.trimEnd());

      // (2) The commit carries the session that the pane registered and the role of the pane. The
      // session id is the one in the name of the transcript that the registration gave, which is
      // the id that the overlay writes, and it is the registration's `sessionId` too.
      const transcript = registration.ompSessionFile;
      const sessionId =
        typeof transcript === "string" ? sessionIdFromTranscript(transcript) : undefined;
      const lines = description.split("\n");
      expect(lines).toContain(`Omp-Session: ${sessionId}`);
      expect(lines).toContain(`Legion-Role: ${role}`);
      expect(registration.sessionId).toBe(sessionId);

      // (3) The shell of the subagent holds the three variables that `legion git` reads.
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

      // (4) The subagent ends, and its report reaches the role. No request of the role's process
      // other than the subagent's holds the result of the bash call.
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
