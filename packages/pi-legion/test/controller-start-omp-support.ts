import { createHash, randomUUID } from "node:crypto";
import { appendFile, mkdir, readdir, readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import {
  controllerToken,
  legionControllerNoticeSubject,
  ROLE_TOPIC_PREFIX,
} from "@legion/contracts";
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

// The operator's controller on the real, interactive Oh My Pi, as `legion controller start` runs
// it: both plugins, the controller's environment, and `/legion-controller-start` on the command
// line, which pi-legion's extension command of that name (extensions/legion.ts,
// src/controller-session.ts `startCommand`) answers by claiming the controller and sending the
// start message right before the role claim. Oh My Pi runs a command-line word once its startup is
// over and the TUI listens, so the start turn is the operator's to see, type into and interrupt; a
// send from `session_start`, which Oh My Pi drains at the end of its startup, ran the whole turn
// before the TUI subscribed, with no start message and no busy row on screen, Enter not taking
// typed text and Esc doing nothing; and a role claim made there let a card on the role's lane
// start its turn ahead of the start message. Only a terminal shows that, so the session runs under
// a pseudo-terminal whose screen the cases read (`spawnInteractive`), against one stand-in that is
// the model gateway — each Messages request held until the case answers it — the daemon, Dispatch
// and the Envoy listener, and the real NATS server the Envoy role claim needs, over which the
// cases also send the controller cards and notices. The controller the daemon launches, which runs
// Oh My Pi in RPC mode and gets its start message as the daemon's prompt, runs against the same
// stand-in (`startDaemonController`). LEGION_TEST_OMP names the binary and LEGION_TEST_NATS_URL the
// NATS server, as in pi-envoy's real-binary tests. A run without both skips, except on GitHub
// Actions, where it fails instead (`ompNatsGuard`): there //packages/pi-legion:bun_test_plugin and
// :bun_test run Oh My Pi as their declared tool (LEGION_TEST_OMP) on a NATS server of their own
// (LEGION_TEST_NATS_URL, their nats service), and bun_test's env sets LEGION_E2E_DISPATCH_STACK=1
// for the cases on a real Dispatch, on its own postgres_bun service.
const { setup } = ompNatsGuard();

/**
 * The start message `legion controller start` hands the controller as
 * LEGION_CONTROLLER_START_MESSAGE: daemon.ControllerStartMessage in
 * packages/daemon/internal/daemon/controller.go, copied literally.
 */
const START_MESSAGE =
  "Legion controller start: read your open records and the live state, as step 1 of your role's Workflow says. Then end the turn.";

/** The start message inside JSON (a request body, a transcript line), its quotes escaped. */
const START_MESSAGE_JSON = JSON.stringify(START_MESSAGE).slice(1, -1);

/** The command-line word `legion controller start` passes (daemon.ControllerStartCommand). */
const START_COMMAND = "/legion-controller-start";

/**
 * What `legion controller start` puts on Oh My Pi's command line after its own flags: the
 * controller's instructions as an appended system prompt (a stand-in here) and the start word.
 * A run at the commit before the start word existed drops its last element.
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
/**
 * The lever a person sets by hand to see the notice case red without the delivery it rests on,
 * and to see that red arrive by name rather than as a wait that ran out
 * (LEGION_TEST_CONTROLLER_NOTICE; nothing in CI or in this repository sets it).
 *
 *   - `undecodable` relays the notice with `Envoy-Delivered: 0`, which a real session cannot
 *     decode, so it answers `done` first and `sendRelayFrame` refuses that word at once.
 *   - `unheld` relays the notice to a session id nobody holds, so the server answers no
 *     responders and the relay refuses it at the row's deadline, naming the 503 it last met.
 *
 * Both are refusals the relay names, and the case ends on the next poll of any wait, because the
 * refusal is given to the stand-in's `fault` hook. A notice lost in a way the relay cannot see -
 * one published before the session followed the lane, which a session still answers `received` -
 * is no arm here and stays what it has always been: the case's wait running out with no cause.
 *
 * A value that is neither of the two and not unset is refused as this file loads, naming what it
 * read, rather than running the shipped shape under a title claiming an arm.
 */
const NOTICE_ARMS = ["undecodable", "unheld"] as const;
type NoticeArm = (typeof NOTICE_ARMS)[number];
const noticeArm: NoticeArm | undefined = ((): NoticeArm | undefined => {
  const given = process.env.LEGION_TEST_CONTROLLER_NOTICE;
  if (given === undefined) return undefined;
  if (!(NOTICE_ARMS as readonly string[]).includes(given)) {
    throw new Error(
      `LEGION_TEST_CONTROLLER_NOTICE is ${JSON.stringify(given)}, which is none of ` +
        `${NOTICE_ARMS.join(", ")}; leave it unset for the shipped shape`
    );
  }
  return given as NoticeArm;
})();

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

/**
 * What pi-envoy's wake (src/card-wake.ts, `CardWake`) says, in any count, and for the one card the
 * startup cases send.
 */
const WAKE_TEXT = /Envoy messages? above arrived with no turn to read (it|them)/;
const WAKE_ONE = "1 Envoy message above arrived with no turn to read it";

/** The TUI's busy row while a turn runs (`⎋ Working…`). */
const BUSY = "Working…";

/**
 * Wide enough that the start message, as the TUI renders the user message, fits on one row, so
 * the screen holds it verbatim.
 */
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

/**
 * What every controller of a case shares: the cleanup list the test file's `afterEach` runs,
 * newest first. A records fixture (`createRecordsFixture`) is handed this same list, so the
 * Dispatch stack and listener it starts stop with the case's controllers.
 */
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
 * subject and the Legion entry has marked the start turn, and Oh My Pi is still inside its startup:
 * `/legion-controller-start` has not run.
 */
const STARTUP_HOLD_EXTENSION = `export default function startupHold(pi) {
  pi.on("session_start", async () => {
    await fetch(process.env.LEGION_TEST_STARTUP_HOLD_URL);
  });
}
`;

/** What a case's stand-in does beyond answering the controller's claim. */
interface StandinHooks {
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
   * Called with the session's id as the first listener registration after that role claim
   * arrives (`/v1/interests/subscribe`): the one envoy.ts sends right after it opens the
   * controller topic's NATS subscription (`subscribeNotice`), which the claim awaits. A promise
   * holds that registration until it settles.
   */
  readonly onNoticeInterest?: (sid: string) => void | Promise<void>;
  /**
   * Read by every wait of this file on each of its polls: a failure a stand-in callback recorded
   * is the case's answer, so a wait ends on it at once rather than at its own deadline. The
   * notice's own delivery is what records one, since nothing awaits it.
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
   * Holds the daemon-launched controller's `POST /legion/v1/claims/ready`, the last step of its
   * claim in `session_start`, sent once it holds the role and the controller topic, with the
   * start-turn mark set sent right before it.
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
   * undefined leaves the route to the stand-in. The open-records cases serve here the two routes
   * a real Dispatch calls to deliver a person's message (`dispatchListener`).
   */
  readonly listener?: (
    url: URL,
    body: Record<string, unknown>
  ) => Response | Promise<Response> | undefined;
  /** Lines appended to the profile's config.yml (`writeStandinProfile`). */
  readonly config?: readonly string[];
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
 * it as that role's holder, calling `hooks`' role-claim and notice-interest callbacks as those
 * requests arrive. `hooks`' holds hold the requests they name.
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
  // Set at the controller role's first claim, until the registration after it arrives.
  let noticeInterestDue = false;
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
        noticeInterestDue = true;
      }
      roleHolder = sid;
    }
    const topics = Array.isArray(body.topics)
      ? body.topics.filter((topic): topic is string => typeof topic === "string")
      : [];
    if (url.pathname === "/v1/interests/unsubscribe") hooks.onUnsubscribe?.(topics);
    if (url.pathname === "/v1/interests/subscribe") {
      if (noticeInterestDue) {
        noticeInterestDue = false;
        await hooks.onNoticeInterest?.(sid);
      }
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
  await writeStandinProfile(home, base, hooks.config);
  if (hooks.keybindings !== undefined) {
    await writeFile(path.join(home, ".omp", "agent", "keybindings.yml"), hooks.keybindings);
  }
  return { binary, nats, root, home, workspace, sessions, state, base, turns };
}

/**
 * Starts the controller as `legion controller start` does: interactive Oh My Pi with the Envoy and
 * Legion extensions from this checkout (and `STARTUP_HOLD_EXTENSION` after them, for a case that
 * holds the startup), the controller's environment (LEGION_CONTROLLER, its capability file, its
 * start message, the daemon, Envoy and its NATS server) and `args` (`CONTROLLER_ARGS` unless a
 * case drops the start word), against the controller's stand-in (`serveController`) with `hooks`.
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

  const terminal = spawnInteractive(
    binary,
    {
      extensions: [
        ...CONTROLLER_EXTENSIONS,
        ...(hooks.startupHold === undefined ? [] : [startupHold]),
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
        LEGION_CONTROLLER_START_MESSAGE: START_MESSAGE,
        ENVOY_URL: base,
        ENVOY_NATS_URL: nats,
        LEGION_TEST_STARTUP_HOLD_URL: `${base}${STARTUP_HOLD_ROUTE}`,
        ...(launch.roleClaimRetryFirstDelayMs === undefined
          ? {}
          : {
              LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS: String(launch.roleClaimRetryFirstDelayMs),
            }),
      },
      args,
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
  /** Answers one RPC `get_state`, which Oh My Pi reads only once its startup is over. */
  state(): Promise<z.infer<typeof RpcStateSchema>>;
  /** Sends one RPC `abort`, as the terminal's Esc does, and resolves on its answer. */
  abort(): Promise<void>;
  /** Sends one RPC `compact`, Oh My Pi's own compaction, and resolves on its answer's data. */
  compact(): Promise<unknown>;
  /** Sends the proof observer's `/controller-proof-flush` and resolves once its result completed. */
  flush(): Promise<void>;
  /** Every `extension_error` frame Oh My Pi printed, in every life. */
  readonly extensionErrors: readonly object[];
  /**
   * Kills Oh My Pi with SIGKILL, as a process dies, and launches it again as before, against the
   * same stand-in and in the same scratch root, with `args` after its flags (`--resume <id>`
   * resumes the session the transcript under `sessions` names; none starts a new session).
   * `options.stopped` runs once the killed process has exited, before the next starts, and
   * `options.environment` goes over the launch's own for the next life.
   */
  restart(
    args?: readonly string[],
    options?: {
      readonly environment?: Readonly<Record<string, string>>;
      readonly stopped?: (paths: {
        readonly root: string;
        readonly home: string;
        readonly state: string;
      }) => Promise<void>;
    }
  ): Promise<void>;
  /** The one transcript's lines, raw; none until Oh My Pi writes the file. */
  transcriptLines(): Promise<string[]>;
  /** Waits through the shared wait until `probe` returns a value, failing at the row's deadline
   * or when omp exits. */
  until<T>(what: string, probe: () => T | undefined | Promise<T | undefined>): Promise<T>;
}

/**
 * Starts the controller as the daemon launches it (`controller: daemon`): `omp --mode rpc` with
 * both extensions and the pod's environment — its boot token's file in place of a capability, the
 * project's Slack channels (none unless `launch` names them), and no
 * LEGION_CONTROLLER_START_MESSAGE, since the daemon delivers the start message itself once the
 * controller reports ready — against the controller's stand-in (`serveController`), which answers
 * the daemon's state while the daemon holds the controller's claim (state-controller-claim.json,
 * which internal/daemon's composition test writes), with `hooks`. `launch.heartbeatMs` is Envoy's registration heartbeat
 * (ENVOY_HEARTBEAT_MS, 90 s by default), which a case that watches a pass shortens.
 */
async function startDaemonController(
  fixture: ControllerFixture,
  hooks: StandinHooks,
  launch: {
    readonly slackChannels?: readonly string[];
    readonly heartbeatMs?: number;
    readonly stuckToolDeadlineMs?: number;
    /** Extensions loaded after both plugins. */
    readonly extensions?: readonly string[];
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
  let extensions = [...CONTROLLER_EXTENSIONS, ...(launch.extensions ?? [])];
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
    extensions = [...extensions, tool];
  }

  const environment = (await launch.environment?.(base)) ?? {};
  // PromiseWithResolvers is ES2024's, past this package's lib; this names the same value's type.
  const responses = new Map<
    string,
    ReturnType<typeof Promise.withResolvers<Record<string, unknown>>>
  >();
  const extensionErrors: object[] = [];
  // One life of the process: its RPC stream, and the error its stream closed on. A restart
  // replaces it, so the stream of the process the restart killed fails no later wait.
  const spawn = (
    args: readonly string[],
    overrides: Readonly<Record<string, string>> = {}
  ): { readonly rpc: Rpc; readonly closed: { error?: unknown } } => {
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
          ...overrides,
        },
        args,
        onFrame: (frame) => {
          if ("type" in frame && frame.type === "extension_error") extensionErrors.push(frame);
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
  let life = spawn([]);

  const assertNoExtensionErrors = async (): Promise<void> => {
    if (extensionErrors.length === 0) return;
    await recordProof({
      when: "the actual host reported extension_error",
      frames: extensionErrors,
    });
    throw new Error(`an actual extension failed: ${JSON.stringify(extensionErrors)}`);
  };

  const waitFor = async <T>(
    what: string,
    probe: () => T | undefined | Promise<T | undefined>
  ): Promise<T> => {
    const answered = await until(what, async () => {
      await assertNoExtensionErrors();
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
    await assertNoExtensionErrors();
    if (response.success !== true) {
      throw new Error(`omp refused ${String(body.type)}: ${JSON.stringify(response)}`);
    }
    return response;
  };

  let taken = 0;
  return {
    turns,
    extensionErrors,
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
    async compact() {
      return (await command({ type: "compact" })).data;
    },
    async flush() {
      const result = await life.rpc.prompt("/controller-proof-flush");
      await assertNoExtensionErrors();
      if (result.type !== "prompt_result" || result.status !== "completed") {
        throw new Error(`the actual host did not flush the proof: ${JSON.stringify(result)}`);
      }
    },
    async restart(args = [], options = {}) {
      const { rpc } = life;
      process.kill(rpc.pid, "SIGKILL");
      await rpc.exited;
      await options.stopped?.({ root, home, state });
      life = spawn(args, options.environment);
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

/** A card the case published on the controller role's lane: its text, and the frame it went in. */
interface Card {
  readonly summary: string;
  readonly frame: Uint8Array;
}

/** A card in flight: the card, and the server's acknowledgement that it took the frame. */
interface SentCard {
  readonly card: Card;
  readonly taken: Promise<unknown>;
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

/**
 * What reaches a controller session over the real NATS server. A session takes its messages from
 * its own consumer and from nothing else (INFRA-771), so every frame here goes where the Envoy
 * listener's relay would send it: the session's deliver subject
 * (`notifications.envoy.deliver.<session>`), under the headers that name the subject the stream
 * stored it on. A card is the listener's forward of a role-lane message to the session's agent
 * subject; a notice is what a daemon of an earlier release posts on the controller topic, in the
 * envelope the listener's publish route builds (`MessageEnvelope`,
 * packages/envoy/internal/contracts/message_envelope.go), and only a session holding that
 * project's controller role registers that topic, so only its consumer carries a notice (a current
 * daemon's controller-notice executor, packages/daemon/internal/daemon/outbox.go
 * `controllerNotice`, posts it on the controller's role topic instead); a mention is what Envoy's
 * Slack webhook publishes for an app mention in a channel, which only that controller's launch
 * names.
 */
interface ControllerInbound {
  /**
   * Relays one card to session `sid` and returns it with the session's answer that it took the
   * frame: the forwarded envelope keeps the role topic, and the frame travels the session's
   * deliver subject, which it answers `received` on as it decodes it.
   */
  card(sid: string, label: string): SentCard;
  /**
   * Relays `card`'s frame to `sid` again, as the listener redelivers a frame, and resolves once
   * the session has taken the repeat. The session delivers a repeat nowhere (its dedupe), so this
   * adds no message: it only puts another frame behind the ones relayed before it, which the
   * session takes in that order.
   */
  repeat(sid: string, card: Card): Promise<unknown>;
  /**
   * The controller topic of the project, where a daemon of an earlier release posts its controller
   * notices (a current daemon posts them on the controller's role topic): the topic this inbound
   * relays a notice on and a case derives from.
   */
  readonly noticeSubject: string;
  /**
   * Relays one triage notice on the controller topic to session `sid`, as a daemon of an earlier
   * release posts it there, and returns its summary (`triage on <issue>`, the daemon's
   * `noticeSummary`), whose issue key no other notice shares. The session receives it only while
   * its registration carries that lane, which its controller role is what allows.
   */
  notice(sid: string): string;
  /**
   * The first refusal of a notice this inbound relayed and nobody awaited, for the stand-in's
   * `fault` hook, so a notice that never reached its session ends the case's next wait by name.
   */
  fault(): Error | undefined;
  /** The same notice, stored and not relayed: the stream holds it until `deliver`. */
  storeNotice(): StoredMessage;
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
  // The first refusal of a notice nobody awaits, which `fault` hands to every wait of the case.
  let noticeFault: Error | undefined;
  const connection = await connect({ servers: nats });
  cleanup.push(() => connection.close());
  // No stream another suite left on this server may answer the frames
  // (`deleteRelayCapturingStreams`).
  await deleteRelayCapturingStreams(connection);
  const codec = StringCodec();
  const noticeSubject = legionControllerNoticeSubject(PROJECT);
  // The stream's sequence: one stream for the whole case, so every frame of it is ordered by the
  // sequence it was stored at, and a frame the session has written already is recognised by it.
  let sequence = 0;
  /** The sequence the stream stores the next message at. */
  const nextSequence = (): number => {
    sequence += 1;
    return sequence;
  };
  /**
   * One relay frame, as the harness sends it (`sendRelayFrame`). A frame with no stamp of its
   * own is stored as it is relayed, at the sequence after the last.
   */
  const relay = (
    sid: string,
    subject: string,
    payload: Uint8Array,
    stamp: { readonly seq: number; readonly storedAt: string; readonly delivered: number } = {
      seq: nextSequence(),
      storedAt: new Date().toISOString(),
      delivered: 1,
    }
  ): Promise<unknown> =>
    sendRelayFrame({
      connection,
      newHeaders: natsHeaders,
      sessionID: sid,
      subject,
      payload,
      ...stamp,
    });
  /** One message the stream stores now on `subject`, its envelope's summary and topic set. */
  const store = (
    subject: string,
    summary: string,
    envelope: Record<string, unknown>
  ): StoredMessage => {
    const stored = { seq: nextSequence(), storedAt: new Date().toISOString() };
    const frame = codec.encode(
      JSON.stringify({ ...envelope, topic: subject, payload_summary: summary })
    );
    return {
      summary,
      deliver: (sid, delivered = 1) => relay(sid, subject, frame, { ...stored, delivered }),
    };
  };
  const storeNotice = (): StoredMessage =>
    store(noticeSubject, `triage on LEGION-${100_000 + Math.floor(Math.random() * 900_000)}`, {
      event_id: randomUUID(),
      // The daemon names no source, so the listener's default.
      source: "agent",
      source_event_id: randomUUID(),
      dedupe_key: `legion-outbox:${randomUUID()}`,
      issued_at: Date.now(),
      payload: JSON.stringify({ kind: "triage" }),
      trace_id: randomUUID(),
    });
  const storeMention = (channel: string): StoredMessage =>
    store(
      `notifications.slack.${SLACK_TEAM}.${channel}.mention`,
      `@controller MENTION-${randomUUID().slice(0, 8)}`,
      {
        event_id: randomUUID(),
        source: "slack",
        source_event_id: `slack-${randomUUID()}`,
        dedupe_key: `slack:${randomUUID()}`,
        issued_at: Date.now(),
        trace_id: randomUUID(),
      }
    );
  return {
    noticeSubject,
    card(sid, label) {
      const summary = `CARD-${label}-${randomUUID().slice(0, 8)}`;
      const key = `${label}-${randomUUID()}`;
      const minted = createHash("sha256").update(key).digest("hex").slice(0, 32);
      const frame = codec.encode(
        JSON.stringify({
          event_id: `evt-${key}`,
          source: "envoy",
          source_event_id: `source-${key}`,
          topic: `${ROLE_TOPIC_PREFIX}${controllerToken(PROJECT)}`,
          dedupe_key: `envoy.role.forward.publish.${minted}`,
          issued_at: Date.now(),
          payload_summary: summary,
          trace_id: `trace-${key}`,
        })
      );
      return {
        card: { summary, frame },
        taken: relay(sid, `notifications.agent.${sid}`, frame),
      };
    },
    repeat: (sid, card) => relay(sid, `notifications.agent.${sid}`, card.frame),
    notice(sid) {
      const message = storeNotice();
      // The arm decides what this delivery is, and nothing awaits it: its refusal goes into the
      // fault box, which every wait of the case reads on its next poll, so a notice that never
      // reached the session ends the case by name rather than at the case's own bound.
      //
      //   - no arm: the notice as it ships, relayed to the session itself.
      //   - undecodable: delivered 0, which no session can decode, so it answers `done` first
      //     and the relay refuses that word at once.
      //   - unheld: relayed to a session id nobody holds, so the server answers no responders and
      //     the relay refuses it at the row's deadline, naming that cause.
      const delivery =
        noticeArm === "undecodable"
          ? message.deliver(sid, 0)
          : noticeArm === "unheld"
            ? message.deliver(`${sid}-unheld`)
            : message.deliver(sid);
      void delivery.catch((error: unknown) => {
        noticeFault ??= new Error(
          `the notice ${message.summary} never reached ${sid}: ${String(error)}`
        );
      });
      return message.summary;
    },
    fault: () => noticeFault,
    storeNotice,
    storeMention,
  };
}

/**
 * Answers each model request `session` makes from the one at `from` on with "Turn answered." (a
 * new session's start turn, the turn a message or a card starts), until `done` answers a value.
 * Resolves with that value and the index of the first request it did not answer.
 */
async function answerTurnsUntil<T>(
  session: DaemonController,
  from: number,
  what: string,
  done: () => T | undefined | Promise<T | undefined>
): Promise<{ readonly value: T; readonly next: number }> {
  let next = from;
  for (;;) {
    const step = await session.until(
      what,
      async (): Promise<{ readonly value: T } | { readonly turn: Turn } | undefined> => {
        const value = await done();
        if (value !== undefined) return { value };
        const turn = session.turns[next];
        return turn === undefined ? undefined : { turn };
      }
    );
    if ("value" in step) return { value: step.value, next };
    next += 1;
    step.turn.reply("Turn answered.");
  }
}

/** Answers each model request from `from`, the first one not answered yet, until one request of
 *  the session carries `words`, then each until the session settles. */
async function answerUntilWordsReachTheModel(
  session: DaemonController,
  from: number,
  words: string
): Promise<void> {
  const reached = await answerTurnsUntil(
    session,
    from,
    "the person's words to reach the model",
    () =>
      session.turns.some((turn) => conversation(turn.request).includes(words)) ? true : undefined
  );
  await answerTurnsUntil(session, reached.next, "the session to settle", async () =>
    (await session.state()).isSettled ? true : undefined
  );
}

/**
 * Appends `entry`, with the time it was written, as one JSON line to the file
 * LEGION_TEST_CONTROLLER_REREAD_RECORD names, which a person sets by hand to keep what the case
 * read (nothing in CI or in this repository sets it); nothing where it is unset.
 */
async function recordProof(entry: Readonly<Record<string, unknown>>): Promise<void> {
  const file = process.env.LEGION_TEST_CONTROLLER_REREAD_RECORD;
  if (file === undefined || file === "") return;
  await appendFile(file, `${JSON.stringify({ at: new Date().toISOString(), ...entry })}\n`);
}

export type { ControllerFixture, ControllerSession, DaemonController, FixtureArgs, StandinHooks };
export {
  answerTurnsUntil,
  answerUntilWordsReachTheModel,
  BUSY,
  BUSY_FIRST_DELAY_MS,
  COLD_PANE_GUARD_MS,
  CONTROLLER_ARGS,
  CONTROLLER_EXTENSIONS,
  conversation,
  createControllerFixture,
  isSettledOn,
  MessageEntrySchema,
  newHold,
  PROJECT,
  recordProof,
  SLACK_CHANNEL,
  START_COMMAND,
  START_MESSAGE,
  START_MESSAGE_JSON,
  settledOn,
  startDaemonController,
  ToolListSchema,
  WAKE_ONE,
  WAKE_TEXT,
};
