import { randomUUID } from "node:crypto";
import { mkdir, readdir, readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { daemonContract } from "@legion/contracts/daemon-contract";
import { LegionHealthResponse } from "@legion/contracts/legion-api";
import {
  type Block,
  type Cleanup,
  deleteRelayCapturingStreams,
  deliveryFor,
  type Interactive,
  messageStream,
  ompNatsGuard,
  ompRoot,
  type Request,
  type Rpc,
  sendRelayFrame,
  serveStandin,
  spawnInteractive,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { endsWhole, type Writer, writtenLines } from "@legion/test-fixtures/transcript-lines";
import { until } from "@legion/test-fixtures/wait";
import { connect, headers as natsHeaders, StringCodec } from "nats";
import { z } from "zod";
import pkg from "../package.json";

// Real Oh My Pi loads both plugins. The terminal controller takes the daemon command-line
// word; the daemon-launched controller uses RPC. Both have a loopback model gateway and
// listener, and receive Envoy frames through the real NATS server.
const { setup } = ompNatsGuard();

/** The command-line word `legion controller start` passes (daemon.ControllerStartCommand). */
const START_COMMAND = "/legion-controller-start";

/**
 * What `legion controller start` puts on Oh My Pi's command line after its own flags: the
 * controller's instructions as an appended system prompt (a stand-in here) and the start word.
 */
const CONTROLLER_ARGS = [
  "--append-system-prompt",
  "You are the stand-in Legion controller.",
  START_COMMAND,
] as const;

/** The project the cases' controller serves: the daemon state fixtures' `legion`. */
const PROJECT = "legion";
/**
 * A Slack channel of the project, as the daemon names the controller it launches its channels
 * (LEGION_SLACK_CHANNELS), and the team whose webhook publishes a mention in it. The controller
 * registers the channel's mention topic (`slackMentionTopic`,
 * `notifications.slack.*.<channel>.mention`); the stream stores a mention on the team's own
 * subject, which that topic covers.
 */
const SLACK_CHANNEL = "C0CONTROLLER";
const SLACK_TEAM = "T0LEGION";
// The stand-in stream every registration answer and relay frame of a case names is the
// harness's (`STANDIN_STREAM_ID`): one stream for the whole case, so a frame never reads as a
// stream the session's resume point does not name (`ConsumerDelivery.answered`).

/**
 * The extensions every controller loads. The Envoy entry is the sibling plugin's: the controller
 * loads both, and the Legion entry refuses to run without it.
 */
const CONTROLLER_EXTENSIONS = [
  path.resolve(import.meta.dir, "../../pi-envoy/extensions/envoy.ts"),
  path.resolve(import.meta.dir, "../extensions/legion.ts"),
];

/** What pi-envoy's wake says for the single card the RPC startup case sends. */
const WAKE_ONE = "1 Envoy message above arrived with no turn to read it";

/** The TUI's busy row while a turn runs (`⎋ Working…`). */
const BUSY = "Working…";

/** Fits the claim diagnostics the terminal cases read on one line. */
const COLUMNS = 200;

/**
 * The first wait before a claim the listener answered 503 is made again, in the panes of the rows
 * that wait out that backoff (LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS, which
 * src/controller-session.ts reads through pi-shared's `roleClaimRetryFirstDelayMs`): a tenth of a
 * deployment's 1 s, so the four waits of a claim that keeps meeting a 503 take 1.5 s rather than
 * 15 s. The doubling, its cap and the count of tries stay the product's own.
 */
const BUSY_FIRST_DELAY_MS = 100;

// Each case that starts Oh My Pi waits through its startup, which loads both extensions before
// `/legion-controller-start` runs and took about 27 s of wall time (9 s of CPU) in a slow but
// normal pod, so it needs more than Bun's 5000 ms default in every mode: `bun run test`'s workers
// declare 300000 ms (`test-timeout-preload.ts`), but a run of this file alone takes no worker and
// keeps 5000 ms. Each such case therefore takes a guard of its own, as the cases of
// `legion-stall-watchdog-omp.test.ts` do: the case calls `useRowGuard` for the shared wait's
// deadline and passes the same value as `test`'s third argument for Bun's row kill, and the
// afterEach, whose cleanup kills a real Oh My Pi, passes it as its own hook timeout.
const COLD_PANE_GUARD_MS = 300_000;

/** The cleanup list shared by the controller and its stand-ins. */
interface ControllerFixture {
  readonly cleanup: Cleanup;
}

type FixtureArgs<T extends unknown[]> = T extends [ControllerFixture, ...infer Args] ? Args : never;

function createControllerFixture() {
  const fixture: ControllerFixture = { cleanup: [] };
  return {
    cleanup: fixture.cleanup,
    startController: (...args: FixtureArgs<Parameters<typeof startController>>) =>
      startController(fixture, ...args),
    startDaemonController: (...args: FixtureArgs<Parameters<typeof startDaemonController>>) =>
      startDaemonController(fixture, ...args),
    controllerInbound: (nats: string) => controllerInbound(fixture, nats),
  };
}

/** One Messages request the stand-in holds until the case answers it. */
interface Turn {
  readonly request: Request;
  /** Answers it with one text block. */
  reply(text: string): void;
  /** Answers it with `blocks` (a tool call among them). */
  replyBlocks(blocks: readonly Block[]): void;
}

/** The fields of a transcript message entry the cases read; the rest is passed through. */
const MessageEntrySchema = z.object({
  type: z.literal("message"),
  message: z.looseObject({
    role: z.string(),
    stopReason: z.string().optional(),
    errorMessage: z.string().optional(),
  }),
});
type MessageEntry = z.infer<typeof MessageEntrySchema>;

/** The one transcript Oh My Pi wrote under `sessions`, as text; `""` until the file exists. */
async function transcriptText(sessions: string): Promise<string> {
  const files = (await readdir(sessions, { recursive: true })).filter((file) =>
    file.endsWith(".jsonl")
  );
  if (files.length === 0) return "";
  if (files.length !== 1) throw new Error(`want one transcript under ${sessions}, found ${files}`);
  return await readFile(path.join(sessions, files[0] ?? ""), "utf8");
}

/**
 * Its lines, raw; none until the file exists. A pane appends to its transcript as a case polls
 * it, so a read can land between a line's bytes and its newline; `writtenLines` withholds that
 * fragment until the write has finished it, rather than handing `JSON.parse` half an object
 * (dispatch://INFRA-2188). Once Oh My Pi has exited nothing will finish it, so `writer` is
 * `"gone"` from then on, every line is parsed and a fragment throws. A caller reads which of the
 * two holds before this reads the file and never after, or a read that caught half a line while
 * Oh My Pi then exited would be parsed and its error would stand in for the real failure, which
 * is that omp exited.
 */
async function transcriptLines(sessions: string, writer: Writer): Promise<string[]> {
  return writtenLines(await transcriptText(sessions), writer);
}

/** Its message entries, in order. */
async function transcriptMessages(sessions: string, writer: Writer): Promise<MessageEntry[]> {
  return (await transcriptLines(sessions, writer)).flatMap((line) => {
    const entry = MessageEntrySchema.safeParse(JSON.parse(line));
    return entry.success ? [entry.data] : [];
  });
}

/** A running controller session, its terminal, and what it sent the stand-in. */
interface ControllerSession {
  readonly terminal: Interactive;
  /** Every Messages request so far, in arrival order. */
  readonly turns: readonly Turn[];
  /** The next Messages request after the ones already taken, once it arrives. */
  nextTurn(what: string): Promise<Turn>;
  /** The one transcript's lines, raw; none until Oh My Pi writes the file. */
  transcriptLines(): Promise<string[]>;
  /** Waits until the transcript ends on a finished line, which a read that proves an absence
   * does first: `transcriptLines` withholds a line the host has not finished, so an empty
   * result taken mid-write would be the absence of that line and not of the record. */
  transcriptWhole(): Promise<void>;
  /** The transcript's message entries, in order. */
  messages(): Promise<MessageEntry[]>;
  /** Waits through the shared wait until `probe` returns a value, failing at the row's deadline,
   * when omp exits, or on a refusal the stand-in recorded. */
  until<T>(what: string, probe: () => T | undefined | Promise<T | undefined>): Promise<T>;
  /** Resolves once the screen shows all of `texts` at once; fails on `what` at the row's
   * deadline. */
  shows(what: string, ...texts: readonly string[]): Promise<void>;
}

/** A request the stand-in holds, the first of its kind, until the case releases it. */
interface Hold {
  /** Whether the request has reached the stand-in, which holds it now. */
  reached(): boolean;
  /** Lets the stand-in answer it. */
  release(): void;
  /** The stand-in's side: marks the request reached and resolves once the case releases it. */
  wait(): Promise<void>;
}

function newHold(): Hold {
  let reached = false;
  const released = Promise.withResolvers<void>();
  return {
    reached: () => reached,
    release: () => released.resolve(),
    wait() {
      reached = true;
      return released.promise;
    },
  };
}

/** The stand-in route `STARTUP_HOLD_EXTENSION` requests. */
const STARTUP_HOLD_ROUTE = "/test/startup-hold";

/**
 * A stand-in for whatever of Oh My Pi's startup runs after the Legion entry's `session_start`,
 * loaded after both plugins: its own `session_start` awaits the stand-in's `STARTUP_HOLD_ROUTE`,
 * which a case holds (`StandinHooks.startupHold`). Oh My Pi runs each extension's `session_start`
 * in load order, awaiting each, so while it is held the Envoy entry has opened the session's agent
 * subject but `/legion-controller-start` has not run.
 */
const STARTUP_HOLD_EXTENSION = `export default function startupHold(pi) {
  pi.on("session_start", async () => {
    await fetch(process.env.LEGION_TEST_STARTUP_HOLD_URL);
  });
}
`;

const INPUT_READY_COMMAND = "/test-controller-input-ready";
const INPUT_READY_NOTICE = "Controller fixture: terminal input ready";
const INPUT_READY_EXTENSION = `export default function inputReady(pi) {
  pi.registerCommand(${JSON.stringify(INPUT_READY_COMMAND.slice(1))}, {
    handler: async (_, ctx) => ctx.ui.notify(${JSON.stringify(INPUT_READY_NOTICE)}, "info"),
  });
}
`;

/** What a case's stand-in does beyond answering the controller's claim. */
interface StandinHooks {
  /** Print a marker from a CLI command, after the host enables Submit and before the claim starts. */
  readonly waitForInputReady?: true;
  /**
   * The daemon's answer to the controller's registration (its request body given), in place of
   * the fixture's; a promise holds the registration until it settles.
   */
  readonly register?: (body: Record<string, unknown>) => Response | Promise<Response>;
  /**
   * Called with the claiming session's id once the stand-in has answered the controller role's
   * claim (`/v1/roles/set` for `legion-legion-controller`): the next turn of its event loop, after
   * the answer went out.
   */
  readonly onRoleClaim?: (sid: string) => void;
  /**
   * Asked at each claim of the controller role (`/v1/roles/set`): true answers it 503 with
   * `Retry-After: 1`, as the listener answers a claim that wrote nothing.
   */
  readonly roleSetBusy?: () => boolean;
  /**
   * Read by every wait of this file on each of its polls: a failure a stand-in callback recorded
   * is the case's answer, so a wait ends on it at once rather than at its own deadline.
   */
  readonly fault?: () => Error | undefined;
  /** Called with the session id each Envoy listener request names, as it arrives. */
  readonly onListener?: (sid: string) => void;
  /** Oh My Pi's `keybindings.yml` for the session, written into its agent directory. */
  readonly keybindings?: string;
  /**
   * Loads `STARTUP_HOLD_EXTENSION` after both plugins and holds its request until the case
   * releases this hold.
   */
  readonly startupHold?: Hold;
  /**
   * Holds the daemon-launched controller's `POST /legion/v1/claims/ready`, sent once it holds
   * the role and its configured mention interests.
   */
  readonly ready?: Hold;
  /**
   * Called with the session's id and the topics of each listener registration
   * (`/v1/interests/subscribe`) as it arrives. The Response it answers with, when it gives one,
   * is the listener's own in place of the interest the stand-in would give: a refusal there is
   * the listener unable to give the session a consumer, which leaves the session receiving
   * nothing at all until a later registration is accepted (`sendRegistration` in
   * packages/pi-envoy/extensions/envoy.ts).
   */
  readonly onRegistration?: (sid: string, topics: readonly string[]) => Response | undefined;
  /**
   * Called with the topics of each removal from the registry (`/v1/interests/unsubscribe`): what
   * a role's end takes out of the session's registration, and so out of its consumer's filter.
   */
  readonly onUnsubscribe?: (topics: readonly string[]) => void;
  /**
   * The session the listener names as the controller role's live holder from now on: while it
   * answers one, the role read names that session and a claim of the role is refused 409 with
   * it, as the listener refuses a claim of a role another live session holds. The heartbeat's
   * re-assertion then ends the role here (`reassertRole` in
   * packages/pi-envoy/src/registration-state.ts).
   */
  readonly roleHeldBy?: () => string | undefined;
  /**
   * Answers a listener route (`/v1/…`) with its request's body before the stand-in's own answer;
   * undefined leaves the route to the stand-in. The Dispatch-backed cases serve the listener's
   * message and handover routes here.
   */
  readonly listener?: (
    url: URL,
    body: Record<string, unknown>
  ) => Response | Promise<Response> | undefined;
}

/** A controller's scratch root, and the stand-in it runs against. */
interface ControllerStandin {
  readonly binary: string;
  readonly nats: string;
  readonly root: string;
  readonly home: string;
  readonly workspace: string;
  readonly sessions: string;
  /** The controller's LEGION_STATE_DIR. */
  readonly state: string;
  readonly base: string;
  /** Every Messages request so far, in arrival order. */
  readonly turns: Turn[];
}

/**
 * Serves the controller's stand-in and writes the profile that points Oh My Pi at it: the gateway
 * holds each Messages request until the case answers it; the daemon answers its state from
 * `stateFixture` and the controller's registration from the contract fixtures (or
 * `hooks.register`'s answer), answers the health route, acknowledges a ready and mints grants;
 * Dispatch is unavailable; and the Envoy listener records the session that sets a role and names
 * it as that role's holder. `hooks`' holds hold the requests they name.
 *
 * The daemon's routes here are the five the plugin reads of a controller's boot and its turns:
 * `GET /healthz`, `GET /legion/v1/state`, `POST /legion/v1/claims/register`,
 * `POST /legion/v1/claims/ready` and `POST /legion/v1/grants`. The health route is one of them
 * because the controller's boot check reads the daemon's project there (dispatch://INFRA-2694),
 * where it read the whole state before, and the `legion` tool's `read_build` reads the same
 * route for the contract its header states. It is not under `/legion/`, so the refusal that
 * answers every unserved `/legion/` route does not cover it, and the listener's arm below is
 * held to `/v1/` for that reason: a route this stand-in does not serve is refused, never
 * answered with the listener's body, which is how this one was served a body with no project
 * until nine cases of this file timed out on the boot check.
 */
async function serveController(
  fixture: ControllerFixture,
  stateFixture: string,
  hooks: StandinHooks
): Promise<ControllerStandin> {
  const { cleanup } = fixture;
  const { binary, nats } = setup();
  const { root, home, workspace, sessions } = await ompRoot(
    binary,
    "controller-start-omp-",
    cleanup
  );
  const fixtures = path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api");
  // The daemon's golden answers (packages/daemon/internal/api): its state, whose project is
  // `legion`, and the controller's registration, whose claim token is `legion-legion-controller`.
  const daemonState: unknown = JSON.parse(
    await readFile(path.join(fixtures, stateFixture), "utf8")
  );
  // The health body the boot check reads, whose project is the state's own: one project word for
  // the two routes, so a state fixture that named another project could not leave them apart.
  const served = z
    .looseObject({ daemon: z.looseObject({ project: z.string() }) })
    .parse(daemonState);
  const health = LegionHealthResponse.parse({ status: "ok", project: served.daemon.project });
  const registered = z
    .looseObject({ claimToken: z.string() })
    .parse(JSON.parse(await readFile(path.join(fixtures, "register-controller.json"), "utf8")));
  const state = path.join(root, "state");
  await mkdir(state, { recursive: true, mode: 0o700 });

  const turns: Turn[] = [];
  let roleHolder = "";
  let grants = 0;
  const { base } = serveStandin(cleanup, async (url, body) => {
    if (url.pathname === "/anthropic/v1/messages") {
      const index = turns.length;
      const answer = Promise.withResolvers<string>();
      turns.push({
        request: { path: url.pathname, body },
        reply: (text) => answer.resolve(messageStream([{ type: "text", text }], `msg_${index}`)),
        replyBlocks: (blocks) => answer.resolve(messageStream(blocks, `msg_${index}`)),
      });
      return new Response(await answer.promise, {
        headers: { "content-type": "text/event-stream" },
      });
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    if (url.pathname === STARTUP_HOLD_ROUTE) {
      await hooks.startupHold?.wait();
      return new Response(null, { status: 204 });
    }
    // The controller's boot check reads the daemon's project here, and `read_build` the contract
    // the header states, which is this build's own (`daemonContract`, the contract a daemon this
    // build pairs with speaks).
    if (url.pathname === "/healthz") {
      return Response.json(health, {
        headers: { "Legion-Daemon-Contract": String(daemonContract(pkg, import.meta.dir)) },
      });
    }
    if (url.pathname === "/legion/v1/state") return Response.json(daemonState);
    if (url.pathname === "/legion/v1/claims/register") {
      return hooks.register?.(body) ?? Response.json(registered);
    }
    if (url.pathname === "/legion/v1/claims/ready") {
      await hooks.ready?.wait();
      return new Response(null, { status: 204 });
    }
    if (url.pathname === "/legion/v1/grants") {
      grants += 1;
      return Response.json({
        grantId: `controller-start-grant-${grants}`,
        expiresAt: "2099-01-01T00:00:00Z",
      });
    }
    if (url.pathname.startsWith("/legion/")) {
      return Response.json({ error: `no stand-in route ${url.pathname}` }, { status: 404 });
    }
    // An unavailable Dispatch arms no run-end self-check, so every Messages request is a turn.
    if (url.pathname.startsWith("/api/")) return new Response("unavailable", { status: 503 });
    // The Envoy listener, which serves `/v1/` and nothing else: the role claim records its
    // holder, the role read names it, and registration and any other `/v1/` read answer with an
    // interest. A path outside it is a route this stand-in does not serve, and it is refused.
    if (!url.pathname.startsWith("/v1/")) {
      return Response.json({ error: `no stand-in route ${url.pathname}` }, { status: 404 });
    }
    const sid = typeof body.session_id === "string" ? body.session_id : "";
    hooks.onListener?.(sid);
    const answered = await hooks.listener?.(url, body);
    if (answered !== undefined) return answered;
    // The role the controller holds is another live session's from the moment a case names one:
    // the read below answers that session, and a claim of the role is refused with it, as the
    // listener refuses a claim of a role a live session holds.
    const otherHolder = hooks.roleHeldBy?.();
    if (
      url.pathname === "/v1/roles/set" &&
      body.role === registered.claimToken &&
      hooks.roleSetBusy?.()
    ) {
      return Response.json(
        {
          error:
            "envoy: the takeover record of this claim did not store, so the claim was not written",
        },
        { status: 503, headers: { "Retry-After": "1" } }
      );
    }
    if (url.pathname === "/v1/roles/set") {
      if (otherHolder !== undefined && body.role === registered.claimToken) {
        return Response.json(
          {
            error: `role ${registered.claimToken} is held by ${otherHolder}`,
            role: body.role,
            holder: otherHolder,
          },
          { status: 409 }
        );
      }
      if (body.role === registered.claimToken && roleHolder === "") {
        setImmediate(() => hooks.onRoleClaim?.(sid));
      }
      roleHolder = sid;
    }
    const topics = Array.isArray(body.topics)
      ? body.topics.filter((topic): topic is string => typeof topic === "string")
      : [];
    if (url.pathname === "/v1/interests/unsubscribe") hooks.onUnsubscribe?.(topics);
    if (url.pathname === "/v1/interests/subscribe") {
      const answer = hooks.onRegistration?.(sid, topics);
      if (answer !== undefined) return answer;
    }
    if (url.pathname === `/v1/roles/${registered.claimToken}`) {
      return Response.json({
        role: registered.claimToken,
        holder: otherHolder ?? roleHolder,
        last_seen: 1,
      });
    }
    return Response.json({
      session_id: sid === "" ? roleHolder : sid,
      machine_id: "controller-start-machine",
      dir: workspace,
      topics: [],
      // A session takes its messages from its own consumer, which this listener relays on the
      // session's deliver subject (`controllerInbound`): a registration answered without this
      // leaves the plugin with no consumer and the session deaf, which is what it refuses.
      ...deliveryFor(url.pathname, body, roleHolder),
    });
  });
  // A request still held at the end (an interrupted one among them) is answered, so the server
  // stops at once.
  cleanup.push(async () => {
    hooks.startupHold?.release();
    hooks.ready?.release();
    for (const turn of turns) turn.reply("Case over.");
  });
  await writeStandinProfile(home, base);
  if (hooks.keybindings !== undefined) {
    await writeFile(path.join(home, ".omp", "agent", "keybindings.yml"), hooks.keybindings);
  }
  return { binary, nats, root, home, workspace, sessions, state, base, turns };
}

/**
 * Starts the controller as `legion controller start` does: interactive Oh My Pi with the Envoy and
 * Legion extensions from this checkout (and `STARTUP_HOLD_EXTENSION` after them, for a case that
 * holds the startup), the controller's environment and `args` (`CONTROLLER_ARGS` unless a case
 * drops the start word), against the controller's stand-in (`serveController`) with `hooks`.
 * `launch.roleClaimRetryFirstDelayMs` is the first wait after a 503 to the role claim
 * (LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS, 1 s by default), which a case that waits it out
 * shortens.
 */
async function startController(
  fixture: ControllerFixture,
  hooks: StandinHooks = {},
  args: readonly string[] = CONTROLLER_ARGS,
  launch: { readonly roleClaimRetryFirstDelayMs?: number } = {}
): Promise<ControllerSession> {
  const { cleanup } = fixture;
  const { binary, nats, root, home, workspace, sessions, state, base, turns } =
    await serveController(fixture, "state.json", hooks);
  const secretFile = path.join(root, "controller-secret");
  // Random, as the daemon's capability is: the controller holds it, and every line it prints is
  // scrubbed of it (`@legion/contracts/held-secrets`), so one spelled from words would take those
  // words out of the refusal the operator reads ("invalid controller capability").
  await writeFile(secretFile, `${fixtureSecret("ctl")}\n`, { mode: 0o600 });
  const startupHold = path.join(root, "startup-hold.ts");
  if (hooks.startupHold !== undefined) await writeFile(startupHold, STARTUP_HOLD_EXTENSION);
  const inputReady = path.join(root, "input-ready.ts");
  if (hooks.waitForInputReady) {
    if (args.at(-1) !== START_COMMAND)
      throw new Error("input marker requires a terminal start command");
    await writeFile(inputReady, INPUT_READY_EXTENSION);
  }

  const terminal = spawnInteractive(
    binary,
    {
      extensions: [
        ...CONTROLLER_EXTENSIONS,
        ...(hooks.startupHold === undefined ? [] : [startupHold]),
        ...(hooks.waitForInputReady ? [inputReady] : []),
      ],
      home,
      workspace,
      sessions,
      env: {
        LEGION_CONTROLLER: "1",
        LEGION_ROLE: "controller",
        LEGION_DAEMON_URL: base,
        LEGION_PROJECT: PROJECT,
        LEGION_STATE_DIR: state,
        LEGION_CONTROLLER_SECRET_FILE: secretFile,
        ENVOY_URL: base,
        ENVOY_NATS_URL: nats,
        LEGION_TEST_STARTUP_HOLD_URL: `${base}${STARTUP_HOLD_ROUTE}`,
        ...(launch.roleClaimRetryFirstDelayMs === undefined
          ? {}
          : {
              LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS: String(launch.roleClaimRetryFirstDelayMs),
            }),
      },
      args: hooks.waitForInputReady
        ? [...args.slice(0, -1), INPUT_READY_COMMAND, START_COMMAND]
        : args,
      cols: COLUMNS,
    },
    cleanup
  );
  let exitCode: number | undefined;
  void terminal.exited.then((code) => {
    exitCode = code;
  });

  const waitFor = async <T>(
    what: string,
    probe: () => T | undefined | Promise<T | undefined>
  ): Promise<T> => {
    // What the cases wait on (a request reaching the stand-in, the screen, the transcript) has no
    // event the test can await, so it is polled through the shared wait, and its failure carries
    // the screen.
    const answered = await until(what, async () => {
      if (exitCode !== undefined) {
        throw new Error(`omp exited (${exitCode}) while waiting for ${what}`);
      }
      // On every poll, not only at the start: a refusal a stand-in callback recorded is the
      // case's answer, so the wait ends on it the moment it is there.
      const fault = hooks.fault?.();
      if (fault !== undefined) throw fault;
      const value = await probe();
      return value === undefined ? undefined : { value };
    }).catch((error: unknown) => {
      throw new Error(`${(error as Error).message}; the screen:\n${terminal.screen()}`, {
        cause: error,
      });
    });
    return answered.value;
  };
  if (hooks.waitForInputReady) {
    await waitFor(
      "the post-initialization input marker",
      () => terminal.screen().includes(INPUT_READY_NOTICE) || undefined
    );
  }

  // Which of the two states the transcript's writer is in, sampled before each read of the file
  // and never after (`transcriptLines`): the pane appends to its transcript until Oh My Pi has
  // exited, and nothing finishes a half-written line after that.
  const writer = (): Writer => (exitCode === undefined ? "alive" : "gone");

  // What a read that proves an absence waits for: with the transcript ending on a finished line,
  // an empty result is the absence of the record rather than of a line still being written.
  const transcriptWhole = async (): Promise<void> => {
    await waitFor("the transcript to end on a finished line", async () =>
      endsWhole(await transcriptText(sessions)) ? true : undefined
    );
  };

  let taken = 0;
  return {
    terminal,
    turns,
    async nextTurn(what) {
      const turn = await waitFor(what, () => turns[taken]);
      taken += 1;
      return turn;
    },
    transcriptLines: () => transcriptLines(sessions, writer()),
    transcriptWhole,
    messages: () => transcriptMessages(sessions, writer()),
    until: waitFor,
    async shows(what, ...texts) {
      await waitFor(what, () => {
        const screen = terminal.screen();
        return texts.every((text) => screen.includes(text)) ? true : undefined;
      });
    },
  };
}

/** The fields of `get_state`'s answer (the pin's `RpcSessionState`) the cases read. */
const RpcStateSchema = z.looseObject({ isStreaming: z.boolean(), isSettled: z.boolean() });

/** The controller the daemon launched, over its RPC stream, and what it sent the stand-in. */
interface DaemonController {
  /** Every Messages request so far, in arrival order. */
  readonly turns: readonly Turn[];
  /** The next Messages request after the ones already taken, once it arrives. */
  nextTurn(what: string): Promise<Turn>;
  /**
   * Writes the daemon's delivery of `message` as the shim writes it to Oh My Pi's stdin: one RPC
   * `prompt` (packages/daemon/internal/shimwire `Prompt`). Its response is not awaited, as the
   * daemon's delivery reads only the turn it starts.
   */
  deliver(message: string): void;
  /** Answers one RPC `get_state`, which does not wait for `session_start` to finish. */
  state(): Promise<z.infer<typeof RpcStateSchema>>;
  /** Sends one RPC `abort`, as the terminal's Esc does, and resolves on its answer. */
  abort(): Promise<void>;
  /** Kills the child and starts Oh My Pi again on a new session. */
  restart(): Promise<void>;
  /** The one transcript's lines, raw; none until Oh My Pi writes the file. */
  transcriptLines(): Promise<string[]>;
  /** Waits through the shared wait until `probe` returns a value, failing at the row's deadline
   * or when omp exits. */
  until<T>(what: string, probe: () => T | undefined | Promise<T | undefined>): Promise<T>;
}

/**
 * Starts the controller as the daemon launches it (`controller: daemon`): `omp --mode rpc` with
 * both extensions, the pod's boot token and any configured Slack channels. The stand-in uses
 * `state-controller-claim.json`, in which the daemon holds the controller's launch claim.
 * `launch.heartbeatMs` shortens Envoy's registration heartbeat for cases that need to observe it.
 */
async function startDaemonController(
  fixture: ControllerFixture,
  hooks: StandinHooks,
  launch: {
    readonly slackChannels?: readonly string[];
    readonly heartbeatMs?: number;
    readonly stuckToolDeadlineMs?: number;
    /** Environment of the launch beside its own, made once the stand-in at `base` serves. */
    readonly environment?: (base: string) => Promise<Readonly<Record<string, string>>>;
  } = {}
): Promise<DaemonController> {
  const { cleanup } = fixture;
  const { binary, nats, root, home, workspace, sessions, state, base, turns } =
    await serveController(fixture, "state-controller-claim.json", hooks);
  const bootFile = path.join(root, "LEGION_BOOT_TOKEN");
  // Random, as the daemon's boot token is (see the capability above).
  await writeFile(bootFile, `${fixtureSecret("boot")}\n`, { mode: 0o600 });
  const extensions = [...CONTROLLER_EXTENSIONS];
  if (launch.stuckToolDeadlineMs !== undefined) {
    const tool = path.join(root, "stuck-controller-tool.ts");
    await writeFile(
      tool,
      `export default function (pi) {
        pi.registerTool({
          name: "stuck_controller_tool", label: "Stuck tool", description: "Waits forever",
          parameters: { type: "object", properties: {} },
          execute: () => new Promise(() => {}),
        });
      }`
    );
    extensions.push(tool);
  }

  const environment = (await launch.environment?.(base)) ?? {};
  const responses = new Map<string, PromiseWithResolvers<Record<string, unknown>>>();
  // One life of the process: its RPC stream, and the error its stream closed on. A restart
  // replaces it, so the stream of the process the restart killed fails no later wait.
  const spawn = (): { readonly rpc: Rpc; readonly closed: { error?: unknown } } => {
    const closed: { error?: unknown } = {};
    const rpc = spawnRpc(
      binary,
      {
        extensions,
        home,
        workspace,
        sessions,
        env: {
          LEGION_CONTROLLER: "1",
          LEGION_ROLE_PROFILE: "rebuilt",
          LEGION_ROLE: "controller",
          LEGION_BOOT_TOKEN_FILE: bootFile,
          LEGION_SLACK_CHANNELS: (launch.slackChannels ?? []).join(","),
          ...(launch.heartbeatMs === undefined
            ? {}
            : { ENVOY_HEARTBEAT_MS: String(launch.heartbeatMs) }),
          ...(launch.stuckToolDeadlineMs === undefined
            ? {}
            : { LEGION_STALL_CALL_BOUND_MS: String(launch.stuckToolDeadlineMs) }),
          LEGION_DAEMON_URL: base,
          LEGION_PROJECT: PROJECT,
          LEGION_STATE_DIR: state,
          ENVOY_URL: base,
          ENVOY_NATS_URL: nats,
          ...environment,
        },
        onFrame: (frame) => {
          if ("type" in frame && frame.type === "response" && "id" in frame) {
            responses.get(String(frame.id))?.resolve(frame as Record<string, unknown>);
          }
        },
      },
      cleanup
    );
    rpc.closed.catch((error: unknown) => {
      closed.error = error;
    });
    return { rpc, closed };
  };
  let life = spawn();

  const waitFor = async <T>(
    what: string,
    probe: () => T | undefined | Promise<T | undefined>
  ): Promise<T> => {
    const answered = await until(what, async () => {
      if (life.closed.error !== undefined) throw life.closed.error;
      // As in `startController`: a refusal a stand-in callback recorded ends this wait at once.
      const fault = hooks.fault?.();
      if (fault !== undefined) throw fault;
      // As in `startController`: what the cases wait on has no event the test can await.
      const value = await probe();
      return value === undefined ? undefined : { value };
    });
    return answered.value;
  };

  // One RPC command, answered by its response frame; a refusal throws.
  const command = async (body: Record<string, unknown>): Promise<Record<string, unknown>> => {
    const id = randomUUID();
    const waiting = Promise.withResolvers<Record<string, unknown>>();
    responses.set(id, waiting);
    life.rpc.send({ ...body, id });
    const response = await Promise.race([waiting.promise, life.rpc.closed]);
    if (response.success !== true) {
      throw new Error(`omp refused ${String(body.type)}: ${JSON.stringify(response)}`);
    }
    return response;
  };

  let taken = 0;
  return {
    turns,
    async nextTurn(what) {
      const turn = await waitFor(what, () => turns[taken]);
      taken += 1;
      return turn;
    },
    deliver(message) {
      life.rpc.send({ type: "prompt", id: randomUUID(), message });
    },
    async state() {
      return RpcStateSchema.parse((await command({ type: "get_state" })).data);
    },
    async abort() {
      await command({ type: "abort" });
    },
    async restart() {
      const { rpc } = life;
      process.kill(rpc.pid, "SIGKILL");
      await rpc.exited;
      life = spawn();
    },
    // As in `startController`, the writer's state is read before the file: the RPC stream closes
    // when Oh My Pi exits, so an error on `closed` is a transcript nothing appends to any more.
    transcriptLines: () =>
      transcriptLines(sessions, life.closed.error === undefined ? "alive" : "gone"),
    until: waitFor,
  };
}

/** A Messages request's conversation, as one string to find texts in. */
function conversation(request: Request): string {
  return JSON.stringify(request.body.messages ?? null);
}

/**
 * The tool list of a Messages request. The two controllers below read it as a pair, on one
 * stand-in with the same plugins: the operator's controller has a terminal, so Oh My Pi builds its
 * interactive `ask` tool, and the controller the daemon launches runs `--mode rpc`, as every role
 * the daemon launches does, so it has none. Each half is the other's control: the read that finds
 * no `ask` for a daemon role finds it where the host offers it.
 */
const ToolListSchema = z.looseObject({ tools: z.array(z.looseObject({ name: z.string() })) });

/**
 * Whether the session has settled on `reply`: the screen shows the reply and no busy row, and the
 * transcript's last message is the assistant's, ended normally.
 */
async function isSettledOn(session: ControllerSession, reply: string): Promise<boolean> {
  const screen = session.terminal.screen();
  if (!screen.includes(reply) || screen.includes(BUSY)) return false;
  const last = (await session.messages()).at(-1)?.message;
  return last?.role === "assistant" && last.stopReason === "stop";
}

/** Resolves once the session has settled on `reply` (`isSettledOn`). */
async function settledOn(session: ControllerSession, reply: string): Promise<void> {
  await session.until("the session to settle on the reply", async () =>
    (await isSettledOn(session, reply)) ? true : undefined
  );
}

/**
 * One message the stream stored for a session: its summary, and the relay of that one frame.
 * `deliver` sends it on the session's deliver subject under the sequence and the stored time the
 * stream holds it at, and resolves once the session has taken it; a second call is the listener's
 * redelivery of that same stored frame, which `delivered` counts (the ack floor a restarted relay
 * resumes from). A message is stored where it is minted: one stored while nothing relays to the
 * session carries that moment, which is what the session weighs its frame against
 * (`ConsumerDelivery.followedBefore`).
 */
interface StoredMessage {
  readonly summary: string;
  /**
   * Relays this message to `sid`. `delivered` is the frame's delivery count, which a session
   * cannot decode at 0.
   */
  deliver(sid: string, delivered?: number): Promise<unknown>;
}

/** Frames the listener would relay to a controller's own consumer over the real NATS server. */
interface ControllerInbound {
  storeCard(sid: string, label: string): StoredMessage;
  /**
   * One app mention of `channel`, stored and not relayed, on the subject Envoy's Slack webhook
   * publishes it on (`notifications.slack.<team>.<channel>.mention`) — the concrete subject the
   * controller's registered topic (`slackMentionTopic`) covers.
   */
  storeMention(channel: string): StoredMessage;
}

async function controllerInbound(
  fixture: ControllerFixture,
  nats: string
): Promise<ControllerInbound> {
  const { cleanup } = fixture;
  const connection = await connect({ servers: nats });
  cleanup.push(() => connection.close());
  // No stream another suite left on this server may answer the frames
  // (`deleteRelayCapturingStreams`).
  await deleteRelayCapturingStreams(connection);
  const codec = StringCodec();
  let sequence = 0;
  /** One message the stream stores now on `subject`, its envelope's summary and topic set. */
  const store = (
    subject: string,
    summary: string,
    envelope: Record<string, unknown>
  ): StoredMessage => {
    const seq = ++sequence;
    const storedAt = new Date().toISOString();
    const frame = codec.encode(
      JSON.stringify({ ...envelope, topic: subject, payload_summary: summary })
    );
    return {
      summary,
      deliver: (sid, delivered = 1) =>
        sendRelayFrame({
          connection,
          newHeaders: natsHeaders,
          sessionID: sid,
          subject,
          payload: frame,
          seq,
          storedAt,
          delivered,
        }),
    };
  };
  const storeMention = (channel: string): StoredMessage => {
    const id = randomUUID();
    const words = `@controller MENTION-${id.slice(0, 8)}`;
    const timestamp = (Date.now() / 1_000).toFixed(6);
    return store(`notifications.slack.${SLACK_TEAM}.${channel}.mention`, words, {
      event_id: id,
      source: "slack",
      source_event_id: id,
      dedupe_key: `slack:${id}`,
      issued_at: Date.now(),
      payload: JSON.stringify({
        kind: "mention",
        event_type: "app_mention",
        subtype: "",
        team_id: SLACK_TEAM,
        channel_id: channel,
        channel_type: "channel",
        user_id: "U0CONTROLLERTEST",
        bot_id: "",
        bot_name: "",
        ts: timestamp,
        event_ts: timestamp,
        thread_ts: "",
        text: words,
      }),
      trace_id: randomUUID(),
    });
  };
  return {
    storeCard(sid, label) {
      const key = `${label}-${randomUUID()}`;
      return store(`notifications.agent.${sid}`, `CARD-${key}`, {
        event_id: `evt-${key}`,
        source: "agent",
        source_session: "ses-peer-agent",
        source_event_id: `source-${key}`,
        dedupe_key: `agent.${sid}.${key}`,
        issued_at: Date.now(),
        trace_id: `trace-${key}`,
      });
    },
    storeMention,
  };
}

export type { ControllerFixture, ControllerSession, DaemonController, StandinHooks };
export {
  BUSY,
  BUSY_FIRST_DELAY_MS,
  COLD_PANE_GUARD_MS,
  CONTROLLER_ARGS,
  conversation,
  createControllerFixture,
  isSettledOn,
  MessageEntrySchema,
  newHold,
  PROJECT,
  SLACK_CHANNEL,
  START_COMMAND,
  settledOn,
  startDaemonController,
  ToolListSchema,
  WAKE_ONE,
};
