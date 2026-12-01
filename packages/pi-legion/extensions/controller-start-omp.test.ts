import { afterEach, expect, test } from "bun:test";
import { createHash, randomUUID } from "node:crypto";
import { appendFile, mkdir, readdir, readFile, writeFile } from "node:fs/promises";
import { createServer, request as httpRequest } from "node:http";
import type { Socket } from "node:net";
import * as path from "node:path";
import {
  controllerToken,
  githubDefaultBranchWorkflowSubject,
  LISTENER_CALL_ATTEMPTS,
  legionControllerNoticeSubject,
  ROLE_TOPIC_PREFIX,
  slackMentionTopic,
} from "@legion/contracts";
import { daemonContract } from "@legion/contracts/daemon-contract";
import { LegionHealthResponse } from "@legion/contracts/legion-api";
import { deliverSubject, RelayHeader } from "@legion/envoy-client/consumer-delivery";
import { projectRefusal } from "@legion/envoy-client/test/subscribe-answer";
import { CONTROLLER_REQUEST_ENTRY } from "@legion/pi-shared/controller-requests";
import {
  type Block,
  type Cleanup,
  deleteRelayCapturingStreams,
  deliveryFor,
  type Interactive,
  messageStream,
  newestMessage,
  ompNatsGuard,
  ompRoot,
  type RelayConnection,
  type Request,
  type Rpc,
  relayFirstAnswers,
  sendRelayFrame,
  serveStandin,
  spawnInteractive,
  spawnRpc,
  STANDIN_STREAM_ID,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import {
  completeLines,
  endsWhole,
  type Writer,
  writtenLines,
} from "@legion/test-fixtures/transcript-lines";
import { settled, span, until } from "@legion/test-fixtures/wait";
import {
  connect,
  type JetStreamManager,
  type Msg,
  headers as natsHeaders,
  StringCodec,
} from "nats";
import { z } from "zod";
import {
  type DispatchCliDirectories,
  type DispatchCliLive,
  dispatchCliLive,
  useDispatchCliDirectories,
} from "@legion/envoy-client/test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "@legion/envoy-client/test/dispatch-stack";
import pkg from "../package.json";
import { REQUEST_LIST_SLUG, RESTORED_MARKER } from "../src/controller-request-list";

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
// Actions, where the pi-legion job supplies both (`ompNatsGuard`).
const { skip, setup, onActions } = ompNatsGuard();
/** The NATS server alone, for the one case below that needs no Oh My Pi binary. */
const natsUrl = process.env.LEGION_TEST_NATS_URL;

/**
 * The start message `legion controller start` hands the controller as
 * LEGION_CONTROLLER_START_MESSAGE: daemon.ControllerStartMessage in
 * packages/daemon/internal/daemon/controller.go, copied literally.
 */
const START_MESSAGE =
  'Legion controller start: follow skill://legion-controller\'s start procedure now ("What happened before you started"), then end the turn.';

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
  path.resolve(import.meta.dir, "legion.ts"),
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

// Each case that starts Oh My Pi waits through its startup, which loads both extensions before
// `/legion-controller-start` runs and took about 27 s of wall time (9 s of CPU) in a slow but
// normal pod, so it needs more than Bun's 5000 ms default in every mode: `bun run test`'s workers
// declare 300000 ms (`test-timeout-preload.ts`), but a run of this file alone takes no worker and
// keeps 5000 ms. Each such case therefore takes a guard of its own, as the cases of
// `legion-stall-watchdog-omp.test.ts` do: the case calls `useRowGuard` for the shared wait's
// deadline and passes the same value as `test`'s third argument for Bun's row kill, and the
// afterEach, whose cleanup kills a real Oh My Pi, passes it as its own hook timeout.
const COLD_PANE_GUARD_MS = 300_000;

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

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
  /** pi-envoy's own record of the startup phase (`CardWakeStep`, packages/pi-envoy/src/
   *  card-wake.ts, written to ENVOY_CARD_WAKE_RECORD_FILE), in the order it wrote it. */
  cardWakeSteps(): Promise<z.infer<typeof CardWakeStepSchema>[]>;
}

/** One line of pi-envoy's record of the startup phase (`CardWakeStep`, pi-envoy's
 *  src/card-wake.ts): a check the start-turn mark held, with the delay it reads the mark again
 *  after and the moment the decision read; a check an unseen startup card held back, with the
 *  delay to that card's cap, the moment the decision read and the card's send; the wake a check
 *  sent. */
const CardWakeStepSchema = z.union([
  z.object({ heldFor: z.number(), at: z.number() }),
  z.object({ unseenFor: z.number(), at: z.number(), sentAt: z.number() }),
  z.object({ woke: z.number() }),
]);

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
   * undefined leaves the route to the stand-in. The request-list case serves here the two routes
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
  stateFixture: string,
  hooks: StandinHooks
): Promise<ControllerStandin> {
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
 */
async function startController(
  hooks: StandinHooks = {},
  args: readonly string[] = CONTROLLER_ARGS
): Promise<ControllerSession> {
  const { binary, nats, root, home, workspace, sessions, state, base, turns } =
    await serveController("state.json", hooks);
  const secretFile = path.join(root, "controller-secret");
  // Random, as the daemon's capability is: the controller holds it, and every line it prints is
  // scrubbed of it (`@legion/contracts/held-secrets`), so one spelled from words would take those
  // words out of the refusal the operator reads ("invalid controller capability").
  await writeFile(secretFile, `${fixtureSecret("ctl")}\n`, { mode: 0o600 });
  const startupHold = path.join(root, "startup-hold.ts");
  // pi-envoy's record of its startup phase (`ENVOY_CARD_WAKE_RECORD_FILE`), which no deployment sets.
  const cardWakeRecord = path.join(root, "card-wake-record.jsonl");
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
        ENVOY_CARD_WAKE_RECORD_FILE: cardWakeRecord,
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
    async cardWakeSteps() {
      const written = await readFile(cardWakeRecord, "utf8").catch(() => "");
      return written
        .split("\n")
        .filter((line) => line !== "")
        .map((line) => CardWakeStepSchema.parse(JSON.parse(line)));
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
  /**
   * Kills Oh My Pi with SIGKILL, as a process dies, and launches it again as before, against the
   * same stand-in and in the same scratch root, with `args` after its flags (`--resume <id>`
   * resumes the session the transcript under `sessions` names; none starts a new session).
   */
  restart(args?: readonly string[]): Promise<void>;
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
  const { binary, nats, root, home, workspace, sessions, state, base, turns } =
    await serveController("state-controller-claim.json", hooks);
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
  const responses = new Map<string, PromiseWithResolvers<Record<string, unknown>>>();
  // One life of the process: its RPC stream, and the error its stream closed on. A restart
  // replaces it, so the stream of the process the restart killed fails no later wait.
  const spawn = (
    args: readonly string[]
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
        args,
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
  let life = spawn([]);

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
    async compact() {
      return (await command({ type: "compact" })).data;
    },
    async restart(args = []) {
      const { rpc } = life;
      process.kill(rpc.pid, "SIGKILL");
      await rpc.exited;
      life = spawn(args);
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
  /**
   * One completed run of a workflow, stored and not relayed, on `subject`, the default-branch
   * topic Envoy publishes such a run's copy on (`githubDefaultBranchWorkflowSubject`), which names
   * the run's event last.
   */
  storeWorkflowRun(subject: string): StoredMessage;
}

async function controllerInbound(nats: string): Promise<ControllerInbound> {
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
  const storeWorkflowRun = (subject: string): StoredMessage =>
    store(subject, `workflow run RUN-${randomUUID().slice(0, 8)} completed: failure`, {
      event_id: randomUUID(),
      source: "github",
      source_event_id: `github-${randomUUID()}`,
      dedupe_key: `github:workflow_run:${randomUUID()}`,
      issued_at: Date.now(),
      payload: JSON.stringify({
        conclusion: "failure",
        event: subject.split(".").at(-1),
        branch: "main",
      }),
      trace_id: randomUUID(),
    });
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
    storeWorkflowRun,
  };
}

// The control for every `await taken` above: that promise is what a case reads as "the session
// took the frame", so it has to resolve when a session takes the frame and fail, by its own
// cause, every way a session takes none. One half per row of `relayFirstAnswers`
// (packages/pi-shared/test/omp-harness.ts), which is where those meanings are written, read from
// the table itself so a word the protocol gains gets its half the moment it gains a row, and
// three more halves beside them -
//
//   - `received`, the one row that takes: the send resolves with that word.
//   - every other row - `progress`, `done` and `nak` today - each refused by name with its own
//     meaning out of the table.
//   - a word the table does not hold, refused for being in none of its rows, so a word nobody
//     has met yet is not read as a take by default.
//   - an id nothing subscribes, where the server answers 503 no responders.
//   - a session that takes the frame and never answers, where the send's request is still out
//     when its deadline comes.
//
// The last two are held to their own cause, since the relay names both in the same words and
// carries the cause it last met: a half pointed at the wrong subject - main's
// `notifications.agent.<sid>`, where no session listens for a frame - reads as the no-responders
// half and is caught rather than passing as the silent half. Neither ends before the send's
// deadline, so each is sent from a process of its own (`sentAlone`) whose deadline is a few
// seconds off rather than at this row's guard. That process sends the frame twice: once on the
// row's deadline, the path every send of this file takes, and once on a bound of its own
// (`withinMs`, `sendRelayFrameWithin`), the path the Envoy card rows and the background subagent
// row send on, which names the cause the last of its one-second requests met: the server's 503
// for the id nobody holds, nats.js's TIMEOUT for the session that never answers. The case needs
// the NATS server and not the binary, so it runs wherever one is configured. Its guard holds
// those two processes, each a Bun start and a connect before its two sends of a few seconds, so
// it takes one of its own, past Bun's 5000 ms default: `useRowGuard` for the shared wait's
// deadline and the same value as `test`'s third argument.
/** How far off the deadline of each send of the process `sentAlone` sends from lies. */
const ALONE_SEND_MS = 3_000;
const RELAY_ROW_GUARD_MS = ALONE_SEND_MS * 4 + 60_000;
test.skipIf(natsUrl === undefined && !onActions)(
  "a relay frame is answered by the session that takes it, and refused by its own cause when none does",
  async () => {
    useRowGuard(RELAY_ROW_GUARD_MS);
    const connection = await connect({ servers: natsUrl ?? "" });
    cleanup.push(() => connection.close());
    // Every half below turns on who answers a relay subject, so none may be a stream that
    // another suite left on this server (`deleteRelayCapturingStreams`).
    await deleteRelayCapturingStreams(connection);
    const codec = StringCodec();
    const subject = `${ROLE_TOPIC_PREFIX}${controllerToken(PROJECT)}`;
    const send = (sid: string) =>
      sendRelayFrame({
        connection,
        newHeaders: natsHeaders,
        sessionID: sid,
        subject,
        payload: codec.encode(JSON.stringify({ event_id: `evt-${randomUUID()}` })),
        seq: 1,
        storedAt: new Date().toISOString(),
        delivered: 1,
      });
    /**
     * The same send to `sid`, made by a process of its own, twice: what the send on the deadline
     * ended with, then what the send on a bound of its own (`withinMs`) ended with. That process
     * is no `bun test`, so it waits by LEGION_PROOF_DEADLINE_MS (`@legion/test-fixtures/wait`),
     * which it sets `ALONE_SEND_MS` off once it has connected and again before the second send,
     * which takes what is left of that deadline as its bound, as the card rows do: a loaded
     * machine's slow start of the process then spends none of a send's own time, so the
     * no-responders half meets its 503 inside it.
     */
    const sentAlone = async (sid: string): Promise<string[]> => {
      const driver = Bun.spawn(
        [
          process.execPath,
          "-e",
          `import { sendRelayFrame } from "@legion/pi-shared/test/omp-harness";
import { timeLeft } from "@legion/test-fixtures/wait";
import { connect, headers, StringCodec } from "nats";
const connection = await connect({ servers: ${JSON.stringify(natsUrl)} });
const send = (bound) =>
  sendRelayFrame({
    connection,
    newHeaders: headers,
    sessionID: ${JSON.stringify(sid)},
    subject: ${JSON.stringify(subject)},
    payload: StringCodec().encode(JSON.stringify({ event_id: "evt-alone" })),
    seq: 1,
    storedAt: new Date().toISOString(),
    delivered: 1,
    ...bound,
  }).then(String, String).then((outcome) => outcome.replaceAll("\\n", " "));
process.env.LEGION_PROOF_DEADLINE_MS = String(Date.now() + ${ALONE_SEND_MS});
console.log(await send({}));
process.env.LEGION_PROOF_DEADLINE_MS = String(Date.now() + ${ALONE_SEND_MS});
console.log(await send({ withinMs: Math.floor(timeLeft()) }));
await connection.close();`,
        ],
        {
          cwd: import.meta.dir,
          env: { ...process.env },
          stdout: "pipe",
        }
      );
      const [printed] = await settled(
        `the sends to ${sid} from a process of its own`,
        Promise.all([new Response(driver.stdout).text(), driver.exited])
      );
      return printed.trim().split("\n");
    };

    // One session on its own deliver subject, answering each frame as the half wants: the word it
    // writes, on its own connection as a session answers, or nothing at all for the half whose
    // session takes the frame and never answers. A listener's connection probe on that subject
    // (`RelayHeader.probe`) is no frame: it is answered `done`, as a session's consumer delivery
    // answers it before it decodes anything, and reaches no half.
    const listens = async (sid: string, answer: (frame: Msg) => void): Promise<void> => {
      const session = await connect({ servers: natsUrl ?? "" });
      cleanup.push(() => session.close());
      const frames = session.subscribe(deliverSubject(sid));
      void (async () => {
        for await (const message of frames) {
          if (message.headers?.get(RelayHeader.probe) === "1") {
            if (message.reply) message.respond(codec.encode("done"));
            continue;
          }
          answer(message);
        }
      })();
      await session.flush();
    };
    const answers = (sid: string, word: string): Promise<void> =>
      listens(sid, (frame) => frame.respond(codec.encode(word)));

    // A session takes the frame on its own deliver subject and answers it as a session does, so
    // this half is what `await taken` means everywhere else in this file, and the word itself is
    // read rather than the fact that a reply came.
    const heard = `heard-${randomUUID()}`;
    await answers(heard, "received");
    expect(await send(heard)).toBe("received");

    // Every row of `relayFirstAnswers` that is no take, read from the table rather than from a
    // list of its own, so a word the protocol gains gets a half here the moment it gains a row;
    // then a word outside the table, which is refused for being in none of its rows.
    for (const [word, { takes, means }] of Object.entries(relayFirstAnswers)) {
      if (takes) continue;
      const sid = `refusing-${randomUUID()}`;
      await answers(sid, word);
      await expect(send(sid)).rejects.toThrow(
        `${sid} answered ${JSON.stringify(word)} on ${ROLE_TOPIC_PREFIX}${controllerToken(PROJECT)}: ${means}, so it took no frame`
      );
    }
    const babbling = `babbling-${randomUUID()}`;
    await answers(babbling, "sure thing");
    await expect(send(babbling)).rejects.toThrow(
      `${babbling} answered "sure thing" on ${ROLE_TOPIC_PREFIX}${controllerToken(PROJECT)}: a word the relay protocol does not hold, so it took no frame`
    );

    // The send on the deadline names the subject and its cause with no bound of its own between
    // them (`took no relay frame on <subject>: <cause>`), which only the catch of its wait's
    // deadline writes; the send on a bound of its own names that bound (`within <n> ms`).
    const unheard = `nobody-${randomUUID()}`;
    const [unheardOutcome, unheardBounded] = await sentAlone(unheard);
    expect(unheardOutcome).toMatch(new RegExp(`${unheard} took no relay frame on \\S+: .*503`));
    expect(unheardBounded).toMatch(
      new RegExp(`${unheard} took no relay frame .* within \\d+ ms: .*503`)
    );

    const sid = `silent-${randomUUID()}`;
    // Taken and never answered: the send's one request is still out when its deadline comes.
    await listens(sid, () => undefined);
    const [silentOutcome, silentBounded] = await sentAlone(sid);
    expect(silentOutcome).toMatch(
      new RegExp(`${sid} took no relay frame on \\S+: .*still unanswered`)
    );
    // A session that never subscribed is the unheard half above, whose send meets a 503: the
    // cause text names that error beside "still unanswered" when an earlier request met it, so
    // the silent half refuses it, and holds that the one request out was taken.
    expect(silentOutcome).not.toMatch(/503|no responders/i);
    // On a bound of its own each request waits a second, so the cause the last one met is
    // nats.js's own timeout, and never a 503.
    expect(silentBounded).toMatch(
      new RegExp(`${sid} took no relay frame .* within \\d+ ms: .*TIMEOUT`)
    );
    expect(silentBounded).not.toMatch(/503|no responders/i);
  },
  RELAY_ROW_GUARD_MS
);

/**
 * Whether the NATS server LEGION_TEST_NATS_URL names runs JetStream, which the two cases below need
 * to make a stream. CI's pi-legion job runs nats:2.10 with no JetStream, where no stream can capture
 * a relay subject and `deleteRelayCapturingStreams` deletes nothing (the relay case above runs that
 * path there); a pod's `nats-server -js` runs them.
 */
const natsJetStream =
  natsUrl === undefined
    ? false
    : await (async (): Promise<boolean> => {
        const probe = await connect({ servers: natsUrl });
        try {
          await probe.jetstreamManager();
          return true;
        } catch (error) {
          // nats.js answers a server with no JetStream with the code "503".
          if (error instanceof Error && "code" in error && error.code === "503") return false;
          throw error;
        } finally {
          await probe.close();
        }
      })();

/**
 * A stream of the case's own on one relay subject of its own, which `deleteRelayCapturingStreams`
 * lists as it lists ENVOY_NOTIFICATIONS (its filter is `deliverSubject("*")`), and which takes no
 * frame of any other case: a stream on all of `notifications.>` would answer the frames of the
 * files pi-legion's `bun test --parallel` runs beside this one, which is the failure the helper is
 * for. Deleted when the case ends, a delete that finds it gone included.
 */
function ownRelayStream(
  manager: JetStreamManager,
  label: string
): { readonly name: string; readonly subjects: string[] } {
  const id = randomUUID();
  const stream = { name: `${label}_${id}`, subjects: [deliverSubject(`${label}-${id}`)] };
  cleanup.push(() => deleteIfThere(manager, stream.name));
  return stream;
}

/** Deletes `name` if the server holds it, so the case leaves none. */
async function deleteIfThere(manager: JetStreamManager, name: string): Promise<void> {
  await manager.streams.delete(name).catch((error: unknown) => {
    if (!(error instanceof Error && error.message.includes("stream not found"))) throw error;
  });
}

/** How often each case below makes its interleaving again before it says the interleaving never
 * happened. Another case's call of the helper on the same server can take the stream first, which
 * is no interleaving of this case's own; nothing else makes one try differ from the next. */
const OWN_STREAM_TRIES = 5;

// pi-legion's `bun test --parallel` runs files side by side, so two cases can call
// `deleteRelayCapturingStreams` at once on a server that holds a stream capturing a relay subject.
// Both list it, the first delete takes it, and the second is answered "stream not found". The case
// makes that interleaving rather than waiting for it to happen: each call's first list is answered
// only once both calls have theirs. It holds that both calls go on, and that the stream is gone,
// once the two deletes of it were answered one taken and one "stream not found", which is the
// interleaving made.
test.skipIf(!natsJetStream)(
  "two cases that delete the same stream on the relay subjects at once both go on, and none is left",
  async () => {
    const connection = await connect({ servers: natsUrl ?? "" });
    cleanup.push(() => connection.close());
    const manager = await connection.jetstreamManager();
    const stream = ownRelayStream(manager, "TWO_CALLS");
    for (let attempt = 1; ; attempt += 1) {
      // A stream another suite left on all of `notifications.>` would refuse this one as an
      // overlap, and so would this case's own from a try before, so each try starts with none.
      await deleteRelayCapturingStreams(connection);
      await manager.streams.add(stream);
      const listed = Promise.withResolvers<void>();
      let lists = 0;
      const deletes: string[] = [];
      const holding = (): RelayConnection => {
        let first = true;
        return {
          async request(subject, payload, options) {
            let reply: { readonly data: Uint8Array };
            try {
              // The helper's requests carry no header set.
              reply = await connection.request(subject, payload, {
                timeout: options?.timeout ?? 5_000,
              });
            } catch (error) {
              // A call that fails before its list must not hold the other call's list forever.
              listed.resolve();
              throw error;
            }
            if (subject === "$JS.API.STREAM.NAMES" && first) {
              first = false;
              lists += 1;
              if (lists === 2) listed.resolve();
              await listed.promise;
            }
            if (subject === `$JS.API.STREAM.DELETE.${stream.name}`) {
              deletes.push(new TextDecoder().decode(reply.data));
            }
            return reply;
          },
        };
      };
      const both = await Promise.all([
        deleteRelayCapturingStreams(holding()),
        deleteRelayCapturingStreams(holding()),
      ]);
      const taken = deletes.filter((answer) => answer.includes('"success":true')).length;
      const gone = deletes.filter((answer) => answer.includes('"err_code":10059')).length;
      if (taken === 1 && gone === 1) {
        expect(both.map((found) => found.includes(stream.name))).toEqual([true, true]);
        break;
      }
      if (attempt === OWN_STREAM_TRIES) {
        throw new Error(
          `in ${OWN_STREAM_TRIES} tries the two calls' deletes of ${stream.name} were never answered one taken and one "stream not found" (last: ${JSON.stringify(deletes)}), so the interleaving this case is for never happened`
        );
      }
    }
    const left: string[] = [];
    for await (const name of manager.streams.names(stream.subjects[0])) left.push(name);
    expect(left).toEqual([]);
  },
  60_000
);

// The control of the case above: a stream that captures a relay subject and is there after the
// deletes fails the call, by name, however its delete was answered. The stream is made again as
// soon as its delete is answered, before the call lists the streams again.
test.skipIf(!natsJetStream)(
  "a stream on the relay subjects made again after its delete fails the call, naming it",
  async () => {
    const connection = await connect({ servers: natsUrl ?? "" });
    cleanup.push(() => connection.close());
    const manager = await connection.jetstreamManager();
    const stream = ownRelayStream(manager, "REMADE");
    for (let attempt = 1; ; attempt += 1) {
      // A stream another suite left on all of `notifications.>` would refuse this one as an
      // overlap, and so would this case's own from a try before, so each try starts with none.
      await deleteRelayCapturingStreams(connection);
      await manager.streams.add(stream);
      let remade = false;
      const remaking: RelayConnection = {
        async request(subject, payload, options) {
          const reply = await connection.request(subject, payload, {
            timeout: options?.timeout ?? 5_000,
          });
          if (subject === `$JS.API.STREAM.DELETE.${stream.name}` && !remade) {
            remade = true;
            await manager.streams.add(stream);
          }
          return reply;
        },
      };
      const outcome = await deleteRelayCapturingStreams(remaking).then(
        (found) => `went on, having found ${JSON.stringify(found)}`,
        (error: unknown) => String(error)
      );
      if (
        /the NATS server still holds streams that capture a relay subject: /.test(outcome) &&
        outcome.includes(stream.name)
      ) {
        break;
      }
      if (attempt === OWN_STREAM_TRIES) {
        throw new Error(
          `in ${OWN_STREAM_TRIES} tries the call never failed on ${stream.name} made again after its delete${remade ? "" : " (the last try never deleted it)"}: ${outcome}`
        );
      }
    }
  },
  60_000
);

test.skipIf(skip)(
  "the start turn runs after startup and the TUI shows it",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const session = await startController();
    const start = await session.nextTurn("the start turn's model request");
    await session.shows(
      "the start message and the busy row on screen while the start turn's request is held",
      START_MESSAGE,
      BUSY
    );
    start.reply("Start procedure done.");
    await settledOn(session, "Start procedure done.");
    expect(session.turns.length).toBe(1);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "the operator can type during the start turn",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const session = await startController();
    const start = await session.nextTurn("the start turn's model request");
    await session.shows("the busy row while the start turn's request is held", START_MESSAGE, BUSY);
    const typed = `TYPED-${randomUUID().slice(0, 8)}`;
    session.terminal.write(typed);
    // Enter only once the composer holds the text, so the keystrokes reach the TUI as typing.
    await session.shows("the typed text in the composer", typed);
    session.terminal.write("\r");
    await session.shows("the typed text queued as a steer", "Steering", `1. ${typed}`);
    expect(session.turns.length).toBe(1);

    start.reply("Start procedure done.");
    const next = await session.nextTurn("the typed message's model request");
    const held = conversation(next.request);
    const startAt = held.indexOf(START_MESSAGE_JSON);
    expect(startAt).toBeGreaterThanOrEqual(0);
    expect(held.indexOf(typed)).toBeGreaterThan(startAt);
    expect(newestMessage(next.request.body)).toContain(typed);
    next.reply("Typed message answered.");
    await settledOn(session, "Typed message answered.");
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "Esc interrupts the start turn",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const session = await startController();
    await session.nextTurn("the start turn's model request");
    await session.shows("the busy row while the start turn's request is held", START_MESSAGE, BUSY);
    // A lone ESC byte is the Esc key. Oh My Pi aborts the held request's connection itself; the
    // stand-in answers it at cleanup.
    session.terminal.write("\x1b");
    await session.until("the interrupted start turn's assistant entry", async () =>
      (await session.messages()).find(
        ({ message }) =>
          message.role === "assistant" &&
          message.stopReason === "aborted" &&
          message.errorMessage === "Interrupted by user"
      )
    );
    await session.until("the busy row to leave the screen", () =>
      session.terminal.screen().includes(BUSY) ? undefined : true
    );
    // The proposition is that the interrupted session starts no further turn, and a host that
    // does nothing emits no signal to await.
    await span(
      3_000,
      "a turn the host does not start leaves no state to read, and no later action marks a moment it would have come by: only a quiet window with no Messages request shows the absence"
    );
    expect(session.turns.length).toBe(1);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "the start message starts the first turn, once",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const session = await startController();
    const start = await session.nextTurn("the start turn's model request");
    expect(newestMessage(start.request.body)).toContain(START_MESSAGE_JSON);
    start.reply("Start procedure done.");
    await settledOn(session, "Start procedure done.");

    for (const turn of session.turns) {
      expect(JSON.stringify(turn.request.body)).not.toContain(START_COMMAND);
    }
    // An absence read: the start command's word must be nowhere in the transcript. It waits for
    // the transcript to end on a finished line first, since a line the host had not finished
    // would be withheld and read as the absence this asserts.
    await session.transcriptWhole();
    const lines = await session.transcriptLines();
    expect(lines.filter((line) => line.includes(START_COMMAND))).toEqual([]);
    const userMessages = (await session.messages())
      .filter(({ message }) => message.role === "user")
      .map((entry) => JSON.stringify(entry));
    expect(userMessages[0]).toContain(START_MESSAGE_JSON);
    expect(userMessages.filter((entry) => entry.includes(START_MESSAGE_JSON))).toHaveLength(1);
  },
  COLD_PANE_GUARD_MS
);

// Main's pi-envoy delivers every card as a steer, which starts a turn of its own when the session
// is idle, so whatever reaches the session on the controller role's lane or the controller topic
// first takes the first turn. The start command's claim sends the start message once the
// registration is in, right before the role claim, so a card the listener forwards the moment it
// takes the role (which can reach the session before the role claim's answer does), and a notice
// published the moment the controller topic is registered, both find the start turn already
// queued: the first request carries the start message, and each of them reaches the model after
// it, as a steer into the start turn or in a later turn. The card's frame and the repeat behind it
// are taken by the session's one connection in the order they were published. The notice reaches
// the session as a relay frame of its own consumer, which the session answers `received`
// (`ControllerInbound.notice`); a notice the session never took is refused by the relay, and
// that refusal ends the case's next wait by name through the stand-in's `fault` hook rather than
// leaving it to read as a wait that ran out (`LEGION_TEST_CONTROLLER_NOTICE`, above).
test.skipIf(skip)(
  "a card published as soon as the role is claimed comes after the start turn",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const inbound = await controllerInbound(setup().nats);
    let sid: string | undefined;
    let sent: SentCard | undefined;
    let notice: string | undefined;
    const session = await startController({
      onRoleClaim: (claimed) => {
        sid = claimed;
        sent = inbound.card(claimed, "role-claim");
      },
      onNoticeInterest: (claimed) => {
        notice = inbound.notice(claimed);
      },
      fault: inbound.fault,
    });
    const { card, taken } = await session.until("the controller role's claim", () => sent);
    await taken;
    const published = await session.until("the controller topic's registration", () => notice);
    await inbound.repeat(sid ?? "", card);

    // Every request is answered, in order, until the session settles with both having reached
    // the model.
    const reached = (): boolean =>
      session.turns.some(({ request }) => conversation(request).includes(card.summary)) &&
      session.turns.some(({ request }) => conversation(request).includes(published));
    for (let answered = 0; ; ) {
      const turn = await session.nextTurn(`model request ${answered + 1}`);
      answered += 1;
      const reply = `Reply ${answered}.`;
      turn.reply(reply);
      const next = await session.until(
        "the next model request, or the session settled with the card and the notice read",
        async () => {
          if (session.turns.length > answered) return "request";
          return reached() && (await isSettledOn(session, reply)) ? "settled" : undefined;
        }
      );
      if (next === "settled") break;
    }

    const requests = session.turns.map(({ request }) => request);
    const firstStart = requests.findIndex((request) =>
      conversation(request).includes(START_MESSAGE_JSON)
    );
    expect(firstStart).toBeGreaterThanOrEqual(0);
    for (const request of requests.slice(0, firstStart)) {
      expect(newestMessage(request.body)).not.toContain(card.summary);
      expect(newestMessage(request.body)).not.toContain(published);
    }
    // From the first request carrying it on, the start message comes before the card and the
    // notice wherever they are.
    for (const request of requests.slice(firstStart)) {
      const held = conversation(request);
      for (const text of [card.summary, published]) {
        if (held.includes(text)) {
          expect(held.indexOf(text)).toBeGreaterThan(held.indexOf(START_MESSAGE_JSON));
        }
      }
    }
    // An exact count read through a reader that withholds a line the host has not finished, so
    // the transcript has to end on a finished line first or the count could be one short.
    await session.transcriptWhole();
    const userMessages = (await session.messages())
      .filter(({ message }) => message.role === "user")
      .map((entry) => JSON.stringify(entry));
    expect(userMessages[0]).toContain(START_MESSAGE_JSON);
    expect(userMessages.filter((entry) => entry.includes(START_MESSAGE_JSON))).toHaveLength(1);
  },
  COLD_PANE_GUARD_MS
);

// The claim runs from the start command, after startup, in the terminal the operator reads: a
// refusal there is shown as one warning naming the daemon's answer and the command that claims
// again, and no start message is sent.
test.skipIf(skip)(
  "the operator sees a claim refusal",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const session = await startController({
      register: () => Response.json({ error: "invalid controller capability" }, { status: 403 }),
    });
    await session.shows(
      "the claim refusal's warning on screen",
      "the controller claim failed",
      "invalid controller capability",
      "/legion-claim-controller"
    );
    // The proposition is that the refused claim sends no start message, and a send that never
    // happens emits no signal to await.
    await span(
      3_000,
      "a start message the refused claim does not send leaves no state to read, and no later action marks a moment it would have come by: only a quiet window with no Messages request shows the absence"
    );
    expect(session.turns).toHaveLength(0);
  },
  COLD_PANE_GUARD_MS
);

// A claim the listener answers 503 wrote nothing, and a person's claim makes it again after a
// growing wait, each wait on screen with its attempt, until a counted number of tries: then the
// command fails with the listener's answer where the person reads it. The start message goes out
// before the role claim (`claimWith`), so it is sent either way. The listener answers 503 to each
// transport attempt of a claim (LISTENER_CALL_ATTEMPTS), so a claim answered 503 costs that many
// requests. The control is a listener that answers one claim's attempts 503 and then takes the
// claim: the wait shows, and the role lands.
test.skipIf(skip)(
  "a person's controller claim the listener keeps answering 503 shows each wait and then fails on screen",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    let landed = false;
    const session = await startController({
      roleSetBusy: () => true,
      onRoleClaim: () => {
        landed = true;
      },
    });
    await session.shows(
      "a wait of the busy claim on screen",
      "was answered 503 at attempt 1; claiming it again in"
    );
    await session.shows(
      "the busy claim's failure on screen",
      "the controller claim failed",
      "/legion-claim-controller"
    );
    expect(landed).toBe(false);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "control: a person's controller claim the listener answers 503 once and then takes claims the role",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    let claims = 0;
    const landed = Promise.withResolvers<void>();
    const session = await startController({
      roleSetBusy: () => ++claims <= LISTENER_CALL_ATTEMPTS,
      onRoleClaim: () => landed.resolve(),
    });
    await session.shows(
      "a wait of the busy claim on screen",
      "was answered 503 at attempt 1; claiming it again in"
    );
    await settled("the role claim the listener takes after its 503s", landed.promise);
    expect(claims).toBe(LISTENER_CALL_ATTEMPTS + 1);
  },
  COLD_PANE_GUARD_MS
);

// A `/new` replaces the controller session, and pi-legion's session_switch handler claims the new
// session again. When the daemon refuses that re-claim, the operator is told in a warning naming
// the refusal (`reclaimAfterSessionChange`). Oh My Pi's `/new` awaits the session_switch handlers,
// then resets the transcript and clears the scrollback
// (command-controller.ts `#runNewSessionFlow` in the pinned build), so a notice the handler shows
// while it runs is wiped before the operator can read it. The new session's `legion` tool then
// refuses every call, and the screen does not say why.
test.skipIf(skip)(
  "the operator sees a refused re-claim after /new",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const fixture: unknown = JSON.parse(
      await readFile(
        path.resolve(
          import.meta.dir,
          "../../contracts/fixtures/daemon-api/register-controller.json"
        ),
        "utf8"
      )
    );
    let registrations = 0;
    const session = await startController({
      register: () => {
        registrations += 1;
        return registrations === 1
          ? Response.json(fixture)
          : Response.json({ error: "capability revoked" }, { status: 403 });
      },
    });
    const start = await session.nextTurn("the start turn's model request");
    start.reply("Start procedure done.");
    await settledOn(session, "Start procedure done.");

    session.terminal.write("/new");
    await session.shows("/new in the composer", "/new");
    session.terminal.write("\r");
    await session.until("the re-claim's registration", () =>
      registrations >= 2 ? true : undefined
    );
    await session.shows(
      "the re-claim's refusal on screen after /new",
      "re-claiming the controller for this session failed",
      "capability revoked"
    );
  },
  COLD_PANE_GUARD_MS
);

// A `/new` typed while the start command's claim is in flight stops that claim at its
// registration, and the session change's re-claim registers the new session and sends the start
// message there, saying so in an info notice (`reclaimAfterSessionChange`). That claim ends while
// the `/new`'s session_switch handler still waits behind it, before Oh My Pi resets the transcript
// and clears the scrollback (command-controller.ts `#runNewSessionFlow` in the pinned build), so a
// notice it showed was wiped; the re-claim shows it once the `/new` has redrawn the screen. The
// first registration is held until the new session exists: Envoy's own session_switch handler,
// which runs before pi-legion's, names it to the listener.
test.skipIf(skip)(
  "the operator sees the hand-over notice after a /new during the start claim",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const fixture: unknown = JSON.parse(
      await readFile(
        path.resolve(
          import.meta.dir,
          "../../contracts/fixtures/daemon-api/register-controller.json"
        ),
        "utf8"
      )
    );
    const registrations: Record<string, unknown>[] = [];
    const held = Promise.withResolvers<void>();
    let firstSession: string | undefined;
    let newSession: string | undefined;
    const session = await startController({
      register: async (body) => {
        registrations.push(body);
        if (registrations.length === 1) await held.promise;
        return Response.json(fixture);
      },
      onListener: (sid) => {
        if (firstSession !== undefined && sid !== "" && sid !== firstSession) newSession ??= sid;
      },
    });
    const first = await session.until("the start claim's registration", () => registrations[0]);
    firstSession = String(first.sessionId);

    session.terminal.write("/new");
    await session.shows("/new in the composer", "/new");
    session.terminal.write("\r");
    const switched = await session.until("the new session's listener request", () => newSession);
    held.resolve();
    await session.shows(
      "the hand-over notice on screen after the /new's reset",
      "New session started",
      "the session changed while the controller claim ran"
    );

    const start = await session.nextTurn("the start turn's model request");
    const reclaimed = await session.until("the re-claim's registration", () => registrations[1]);
    expect(reclaimed.sessionId).toBe(switched);
    const messages = Array.isArray(start.request.body.messages) ? start.request.body.messages : [];
    expect(messages).toHaveLength(1);
    expect(newestMessage(start.request.body)).toContain(START_MESSAGE_JSON);
    start.reply("Start procedure done.");
    await session.shows("the start turn's reply", "Start procedure done.");

    // The start message is the new session's first user message, and the replaced session has none.
    // Both files belong to the one live process, so an unfinished last line is withheld
    // (`completeLines`, dispatch://INFRA-2188) rather than parsed half-written.
    const [replacedUsers, newUsers] = await session.until(
      "the new session's transcript to hold the start message",
      async () => {
        const users = await Promise.all(
          [first.ompSessionFile, reclaimed.ompSessionFile].map(async (file) =>
            completeLines(await readFile(String(file), "utf8")).flatMap((line) => {
              const entry = MessageEntrySchema.safeParse(JSON.parse(line));
              return entry.success && entry.data.message.role === "user"
                ? [JSON.stringify(entry.data)]
                : [];
            })
          )
        );
        return (users[1]?.length ?? 0) > 0 ? users : undefined;
      }
    );
    expect(newUsers?.[0]).toContain(START_MESSAGE_JSON);
    expect(newUsers?.filter((entry) => entry.includes(START_MESSAGE_JSON))).toHaveLength(1);
    expect(replacedUsers).toEqual([]);
    expect(session.turns).toHaveLength(1);
  },
  COLD_PANE_GUARD_MS
);

// The same refused re-claim, with a `task` subagent's view focused when the `/new` starts. Oh My
// Pi's `/new` then returns to the main session before it resets the transcript (command-
// controller.ts `#runNewSessionFlow` in the pinned build), and that return's replay can yield to
// the event loop (session-focus-controller.ts `#attach`), so a notice from a timer could land
// before the reset. The re-claim's outcome goes to the extension widget, which neither the return
// nor the reset takes down. A focused view refuses a typed `/new` (input-controller.ts: only
// /btw, /export, /jobs and /usage run there), so the case binds the host's `app.session.new`,
// which has no default key, to alt+n, whose handler runs the `/new` flow from any view. The
// subagent's own request is held, so it is still running when its view is focused (alt+a opens
// the agent hub, Enter focuses the selected agent).
// Oh My Pi 18.16.0 no longer posts the `Viewing agent …` status its predecessor did, because "the
// status line and Tern's composer already show which agent is in view", so the case reads the
// focused view from the status line's own breadcrumb, which carries the name Oh My Pi generated
// for this subagent, and checks that breadcrumb is absent before the hub is opened.
test.skipIf(skip)(
  "the operator sees a refused re-claim after /new from a focused subagent view",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const fixture: unknown = JSON.parse(
      await readFile(
        path.resolve(
          import.meta.dir,
          "../../contracts/fixtures/daemon-api/register-controller.json"
        ),
        "utf8"
      )
    );
    let registrations = 0;
    const session = await startController({
      register: () => {
        registrations += 1;
        return registrations === 1
          ? Response.json(fixture)
          : Response.json({ error: "capability revoked" }, { status: 403 });
      },
      keybindings: "app.session.new: alt+n\n",
    });
    const start = await session.nextTurn("the start turn's model request");
    start.replyBlocks([
      {
        type: "tool_use",
        name: "task",
        input: { agent: "task", task: "Reply with done.", solutionSpace: "Nothing to explore." },
      },
    ]);
    // The start turn's request after the task tool's result carries the start message; the
    // subagent's carries only its assignment, and stays unanswered.
    for (;;) {
      const turn = await session.nextTurn("the start turn's request after the task call");
      if (JSON.stringify(turn.request.body.messages ?? []).includes(START_MESSAGE_JSON)) {
        turn.reply("Start procedure done.");
        break;
      }
    }
    await session.shows("the start turn's reply", "Start procedure done.");
    // Oh My Pi focuses only a subagent whose session is attached: Enter in the hub before that
    // reaches a running entry with no session ("cannot be revived"). The subagent's own first
    // model request comes from that session, so the case waits for it. It carries the assignment
    // and not the start message, and stays held. Oh My Pi's task-label request also carries the
    // assignment, but it is sent at spawn, before the session is attached (task/executor.ts,
    // task/label.ts), and its system prompt is the label prompt, so it does not count.
    await session.until("the subagent's own first model request", () =>
      session.turns.some((turn) => {
        const messages = JSON.stringify(turn.request.body.messages ?? []);
        const system = JSON.stringify(turn.request.body.system ?? null);
        return (
          messages.includes("Reply with done.") &&
          !messages.includes(START_MESSAGE_JSON) &&
          !system.includes("Label the delegated work")
        );
      })
        ? true
        : undefined
    );

    // The breadcrumb carries the name Oh My Pi generated for this subagent, which the Subagents
    // panel's row for it (`  └─ ⟳ StuckCobra Reply with done.`) holds as the last token before the
    // assignment; the spinner frame before the name changes, so the row is not matched on it.
    const subagent = await session.until("the subagent's row in the Subagents panel", () => {
      for (const line of session.terminal.screen().split("\n")) {
        const at = line.indexOf("Reply with done.");
        if (at < 0 || !line.includes("└─")) continue;
        const name = line.slice(0, at).trim().split(/\s+/).at(-1);
        if (name !== undefined && /^[A-Za-z]/.test(name)) return name;
      }
      return undefined;
    });
    const focusedView = `👻 ${subagent}`;
    expect(session.terminal.screen()).not.toContain(focusedView);

    session.terminal.write("\x1ba");
    await session.shows("the agent hub with the running subagent", "Agent Hub", "1 running");
    session.terminal.write("\r");
    await session.shows("the subagent's view focused", focusedView, "Reply with done.");

    session.terminal.write("\x1bn");
    await session.until("the re-claim's registration", () =>
      registrations >= 2 ? true : undefined
    );
    await session.shows(
      "the re-claim's refusal on screen after /new from the focused view",
      "New session started",
      "re-claiming the controller for this session failed",
      "capability revoked"
    );
  },
  COLD_PANE_GUARD_MS
);

// The start command's claim sends the start message, marking the start turn sent, then claims the
// role and subscribes to the controller topic, so a card the listener forwards on the role's lane
// and a notice on the topic, as a daemon of an earlier release posts it, reach the session while
// the start turn runs. The stand-in holds the registration that follows the topic's subscription,
// which the claim awaits, and the start turn's model request, until both have reached the session:
// the card's frame and the repeat behind it are taken by the session's one connection in the order
// they were published. The start turn's first request carries the start message alone; the card
// and the notice wait for it and each reaches the model in a request after it, behind the start
// message.
test.skipIf(skip)(
  "a card and a Legion notice that arrive while the start command's claim runs wait for the start turn, and each still gets a turn after it",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const noticeRegistration = newHold();
    // Opened before the session, so every wait below can read the notice's own refusal through
    // `fault` from its first poll.
    const inbound = await controllerInbound(setup().nats);
    let sid: string | undefined;
    const session = await startController({
      onRoleClaim: (claimed) => {
        sid = claimed;
      },
      onNoticeInterest: () => noticeRegistration.wait(),
      fault: inbound.fault,
    });
    await session.until("the registration after the controller topic's subscription", () =>
      noticeRegistration.reached() ? true : undefined
    );
    const claimed = await session.until("the controller role's claim", () => sid);
    const start = await session.nextTurn("the start turn's model request");
    const { card, taken } = inbound.card(claimed, "claim");
    await taken;
    const notice = inbound.notice(claimed);
    await inbound.repeat(claimed, card);
    expect(session.turns).toHaveLength(1);
    noticeRegistration.release();

    const startMessages = Array.isArray(start.request.body.messages)
      ? start.request.body.messages
      : [];
    expect(startMessages).toHaveLength(1);
    expect(newestMessage(start.request.body)).toContain(START_MESSAGE_JSON);
    let reply = "Start procedure done.";
    start.reply(reply);

    // Every later request is answered, in order, until the session settles on the last reply with
    // both having reached the model.
    const reached = (): boolean =>
      session.turns.some(({ request }) => conversation(request).includes(card.summary)) &&
      session.turns.some(({ request }) => conversation(request).includes(notice));
    for (let answered = 1; ; answered += 1) {
      const next = await session.until(
        "the next model request, or the session settled with the card and the notice read",
        async () => {
          if (session.turns.length > answered) return "request";
          return reached() && (await isSettledOn(session, reply)) ? "settled" : undefined;
        }
      );
      if (next === "settled") break;
      reply = `Reply ${answered + 1}.`;
      (await session.nextTurn(`model request ${answered + 1}`)).reply(reply);
    }

    for (const { request } of session.turns.slice(1)) {
      const held = conversation(request);
      const startAt = held.indexOf(START_MESSAGE_JSON);
      expect(startAt).toBeGreaterThanOrEqual(0);
      for (const text of [card.summary, notice]) {
        if (held.includes(text)) expect(held.indexOf(text)).toBeGreaterThan(startAt);
      }
    }
    expect(reached()).toBe(true);
  },
  COLD_PANE_GUARD_MS
);

// The daemon's controller reports ready once it holds the role and the controller topic, and the
// daemon writes its start prompt then, which RPC mode reads only once Oh My Pi's startup is over. A
// card that reached the session during that startup is a follow-up that starts no turn, and the
// wake for it fired once the host was idle after the startup, which can be before the prompt
// arrives, so the wake's turn was the first. The claim marks the start turn sent right before its
// ready (src/controller-session.ts), which holds the wake behind the start turn. The stand-in holds
// that ready, inside the claim `session_start` awaits, while the card arrives. RPC mode answers
// its first command only once its startup drain has returned, when the card's follow-up is in the
// context and the check its `message_end` armed is on the host's 0 ms timer; the second
// `get_state`, written after that answer, is read on a later turn of omp's event loop, after that
// timer ran, so a wake that check sent has started its turn by then. Only then does the case
// deliver the start prompt.
test.skipIf(skip)(
  "the daemon-launched controller's start prompt is its first turn, and a startup card's wake runs after it",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const ready = newHold();
    let sid: string | undefined;
    const session = await startDaemonController({
      ready,
      onRoleClaim: (claimed) => {
        sid = claimed;
      },
    });
    await session.until("the controller's ready", () => (ready.reached() ? true : undefined));
    const claimed = await session.until("the controller role's claim", () => sid);
    const inbound = await controllerInbound(setup().nats);
    const { card, taken } = inbound.card(claimed, "daemon-startup");
    await taken;
    await inbound.repeat(claimed, card);
    expect(session.turns).toHaveLength(0);
    ready.release();

    await session.state();
    expect((await session.state()).isStreaming).toBe(false);
    expect(session.turns).toHaveLength(0);
    session.deliver(START_MESSAGE);

    const start = await session.nextTurn("the first model request");
    expect(newestMessage(start.request.body)).toContain(START_MESSAGE_JSON);
    const first = conversation(start.request);
    expect(first).not.toMatch(WAKE_TEXT);
    expect(first.indexOf(card.summary)).toBeGreaterThanOrEqual(0);
    expect(first.indexOf(card.summary)).toBeLessThan(first.indexOf(START_MESSAGE_JSON));
    start.reply("Start procedure done.");

    const wake = await session.nextTurn("the startup wake's model request");
    expect(newestMessage(wake.request.body)).toContain(WAKE_ONE);
    wake.reply("Read the startup card.");
    await session.until("the session to settle", async () =>
      (await session.state()).isSettled ? true : undefined
    );
    expect(session.turns).toHaveLength(2);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "the daemon-launched controller continues its turn after a stuck tool reaches its deadline",
  async () => {
    useRowGuard(25_000);
    const ready = newHold();
    const session = await startDaemonController({ ready }, { stuckToolDeadlineMs: 100 });
    await session.until("the controller's ready", () => (ready.reached() ? true : undefined));
    ready.release();
    await session.state();
    session.deliver(START_MESSAGE);
    const first = await session.nextTurn("the controller's first model request");
    first.replyBlocks([{ type: "tool_use", name: "stuck_controller_tool", input: {} }]);

    const next = await session.nextTurn("a model request after the stuck call deadline");
    expect(conversation(next.request)).toContain("did not finish within its deadline of 100 ms");
    next.reply("The tool timed out. I can still handle requests.");
    await session.until("the controller to finish its turn", async () =>
      (await session.state()).isSettled ? true : undefined
    );
  },
  30_000
);

// A person's request to a daemon-launched controller becomes an open item
// of the project's request list (`controller-requests-md`), and the first model request after a
// compaction and after a restart holds the open items and no closed one, with no second message
// from the person. Dispatch is the real server this checkout builds (`startDispatchStack`, on a
// database of its own), and every write and read of the list is that server's: the session's own,
// as pi-legion makes them, and the closes the real `dispatch doc-edit` makes as the controller's
// session, as a controller closes an item. A person's message is the real Dispatch's too, sent as
// a person sends it (POST /api/v1/agents/<session>/messages, header identity), and so is the
// accept the session asks Dispatch for before it takes the message as its turn. What stands in is
// what stands in for every case of this file: the model, whose requests the case reads and
// answers; the daemon; and the Envoy listener, which here also serves the two routes Dispatch
// delivers a message through (`dispatchListener`).
//
// Three requests a person sends; the controller closes one as done and one as declined; an agent
// sends a message for its person through Dispatch (its actor's `act` names the agent) and an
// agent's own Envoy message arrives, and neither is a person's request. Then, each followed by a
// prompt of the daemon's:
//   - a compaction, Oh My Pi's own (RPC `compact`), under `compaction.keepRecentTokens: 1`, so the
//     turns that carried the requests are summarized;
//   - a restart of the process that resumes the session (`--resume`), as the daemon resumes its
//     controller's recorded session after a death;
//   - a restart into a new session, as the daemon's controller starts one when it replaces a
//     session, which has no transcript of any request.
// The first request after each holds the open request in the newest restoration of the list and
// no closed one there. Outside the list, the open request's words are in fewer texts after the
// compaction than before it: what carries them there is pi-envoy's reference of what people wrote
// to the session in the last 72 hours, which it reads from Dispatch by the session's id, and which
// holds the closed requests too. A new session's id reads none of it, so in the new session the
// list, read again from Dispatch, is the one path the open request's words come by.
//
// The control is LEGION_TEST_CONTROLLER_REQUESTS=unrestored, which a person sets by hand (nothing
// in CI or in this repository sets it): an extension loaded after both plugins takes every
// restoration of the list out of each request from the moment the compaction is asked for, as a
// controller with the re-read turned off sends them, and the case fails on the first request after
// the compaction, by name.
//
// The case needs a real Dispatch, which builds ./cmd/dispatch with Go and makes a database on the
// Postgres DISPATCH_TEST_DATABASE_URL names, so it runs only where LEGION_E2E_DISPATCH_STACK=1
// says both are there (`dispatchStackEnabled`), beside LEGION_TEST_OMP and LEGION_TEST_NATS_URL.
const REQUEST_ARMS = ["unrestored"] as const;
const requestArm = ((): (typeof REQUEST_ARMS)[number] | undefined => {
  const given = process.env.LEGION_TEST_CONTROLLER_REQUESTS;
  if (given === undefined) return undefined;
  if (!(REQUEST_ARMS as readonly string[]).includes(given)) {
    throw new Error(
      `LEGION_TEST_CONTROLLER_REQUESTS is ${JSON.stringify(given)}, which is none of ` +
        `${REQUEST_ARMS.join(", ")}; leave it unset for the shipped shape`
    );
  }
  return given as (typeof REQUEST_ARMS)[number];
})();

/**
 * The control's extension: once the file LEGION_TEST_UNRESTORED_FROM names exists, each request
 * carries no restoration of the request list (a user message whose first text opens with
 * `RESTORED_MARKER`).
 */
const UNRESTORED_EXTENSION = `import { existsSync } from "node:fs";
const marker = ${JSON.stringify(RESTORED_MARKER)};
const restoration = (message) =>
  message?.role === "user" &&
  Array.isArray(message.content) &&
  typeof message.content[0]?.text === "string" &&
  message.content[0].text.startsWith(marker);
export default function unrestored(pi) {
  pi.on("context", (event) => {
    if (!existsSync(process.env.LEGION_TEST_UNRESTORED_FROM)) return undefined;
    return { messages: event.messages.filter((message) => !restoration(message)) };
  });
}
`;

/** The directories the case's Dispatch works in: the stack's own and the CLI's state. */
const requestDirectories = useDispatchCliDirectories();
/** The directories of the hand-over case's Dispatch, and of each arm of the outage case's. */
const handoverDirectories = useDispatchCliDirectories();
const outageDirectories = {
  read: useDispatchCliDirectories(),
  write: useDispatchCliDirectories(),
} as const;
const deniedWriteDirectories = useDispatchCliDirectories();

/** The project's key in Dispatch: the daemon's project, as pi-legion names the list's project. */
const DISPATCH_PROJECT = PROJECT.toUpperCase();
/** The person whose requests these are, as the scratch Dispatch's header identity names them. */
const REQUEST_PERSON = "alice";
/** The session of the agent that sends the controller a message for its person. */
const PEER_SESSION = "ses-peer-agent";

/** The listener routes a real Dispatch delivers a message to a session through. */
interface DispatchListener {
  /** The stand-in's `listener` hook. */
  readonly route: NonNullable<StandinHooks["listener"]>;
  /**
   * Relays `envelope`, as the stream stored it on the session's agent subject, to the session's
   * own consumer after every frame relayed before it, and resolves with the word the session took
   * it with.
   */
  relay(sid: string, envelope: Record<string, unknown>, storedAt?: string): Promise<unknown>;
  /** Every send Dispatch made, in order: its target and the envelope relayed or kept for it. */
  readonly sends: readonly {
    readonly target: string;
    readonly envelope: Record<string, unknown>;
  }[];
  /** The first frame the session did not take, for the stand-in's `fault` hook. */
  fault(): Error | undefined;
  /**
   * From now on keeps each message Dispatch sends to `sid` and relays none of them, as the stream
   * keeps a message for a session whose process died before its consumer relayed it.
   */
  hold(sid: string): void;
  /** The frames kept for `sid`, in the order Dispatch sent them, less those a hand-over copied. */
  held(sid: string): readonly StoredFrame[];
  /**
   * Delivers `frame` to `sid`'s own consumer as the listener's relay does, and again, as the next
   * delivery of the same stream sequence, each time the session answers `nak`, for at most
   * `deliveries` deliveries: the listener's redelivery (`relayNakDelayFor` in
   * packages/envoy/cmd/listener/session_relay.go) without its waits. `before` runs ahead of each
   * delivery, given its number from 1.
   */
  deliverUntilSettled(
    sid: string,
    frame: StoredFrame,
    options: { readonly deliveries: number; readonly before?: (delivery: number) => void }
  ): SettlingFrame;
  /** Each copy a role claim's hand-over made, in the order the claims arrived. */
  readonly handovers: readonly Handover[];
}

/** A message the stream stored: its envelope, its sequence and when it stored it. */
interface StoredFrame {
  readonly envelope: Record<string, unknown>;
  readonly seq: number;
  readonly storedAt: string;
}

/** A frame `DispatchListener.deliverUntilSettled` delivers, as its deliveries go. */
interface SettlingFrame {
  /** The session's last word to each delivery so far, in order: `nak` or `done`. */
  readonly answers: readonly string[];
  /** Whether the session answered `done`, or the deliveries the case allowed ran out. */
  readonly settled: boolean;
}

/** The copy of one frame a role claim's hand-over made (`DispatchListener.handovers`). */
interface Handover {
  /** The session the claim names as the one it replaces. */
  readonly from: string;
  /** The claiming session, whose consumer the copy is delivered to. */
  readonly to: string;
  readonly copy: SettlingFrame;
}

/**
 * How many failed deliveries of one frame a session's relay takes before it shows the frame's
 * failure notice in place of the frame and settles it: `RELAY_ATTEMPTS_BEFORE_FAILED` in
 * packages/envoy-client/src/consumer-delivery.ts, which that module does not export.
 */
const RELAY_FAILURES_BEFORE_NOTICE = 3;

/** Envoy's one-line summary of a message (contracts.OneLineSummary in packages/envoy). */
function oneLineSummary(text: string): string {
  const line =
    text
      .split("\n")
      .map((each) => each.replace(/^[ \t\r]+/, ""))
      .find((each) => each.trim() !== "") ?? "";
  const runes = [...line];
  return runes.length <= 160 ? line : `${runes.slice(0, 159).join("")}…`;
}

/**
 * The routes a real Dispatch calls to deliver a person's message to one session, served as the
 * Envoy listener serves them (packages/envoy/cmd/listener): `GET /v1/registry/<session>` answers
 * the session's last registration (`POST /v1/interests/subscribe`, whose capabilities say which
 * delivery modes it takes), and `POST /v1/messages/send` builds the envelope the listener stores
 * (contracts.AgentSendEnvelope: the sender's source, the session's agent subject, the key
 * `agent.<session>.<idempotency key>`, Dispatch's frame as its payload whole), answers it, and
 * relays it to the session's own consumer over the real NATS server after the answer, as the
 * listener's relay hands a stored message on, or keeps it for a session a case holds (`hold`).
 *
 * A role claim that names the session it replaces (`previous_session_id` on `POST /v1/roles/set`)
 * has each frame kept for that session copied to the claimant and delivered there, as the
 * listener's hand-over copies a replaced session's unread direct messages (`handedOver`), and
 * `GET /v1/sessions/<session>/successors` names the claimant from then on, as the listener
 * answers Dispatch (listenerwire.SessionSuccessors). Every other route is the stand-in's.
 */
async function dispatchListener(nats: string): Promise<DispatchListener> {
  const connection = await connect({ servers: nats });
  cleanup.push(() => connection.close());
  await deleteRelayCapturingStreams(connection);
  const codec = StringCodec();
  const registrations = new Map<string, Record<string, unknown>>();
  const sends: { readonly target: string; readonly envelope: Record<string, unknown> }[] = [];
  const holding = new Set<string>();
  const kept = new Map<string, StoredFrame[]>();
  const successors = new Map<string, string[]>();
  const handovers: Handover[] = [];
  let sequence = 0;
  let behind: Promise<unknown> = Promise.resolve();
  let relayFault: Error | undefined;
  const relay = (
    sid: string,
    envelope: Record<string, unknown>,
    storedAt = new Date().toISOString()
  ): Promise<unknown> => {
    sequence += 1;
    const seq = sequence;
    const sent = behind
      .catch(() => undefined)
      .then(() =>
        sendRelayFrame({
          connection,
          newHeaders: natsHeaders,
          sessionID: sid,
          subject: `notifications.agent.${sid}`,
          payload: codec.encode(JSON.stringify(envelope)),
          seq,
          storedAt,
          delivered: 1,
        })
      );
    behind = sent;
    sent.catch((error: unknown) => {
      relayFault ??= new Error(
        `the frame ${String(envelope.event_id)} never reached ${sid}: ${String(error)}`
      );
    });
    return sent;
  };
  // The listener's connection probe, which a session answers without reading it as a frame.
  const probe = natsHeaders();
  probe.set(RelayHeader.probe, "1");
  const deliverUntilSettled: DispatchListener["deliverUntilSettled"] = (
    sid,
    frame,
    { deliveries, before }
  ) => {
    const settling: { answers: string[]; settled: boolean } = { answers: [], settled: false };
    const deliverOnce = async (delivered: number): Promise<string> => {
      // A frame published on a deliver subject nobody subscribes is lost without a word, so the
      // relay first asks whether the session holds it, as the listener's probe does.
      await until(`${sid} to hold its deliver subject`, async () => {
        try {
          await connection.request(deliverSubject(sid), new Uint8Array(), {
            timeout: 1_000,
            headers: probe,
          });
          return true;
        } catch {
          return undefined;
        }
      });
      const inbox = `_INBOX.${randomUUID()}`;
      const last = Promise.withResolvers<string>();
      const replies = connection.subscribe(inbox, {
        callback: (error, message) => {
          if (error !== null) {
            last.reject(error);
            return;
          }
          const word = codec.decode(message.data);
          if (word === "done" || word === "nak") last.resolve(word);
        },
      });
      try {
        const headers = natsHeaders();
        headers.set(RelayHeader.subject, `notifications.agent.${sid}`);
        headers.set(RelayHeader.streamSeq, String(frame.seq));
        headers.set(RelayHeader.streamID, STANDIN_STREAM_ID);
        headers.set(RelayHeader.delivered, String(delivered));
        headers.set(RelayHeader.storedAt, frame.storedAt);
        connection.publish(deliverSubject(sid), codec.encode(JSON.stringify(frame.envelope)), {
          reply: inbox,
          headers,
        });
        return await settled(
          `${sid}'s last word to delivery ${delivered} of ${String(frame.envelope.event_id)}`,
          last.promise
        );
      } finally {
        replies.unsubscribe();
      }
    };
    void (async () => {
      for (let delivered = 1; delivered <= deliveries; delivered += 1) {
        before?.(delivered);
        const word = await deliverOnce(delivered);
        settling.answers.push(word);
        if (word === "done") break;
      }
      settling.settled = true;
    })().catch((error: unknown) => {
      relayFault ??= new Error(
        `the frame ${String(frame.envelope.event_id)} never settled at ${sid}: ${String(error)}`
      );
    });
    return settling;
  };
  const text = (value: unknown): string => (typeof value === "string" ? value : "");
  // The copy the listener's hand-over stores on the successor's agent subject
  // (handOverDirectFrame in packages/envoy/cmd/listener/role_handover.go): the envelope with the
  // successor's subject as its topic and a dedupe key of its own (takenFrameDedupeKey in
  // role_takeover.go), and its event id, sender and payload, Dispatch's delivery among them, as
  // they were.
  const handedOver = (frame: StoredFrame, successor: string): StoredFrame => {
    sequence += 1;
    const copied = createHash("sha256")
      .update(`${text(frame.envelope.dedupe_key)}:frame:${frame.seq}`)
      .digest("hex")
      .slice(0, 32);
    return {
      envelope: {
        ...frame.envelope,
        topic: `notifications.agent.${successor}`,
        dedupe_key: `agent.takeover.${copied}`,
      },
      seq: sequence,
      storedAt: new Date().toISOString(),
    };
  };
  const route = (url: URL, body: Record<string, unknown>): Response | undefined => {
    if (url.pathname === "/v1/interests/subscribe" && text(body.session_id) !== "") {
      registrations.set(text(body.session_id), body);
      return undefined;
    }
    if (url.pathname === "/v1/roles/set") {
      const replaced = text(body.previous_session_id);
      const claimant = text(body.session_id);
      if (replaced !== "" && claimant !== "" && replaced !== claimant) {
        successors.set(
          replaced,
          [...new Set([...(successors.get(replaced) ?? []), claimant])].sort()
        );
        const unread = kept.get(replaced) ?? [];
        kept.set(replaced, []);
        // Copied once the claim is answered, as the listener hands over once the claim lands.
        setTimeout(() => {
          for (const frame of unread) {
            handovers.push({
              from: replaced,
              to: claimant,
              copy: deliverUntilSettled(claimant, handedOver(frame, claimant), {
                deliveries: RELAY_FAILURES_BEFORE_NOTICE + 1,
              }),
            });
          }
        }, 0);
      }
      return undefined;
    }
    const replacedBy = /^\/v1\/sessions\/([^/]+)\/successors$/.exec(url.pathname);
    if (replacedBy !== null) {
      const sid = decodeURIComponent(replacedBy[1] ?? "");
      // The listener names the principal to Dispatch's own identity alone. The stack's agent
      // token proves no session, so Dispatch asks nothing of the principal for a reply made on it
      // (actsForSuccessorPrincipal in packages/envoy/internal/dispatch/api/role_route_reply.go).
      return Response.json({
        session_id: sid,
        principal: "",
        successors: successors.get(sid) ?? [],
      });
    }
    const registry = /^\/v1\/registry\/([^/]+)$/.exec(url.pathname);
    if (registry !== null) {
      const sid = decodeURIComponent(registry[1] ?? "");
      const registered = registrations.get(sid);
      if (registered === undefined) {
        return Response.json({ error: `no live session ${sid}` }, { status: 404 });
      }
      const now = Date.now();
      return Response.json({
        session_id: sid,
        state: "live",
        machine_id: "controller-start-machine",
        host: "controller-start-machine",
        dir: text(registered.dir),
        port: 0,
        title: text(registered.title),
        capabilities: Array.isArray(registered.capabilities) ? registered.capabilities : [],
        self_subscribed: false,
        topics: Array.isArray(registered.topics) ? registered.topics : [],
        roles: [],
        updated_at: now,
        last_seen: now,
        delivery: "consumer",
      });
    }
    if (url.pathname !== "/v1/messages/send") return undefined;
    const target = text(body.target_session);
    const message = text(body.message);
    const summary = oneLineSummary(message);
    const envelope: Record<string, unknown> = {
      event_id: randomUUID(),
      source: text(body.source) === "" ? "agent" : text(body.source),
      ...(text(body.source_session) === "" ? {} : { source_session: text(body.source_session) }),
      source_event_id: randomUUID(),
      topic: `notifications.agent.${target}`,
      dedupe_key: `agent.${target}.${text(body.idempotency_key) || randomUUID()}`,
      issued_at: Date.now(),
      payload_summary: summary,
      payload: typeof body.payload === "string" ? body.payload : message === summary ? "" : message,
      trace_id: randomUUID(),
      ...(typeof body.urgency === "string" ? { urgency: body.urgency } : {}),
      ...(body.expects_reply === undefined ? {} : { expects_reply: body.expects_reply }),
    };
    sends.push({ target, envelope });
    const storedAt = new Date().toISOString();
    if (holding.has(target)) {
      sequence += 1;
      kept.set(target, [...(kept.get(target) ?? []), { envelope, seq: sequence, storedAt }]);
    } else {
      // Relayed once this answer is out, on the event loop's next turn and not on a clock: the
      // listener answers a send once the stream stored it, and its relay hands the stored copy on
      // after, so the session's accept of the message never reaches Dispatch ahead of this answer.
      setTimeout(() => void relay(target, envelope, storedAt).catch(() => undefined), 0);
    }
    return Response.json({
      ...envelope,
      recipient: target,
      recipient_state: "live",
      state: "connected",
    });
  };
  return {
    route,
    relay,
    sends,
    fault: () => relayFault,
    hold: (sid) => {
      holding.add(sid);
    },
    held: (sid) => kept.get(sid) ?? [],
    deliverUntilSettled,
    handovers,
  };
}

/** Each text a Messages request's conversation carries, a block at a time; any other block whole. */
function requestTexts(request: Request): string[] {
  const messages = Array.isArray(request.body.messages) ? request.body.messages : [];
  return messages.flatMap((message: unknown): string[] => {
    const content =
      typeof message === "object" && message !== null && "content" in message
        ? message.content
        : undefined;
    if (typeof content === "string") return [content];
    if (!Array.isArray(content)) return [JSON.stringify(message)];
    return content.map((block: unknown) =>
      typeof block === "object" &&
      block !== null &&
      "type" in block &&
      block.type === "text" &&
      "text" in block &&
      typeof block.text === "string"
        ? block.text
        : JSON.stringify(block)
    );
  });
}

/** What a request holds of the request list: each restoration of it, in order, and every other
 *  text it carries. */
function listIn(request: Request): { readonly restored: readonly string[]; readonly rest: string } {
  const texts = requestTexts(request);
  return {
    restored: texts.filter((each) => each.startsWith(RESTORED_MARKER)),
    rest: texts.filter((each) => !each.startsWith(RESTORED_MARKER)).join("\n"),
  };
}

/** A request a person sent the controller: the list's name for it, and the person's words. */
interface PersonRequest {
  readonly id: string;
  readonly words: string;
}

/**
 * Appends `entry`, with the time it was written, as one JSON line to the file
 * LEGION_TEST_CONTROLLER_REQUESTS_RECORD names, which a person sets by hand to keep what the case
 * read (nothing in CI or in this repository sets it); nothing where it is unset.
 */
async function recordProof(entry: Readonly<Record<string, unknown>>): Promise<void> {
  const file = process.env.LEGION_TEST_CONTROLLER_REQUESTS_RECORD;
  if (file === undefined || file === "") return;
  await appendFile(file, `${JSON.stringify({ at: new Date().toISOString(), ...entry })}\n`);
}

/** Each place outside the list `words` appear in `rest`: the 300 characters before, and the words. */
function placesOutsideTheList(rest: string, words: string): string[] {
  return rest
    .split(words)
    .slice(0, -1)
    .map((before) => `${before.slice(-300)}${words}`);
}

/**
 * Holds that `request`, the first model request after `when`, restores the list with `open`
 * open and none of `closed`, and answers the places outside the list the open request's words
 * appear in it. With `only`, there are none: the list read again is the one path they came by.
 * What it read is recorded first (`recordProof`), so a failing run keeps it too.
 */
async function expectTheOpenRequest(
  request: Request,
  open: PersonRequest,
  closed: readonly PersonRequest[],
  when: string,
  { only }: { readonly only: boolean }
): Promise<number> {
  const { restored, rest } = listIn(request);
  const newest = restored.at(-1);
  const elsewhere = placesOutsideTheList(rest, open.words);
  await recordProof({
    when: `the first model request ${when}`,
    restorations: restored.length,
    newest: newest ?? null,
    openWordsOutsideTheList: elsewhere,
    closedWordsOutsideTheList: closed.flatMap((each) => placesOutsideTheList(rest, each.words)),
  });
  if (newest === undefined) {
    throw new Error(`the first model request ${when} holds no restoration of the request list`);
  }
  expect(newest).toMatch(new RegExp(`^[-*] \\[ \\] ${open.id} `, "m"));
  expect(newest).toContain(open.words);
  for (const each of closed) expect(newest).not.toContain(each.id);
  if (only) {
    expect(elsewhere).toEqual([]);
    for (const each of closed) expect(rest).not.toContain(each.words);
  }
  return elsewhere.length;
}

/** The request list as the real CLI reads it: each item's name, open or closed, and the text. */
interface RequestList {
  readonly open: readonly string[];
  readonly closed: readonly string[];
  readonly text: string;
}

/** The project's request list (`REQUEST_LIST_SLUG`) as the real CLI reads it as `reader`. */
async function readRequestList(live: DispatchCliLive, reader: string): Promise<RequestList> {
  const read = await live.runAs(reader, "doc-read", [
    "--project",
    DISPATCH_PROJECT,
    "--artifact",
    REQUEST_LIST_SLUG,
  ]);
  if (read.code !== 0)
    throw new Error(`dispatch doc-read exited ${read.code}: ${read.stdout}${read.stderr}`);
  // Dispatch writes adjacent lists with alternating markers, so an item opens with `-` or `*`.
  const named = (box: string): string[] =>
    [...read.stdout.matchAll(new RegExp(`^[-*] \\[${box}\\] (R-[0-9a-f]{8})`, "gm"))].map(
      (match) => match[1] ?? ""
    );
  return { open: named(" "), closed: named("x"), text: read.stdout };
}

test.skipIf(skip || !dispatchStackEnabled)(
  "a person's requests are open items of the request list on a real Dispatch, and the first model request after a compaction, a resume and a new session holds the open one and no closed one",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    let stack: DispatchStack | undefined;
    const running = (): DispatchStack => {
      if (stack === undefined) throw new Error("the Dispatch stack did not start");
      return stack;
    };
    const live = dispatchCliLive({
      stack: () => stack,
      session: PEER_SESSION,
      person: REQUEST_PERSON,
      spec: "",
      directories: requestDirectories,
    });
    const listener = await dispatchListener(setup().nats);
    const unrestored = path.join(requestDirectories.state, "unrestored.ts");
    const unrestoredFrom = path.join(requestDirectories.state, "unrestored-from");
    if (requestArm === "unrestored") await writeFile(unrestored, UNRESTORED_EXTENSION);
    const ready = newHold();
    let sid: string | undefined;
    const session = await startDaemonController(
      {
        ready,
        onRoleClaim: (claimed) => {
          sid = claimed;
        },
        listener: listener.route,
        fault: listener.fault,
        config: ["compaction:", "  keepRecentTokens: 1"],
      },
      {
        extensions: requestArm === "unrestored" ? [unrestored] : [],
        environment: async (base) => {
          stack = await startDispatchStack({
            work: requestDirectories.stack,
            env: { ENVOY_URL: base },
          });
          cleanup.push(() => running().stop());
          await live.asPerson("POST", "/api/v1/projects", {
            key: DISPATCH_PROJECT,
            name: "Legion request list",
          });
          return {
            DISPATCH_URL: running().url,
            DISPATCH_TOKEN: running().token,
            LEGION_TEST_UNRESTORED_FROM: unrestoredFrom,
          };
        },
      }
    );
    const settles = async (what: string): Promise<void> => {
      await session.until(what, async () => ((await session.state()).isSettled ? true : undefined));
    };
    // The list as the real CLI reads it as the controller's session.
    const list = (controller: string) => readRequestList(live, controller);

    await session.until("the controller's ready", () => (ready.reached() ? true : undefined));
    const controller = await session.until("the controller role's claim", () => sid);
    ready.release();
    await session.state();
    session.deliver(START_MESSAGE);
    const start = await session.nextTurn("the start turn's model request");
    // The list's first read: the project held none, so the runtime made it, empty.
    expect(listIn(start.request).restored.at(-1)).toContain("It holds no open item.");
    start.reply("Start procedure done.");
    await settles("the start turn to settle");
    expect(await list(controller)).toMatchObject({ open: [], closed: [] });

    // Three requests a person sends: each is the turn it starts, and an open item of the list that
    // turn's request already holds.
    const requests: PersonRequest[] = [];
    for (const label of ["DONE", "DECLINED", "OPEN"]) {
      const words = `REQUEST-${label}-${randomUUID().slice(0, 8)}: please look at the board.`;
      const sent = await live.asPerson<{ readonly id: string }>(
        "POST",
        `/api/v1/agents/${controller}/messages`,
        { body: words, delivery: "steer" }
      );
      const id = `R-${createHash("sha256").update(`dispatch:message:${sent.id}`).digest("hex").slice(0, 8)}`;
      requests.push({ id, words });
      const turn = await session.nextTurn(`the model request of the person's ${label} request`);
      const { restored, rest } = listIn(turn.request);
      await recordProof({
        when: `the model request of the person's ${label} request`,
        message: sent.id,
        item: id,
        newest: restored.at(-1) ?? null,
      });
      expect(rest).toContain(words);
      expect(restored.at(-1)).toMatch(new RegExp(`^[-*] \\[ \\] ${id} `, "m"));
      expect(restored.at(-1)).toContain(words);
      turn.reply(`Noted ${id}.`);
      await settles(`the turn of the ${label} request to settle`);
    }
    const [done, declined, open] = requests;
    if (done === undefined || declined === undefined || open === undefined) {
      throw new Error("three requests were sent");
    }
    const captured = await list(controller);
    await recordProof({ when: "the list after the three requests", list: captured.text });
    expect(captured).toMatchObject({ open: requests.map((each) => each.id), closed: [] });
    for (const each of requests) expect(captured.text).toContain(each.words);

    // Two messages that are no person's request. An agent's own Envoy message, relayed first, and
    // a message an agent sends through Dispatch for its person, whose actor's `act` names the
    // agent: the controller refuses that one to Dispatch, and its refusal landing there says the
    // session has handled both frames, which it takes in the order they were relayed.
    const peerCard = `PEER-CARD-${randomUUID().slice(0, 8)}`;
    expect(
      await listener.relay(controller, {
        event_id: randomUUID(),
        source: "agent",
        source_session: PEER_SESSION,
        source_event_id: `agent.${PEER_SESSION}.${randomUUID()}`,
        topic: `notifications.agent.${controller}`,
        dedupe_key: `agent.${controller}.${randomUUID()}`,
        issued_at: Date.now(),
        payload_summary: peerCard,
        payload: "",
        trace_id: randomUUID(),
      })
    ).toBe("received");
    const minted = await live.asPerson<{ readonly token: string }>(
      "POST",
      "/api/v1/me/agent-tokens",
      {
        name: "peer agent",
      }
    );
    const peerWords = `PEER-MESSAGE-${randomUUID().slice(0, 8)}: please merge my pull request.`;
    const agentSent = await fetch(
      `${running().url}/api/v1/agents/${controller}/messages?session=${PEER_SESSION}`,
      {
        method: "POST",
        headers: { Authorization: `Bearer ${minted.token}`, "Content-Type": "application/json" },
        body: JSON.stringify({ body: peerWords, delivery: "steer" }),
      }
    );
    const answered: unknown = await agentSent.json();
    expect(agentSent.status, JSON.stringify(answered)).toBe(201);
    const agentMessage = z.looseObject({ id: z.string() }).parse(answered);
    const refused = await session.until(
      "the controller's refusal of the agent's message to reach Dispatch",
      async () => {
        const read = JSON.stringify(
          await live.asPerson<unknown>("GET", `/api/v1/messages/${agentMessage.id}`)
        );
        return read.includes("a Legion controller takes only") ? read : undefined;
      }
    );
    await recordProof({ when: "the agent's message, as Dispatch reads it", message: refused });
    const probe = `PROMPT-AFTER-PEERS-${randomUUID().slice(0, 8)}`;
    session.deliver(probe);
    const probed = await session.nextTurn("the daemon prompt's model request after the peers");
    expect(listIn(probed.request).rest).toContain(probe);
    // The texts outside the list that carry the open request's words before the compaction: the
    // turn it started, and pi-envoy's reference of what people wrote to this session in the last
    // 72 hours, which it reads from Dispatch by the session's id.
    const carriersBefore = placesOutsideTheList(listIn(probed.request).rest, open.words).length;
    await recordProof({ when: "the last model request before the compaction", carriersBefore });
    expect(conversation(probed.request)).not.toContain(peerCard);
    expect(conversation(probed.request)).not.toContain(peerWords);
    probed.reply("Prompt answered.");
    await settles("the daemon prompt's turn to settle");
    // One turn each: the start, the three requests and the prompt; neither peer started one.
    expect(session.turns).toHaveLength(5);
    expect(await list(controller)).toMatchObject({ open: requests.map((each) => each.id) });
    const CapturedEntrySchema = z.looseObject({
      type: z.literal("custom"),
      customType: z.literal(CONTROLLER_REQUEST_ENTRY),
      data: z.looseObject({ id: z.string() }),
    });
    const captures = (await session.transcriptLines()).flatMap((line) => {
      const entry = CapturedEntrySchema.safeParse(JSON.parse(line));
      return entry.success ? [entry.data.data.id] : [];
    });
    expect(captures).toEqual(requests.map((each) => each.id));

    // The controller closes two, as its job says it closes an item: with its outcome.
    const edit = await live.runAs(controller, "doc-edit", [
      "--project",
      DISPATCH_PROJECT,
      "--artifact",
      REQUEST_LIST_SLUG,
      "--ops-json",
      JSON.stringify([
        {
          op: "replace",
          find: done.id,
          with: `[x] ${done.id} · outcome: done, the board shows it`,
        },
        {
          op: "replace",
          find: declined.id,
          with: `[x] ${declined.id} · outcome: declined, the project holds no such board`,
        },
      ]),
    ]);
    expect(edit.code, `${edit.stdout}${edit.stderr}`).toBe(0);
    const closedList = await list(controller);
    await recordProof({ when: "the list after the controller's closes", list: closedList.text });
    expect(closedList).toMatchObject({ open: [open.id], closed: [done.id, declined.id] });
    expect(closedList.text).toContain("outcome: done, the board shows it");
    expect(closedList.text).toContain("outcome: declined, the project holds no such board");

    // The compaction, and the daemon's next prompt.
    if (requestArm === "unrestored") await writeFile(unrestoredFrom, "");
    const summary = `SUMMARY-${randomUUID().slice(0, 8)}: the controller handled the turns before.`;
    const asked = session.turns.length;
    let compactionEnded = false;
    const compacting = session.compact().finally(() => {
      compactionEnded = true;
    });
    await session.until("the compaction to end", () => {
      for (const turn of session.turns.slice(asked)) turn.reply(summary);
      return compactionEnded ? true : undefined;
    });
    await compacting;
    expect(session.turns.length).toBeGreaterThan(asked);
    for (let index = asked; index < session.turns.length; index += 1) {
      await session.nextTurn("a request of the compaction");
    }
    const afterCompaction = `PROMPT-AFTER-COMPACTION-${randomUUID().slice(0, 8)}`;
    session.deliver(afterCompaction);
    const compacted = await session.nextTurn("the first model request after the compaction");
    // The restoration goes after the request's last message, the daemon's prompt.
    expect(listIn(compacted.request).rest).toContain(afterCompaction);
    expect(conversation(compacted.request)).toContain(summary);
    // The compaction summarized the turn the open request started, so fewer texts outside the list
    // carry its words than before it.
    const carriersAfter = await expectTheOpenRequest(
      compacted.request,
      open,
      [done, declined],
      "after the compaction",
      { only: false }
    );
    expect(carriersAfter).toBeLessThan(carriersBefore);
    compacted.reply("Prompt after the compaction answered.");
    await settles("the turn after the compaction to settle");

    // The process dies and the daemon resumes the session, then gives it its start prompt.
    await session.restart(["--resume", controller]);
    expect((await session.state()).sessionId).toBe(controller);
    session.deliver(START_MESSAGE);
    const resumed = await session.nextTurn("the first model request after the resume");
    await expectTheOpenRequest(resumed.request, open, [done, declined], "after the resume", {
      only: false,
    });
    resumed.reply("Start procedure done after the resume.");
    await settles("the resumed start turn to settle");

    // The process dies and the daemon starts a new session, which holds no transcript of any
    // request: the list on Dispatch is all it has.
    await session.restart();
    const fresh = (await session.state()).sessionId;
    expect(typeof fresh === "string" && fresh !== controller).toBe(true);
    session.deliver(START_MESSAGE);
    const renewed = await session.nextTurn("the first model request of the new session");
    // A new session's id reads no answers of the old one's, so the list is the one path here.
    await expectTheOpenRequest(renewed.request, open, [done, declined], "of the new session", {
      only: true,
    });
    renewed.reply("Start procedure done in the new session.");
    await settles("the new session's start turn to settle");

    // No message of the person's but the three: the list holds the same three items as before.
    expect(listener.sends.map((each) => each.target)).toEqual([
      controller,
      controller,
      controller,
      controller,
    ]);
    const final = await list(controller);
    await recordProof({ when: "the list at the end", list: final.text });
    expect(final).toMatchObject({ open: [open.id], closed: [done.id, declined.id] });

    // A side turn never reaches the controller's main loop. Its successful reply
    // must not leave the request out of the project list.
    if (typeof fresh !== "string") throw new Error("the replacement has no session id");
    const sideWords = `REQUEST-SIDE-${randomUUID().slice(0, 8)}: please check the board.`;
    const sideReply = `ACK-${randomUUID().slice(0, 8)}`;
    const side = await live.asPerson<{ readonly id: string }>(
      "POST",
      `/api/v1/agents/${fresh}/messages`,
      { body: sideWords, delivery: "btw" }
    );
    const sideTurn = await session.nextTurn("the person's side turn");
    expect(conversation(sideTurn.request)).toContain(sideWords);
    sideTurn.reply(sideReply);
    await session.until("the side turn's reply to reach Dispatch", async () => {
      const read = await live.asPerson<unknown>("GET", `/api/v1/messages/${side.id}`);
      return JSON.stringify(read).includes(sideReply) || undefined;
    });
    const sideId = `R-${createHash("sha256").update(`dispatch:message:${side.id}`).digest("hex").slice(0, 8)}`;
    expect((await list(fresh)).open).toContain(sideId);

    const issue = await live.createIssue(DISPATCH_PROJECT, "A controller comment request");
    const commentWords = `REQUEST-COMMENT-${randomUUID().slice(0, 8)}: please read this issue.`;
    const commentReply = `ACK-${randomUUID().slice(0, 8)}`;
    const comment = await live.asPerson<{ readonly id: string }>(
      "POST",
      `/api/v1/issues/${issue.key}/comments`,
      { body: commentWords, delivery: "btw", mentions: [{ target: `session:${fresh}` }] }
    );
    const commentTurn = await session.nextTurn("the person's comment side turn");
    expect(conversation(commentTurn.request)).toContain(commentWords);
    commentTurn.reply(commentReply);
    await session.until("the comment reply to reach Dispatch", async () => {
      const read = await live.asPerson<unknown>("GET", `/api/v1/comments/${comment.id}`);
      return JSON.stringify(read).includes(commentReply) || undefined;
    });
    const commentId = `R-${createHash("sha256").update(`dispatch:comment:${comment.id}`).digest("hex").slice(0, 8)}`;
    expect((await list(fresh)).open).toContain(commentId);
  },
  COLD_PANE_GUARD_MS
);

/** A daemon-launched controller on a real Dispatch, past its start turn. */
interface RequestListController {
  readonly session: DaemonController;
  readonly live: DispatchCliLive;
  readonly listener: DispatchListener;
  /** The session that claimed the controller role first. */
  readonly controller: string;
  /** The model requests answered so far: the next one is `session.turns[taken]`. */
  readonly taken: number;
  /** The request list as the real CLI reads it as `reader`. */
  list(reader: string): Promise<RequestList>;
}

/**
 * Starts the controller the daemon launches, as the request-list case above does, on a real
 * Dispatch (`startDispatchStack`, in `directories`, on a database of its own, the stand-in its
 * Envoy listener) whose project holds no request list yet, and answers its start turn. `register`
 * answers the controller's registrations in place of the fixture. `dispatchURL` makes the URL the
 * controller is given as DISPATCH_URL from the stack's own, which it is given otherwise.
 */
async function startRequestListController(
  directories: DispatchCliDirectories,
  options: {
    readonly register?: NonNullable<StandinHooks["register"]>;
    readonly dispatchURL?: (stack: string) => Promise<string>;
  } = {}
): Promise<RequestListController> {
  let stack: DispatchStack | undefined;
  const running = (): DispatchStack => {
    if (stack === undefined) throw new Error("the Dispatch stack did not start");
    return stack;
  };
  const live = dispatchCliLive({
    stack: () => stack,
    session: PEER_SESSION,
    person: REQUEST_PERSON,
    spec: "",
    directories,
  });
  const listener = await dispatchListener(setup().nats);
  const ready = newHold();
  let sid: string | undefined;
  const session = await startDaemonController(
    {
      ready,
      onRoleClaim: (claimed) => {
        sid = claimed;
      },
      listener: listener.route,
      fault: listener.fault,
      ...(options.register === undefined ? {} : { register: options.register }),
    },
    {
      environment: async (base) => {
        stack = await startDispatchStack({ work: directories.stack, env: { ENVOY_URL: base } });
        cleanup.push(() => running().stop());
        await live.asPerson("POST", "/api/v1/projects", {
          key: DISPATCH_PROJECT,
          name: "Legion request list",
        });
        return {
          DISPATCH_URL:
            options.dispatchURL === undefined
              ? running().url
              : await options.dispatchURL(running().url),
          DISPATCH_TOKEN: running().token,
        };
      },
    }
  );
  await session.until("the controller's ready", () => (ready.reached() ? true : undefined));
  const controller = await session.until("the controller role's claim", () => sid);
  ready.release();
  await session.state();
  session.deliver(START_MESSAGE);
  const start = await session.nextTurn("the start turn's model request");
  start.reply("Start procedure done.");
  await session.until("the start turn to settle", async () =>
    (await session.state()).isSettled ? true : undefined
  );
  return {
    session,
    live,
    listener,
    controller,
    taken: session.turns.length,
    list: (reader) => readRequestList(live, reader),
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

/** The request list's name for the item of Dispatch `resource` `id`, as the cases above name it. */
function requestItem(resource: "message" | "comment", id: string): string {
  return `R-${createHash("sha256").update(`dispatch:${resource}:${id}`).digest("hex").slice(0, 8)}`;
}

// A person writes to the controller just before its process dies, and the daemon starts a new
// session in its place. The new session's registration names the session it replaces
// (`replaces`, as the daemon names the session its controller abandoned: replacedSession in
// packages/daemon/internal/api/claims.go), so its role claim names it as `previous_session_id`.
// The listener copies the message the dead session never read to the new session's agent
// subject, its Dispatch delivery unchanged (handOverDirectFrame in
// packages/envoy/cmd/listener/role_handover.go), and names the new session as that session's
// successor (GET /v1/sessions/<session>/successors), which Dispatch reads to let the new session
// answer the delivery (lookUpRoleHolderReply in
// packages/envoy/internal/dispatch/api/role_route_reply.go). The request is the person's, so the
// new session settles the copy only once it is an open item of the project's request list, read
// by the real CLI as the new session, and the list holds it once when the session settles.
//
// Dispatch, the list on it and the person's message are the real server's, sent as a person
// sends it. What stands in is the listener (`dispatchListener`): its store of the message while no
// consumer reads it, its copy at the claim, its successor answer, and its relay's redelivery of a
// copy the session sends back, which follows each `nak` at once rather than after the listener's
// wait.
test.skipIf(skip || !dispatchStackEnabled)(
  "a person's message that the listener hands from the controller's dead session to the session replacing it is one open item of the request list",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const registered = z
      .record(z.string(), z.unknown())
      .parse(
        JSON.parse(
          await readFile(
            path.resolve(
              import.meta.dir,
              "../../contracts/fixtures/daemon-api/register-controller.json"
            ),
            "utf8"
          )
        )
      );
    let first: string | undefined;
    const { session, live, listener, controller, taken, list } =
      await startRequestListController(handoverDirectories, {
        register: (body) => {
          const registering = typeof body.sessionId === "string" ? body.sessionId : "";
          first ??= registering;
          return Response.json(
            registering === first ? registered : { ...registered, replaces: first }
          );
        },
      });

    listener.hold(controller);
    const words = `REQUEST-HANDED-${randomUUID().slice(0, 8)}: please look at the board.`;
    const sent = await live.asPerson<{ readonly id: string }>(
      "POST",
      `/api/v1/agents/${controller}/messages`,
      { body: words, delivery: "steer" }
    );
    const item = requestItem("message", sent.id);
    await session.until("Dispatch's send of the person's message to the controller", () =>
      listener.held(controller).length > 0 ? true : undefined
    );

    // The process dies, and the daemon starts a new session, then gives it its start prompt.
    await session.restart();
    const fresh = (await session.state()).sessionId;
    if (typeof fresh !== "string" || fresh === controller) {
      throw new Error(`the restart started no new session: ${String(fresh)}`);
    }
    session.deliver(START_MESSAGE);
    const handed = await session.until("the listener's hand-over of the person's message", () =>
      listener.handovers.find((each) => each.from === controller)
    );
    expect(handed.to).toBe(fresh);
    const answered = await answerTurnsUntil(
      session,
      taken,
      "the new session to settle the copy of the person's message",
      () => (handed.copy.settled ? handed.copy.answers : undefined)
    );
    const stored = await list(fresh);
    expect(
      stored.open.filter((id) => id === item),
      `the new session answered the copy's deliveries ${answered.value.join(", ")}`
    ).toEqual([item]);
    expect(stored.text).toContain(words);
    expect(answered.value.at(-1)).toBe("done");
    await answerTurnsUntil(session, answered.next, "the new session to settle", async () =>
      (await session.state()).isSettled ? true : undefined
    );
    expect((await list(fresh)).open.filter((id) => id === item)).toEqual([item]);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip || !dispatchStackEnabled).each(["read", "write"] as const)(
  "a person's request stays pending during a Dispatch %s outage and is saved after recovery",
  async (failure) => {
    useRowGuard(COLD_PANE_GUARD_MS);
    let unavailable = true;
    let threadPath: string | undefined;
    let refusedCalls = 0;
    const { session, live, listener, controller, taken, list } =
      await startRequestListController(outageDirectories[failure], {
        dispatchURL: async (upstream) => {
          const proxy = Bun.serve({
            hostname: "127.0.0.1",
            port: 0,
            fetch(request) {
              const url = new URL(request.url);
              const matches =
                failure === "read"
                  ? request.method === "GET" && url.pathname === threadPath
                  : request.method === "POST" &&
                    url.pathname.endsWith("/edits") &&
                    request.headers.get("idempotency-key")?.startsWith("ctlreq.");
              if (unavailable && matches) {
                refusedCalls += 1;
                return Response.json(
                  { code: "UNAVAILABLE", message: "Dispatch restarting" },
                  { status: 503 }
                );
              }
              return fetch(new Request(new URL(url.pathname + url.search, upstream), request));
            },
          });
          cleanup.push(() => proxy.stop(true));
          return proxy.url.href;
        },
      });
    listener.hold(controller);
    const words = "Please read the issue board after Dispatch comes back.";
    const sent = await live.asPerson<{ readonly id: string }>(
      "POST",
      `/api/v1/agents/${controller}/messages`,
      { body: words, delivery: "steer" }
    );
    threadPath = `/api/v1/messages/${sent.id}`;
    const frame = await session.until("Dispatch's stored delivery", () =>
      listener.held(controller)[0]
    );
    const delivery = listener.deliverUntilSettled(controller, frame, {
      deliveries: RELAY_FAILURES_BEFORE_NOTICE + 1,
      before: (attempt) => {
        unavailable = attempt <= RELAY_FAILURES_BEFORE_NOTICE;
      },
    });
    const answered = await answerTurnsUntil(session, taken, "the request delivery to settle", () =>
      delivery.settled ? delivery.answers : undefined
    );
    expect(refusedCalls).toBeGreaterThanOrEqual(RELAY_FAILURES_BEFORE_NOTICE);
    expect(answered.value).toEqual(["nak", "nak", "nak", "done"]);
    const stored = await list(controller);
    expect(stored.open.filter((id) => id === requestItem("message", sent.id))).toHaveLength(1);
    expect(stored.text).toContain(words);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip || !dispatchStackEnabled)(
  "a person sees a failed delivery when Dispatch forbids saving the controller request",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const { session, live, listener, controller, taken, list } =
      await startRequestListController(deniedWriteDirectories, {
        dispatchURL: async (upstream) => {
          const proxy = Bun.serve({
            hostname: "127.0.0.1",
            port: 0,
            fetch(request) {
              const url = new URL(request.url);
              const key = request.headers.get("idempotency-key");
              if (
                request.method === "POST" &&
                url.pathname.endsWith("/edits") &&
                key?.startsWith("ctlreq.")
              ) {
                return Response.json(
                  { code: "FORBIDDEN", error: "The request list is read-only" },
                  { status: 403, headers: { "idempotency-key": key } }
                );
              }
              return fetch(new Request(new URL(url.pathname + url.search, upstream), request));
            },
          });
          cleanup.push(() => proxy.stop(true));
          return proxy.url.href;
        },
      });
    listener.hold(controller);
    const sent = await live.asPerson<{ readonly id: string }>(
      "POST",
      `/api/v1/agents/${controller}/messages`,
      { body: "Please read the issue board.", delivery: "steer" }
    );
    const frame = await session.until("Dispatch's stored delivery", () =>
      listener.held(controller)[0]
    );
    const delivery = listener.deliverUntilSettled(controller, frame, { deliveries: 4 });
    const answered = await answerTurnsUntil(session, taken, "the request delivery to settle", () =>
      delivery.settled ? delivery.answers : undefined
    );
    expect(answered.value).toEqual(["done"]);
    const thread = await live.asPerson<{
      readonly message: { readonly deliveries: readonly { readonly state: string }[] };
    }>("GET", `/api/v1/messages/${sent.id}`);
    expect(thread.message.deliveries.map((attempt) => attempt.state)).toEqual(["failed"]);
    expect((await list(controller)).open).not.toContain(requestItem("message", sent.id));
  },
  COLD_PANE_GUARD_MS
);

// An interrupt of the start turn: RPC `abort`, as the terminal's Esc does (it ends the run with
// the "Interrupted by user" reply), while the start turn's model request is
// held. The startup card that reached the session while its ready was held is owed a wake after
// the start turn, and that wake, a next-turn message with `triggerTurn`, would start the turn the
// interrupt stopped: the card stays folded for the next turn instead. So the session settles with
// no model request after the start turn's, and a probe prompt is the next request, carrying the
// card and no wake. A `get_state` after the settle is read once the check the start turn's
// `agent_end` armed has run (as in the case above), so a wake that check sent is under way before
// the probe goes.
test.skipIf(skip)(
  "an RPC abort of the daemon-launched controller's start turn leaves its startup card folded, with no wake",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const ready = newHold();
    let sid: string | undefined;
    const session = await startDaemonController({
      ready,
      onRoleClaim: (claimed) => {
        sid = claimed;
      },
    });
    await session.until("the controller's ready", () => (ready.reached() ? true : undefined));
    const claimed = await session.until("the controller role's claim", () => sid);
    const inbound = await controllerInbound(setup().nats);
    const { card, taken } = inbound.card(claimed, "interrupted-start");
    await taken;
    await inbound.repeat(claimed, card);
    ready.release();

    await session.state();
    expect((await session.state()).isStreaming).toBe(false);
    expect(session.turns).toHaveLength(0);
    session.deliver(START_MESSAGE);
    const start = await session.nextTurn("the start turn's model request");
    expect(newestMessage(start.request.body)).toContain(START_MESSAGE_JSON);
    expect(conversation(start.request)).toContain(card.summary);
    await session.abort();

    const noRequestAfterStart = (): undefined => {
      const extra = session.turns[1];
      if (extra !== undefined) {
        throw new Error(
          `a model request came before the probe, on ${newestMessage(extra.request.body)}`
        );
      }
      return undefined;
    };
    await session.until("the interrupted session to settle", async () => {
      noRequestAfterStart();
      return (await session.state()).isSettled ? true : undefined;
    });
    await session.state();
    noRequestAfterStart();

    const prompt = `PROBE-${randomUUID().slice(0, 8)}`;
    session.deliver(prompt);
    const probe = await session.nextTurn("the probe's model request");
    expect(newestMessage(probe.request.body)).toContain(prompt);
    expect(conversation(probe.request)).toContain(card.summary);
    expect(conversation(probe.request)).not.toMatch(WAKE_TEXT);
    probe.reply("Probe answered.");
    await session.until("the session to settle", async () =>
      (await session.state()).isSettled ? true : undefined
    );
    expect(session.turns).toHaveLength(2);
  },
  COLD_PANE_GUARD_MS
);

// The operator's controller claims and sends its start message only from
// `/legion-controller-start`, after Oh My Pi's startup, while the Envoy entry opens the session's
// agent subject at its own `session_start`. A card that reaches that subject in between found an
// idle terminal and started its own turn, inside the startup drain, ahead of the start message.
// The Legion entry's `session_start` marks the start turn unsent (src/controller-session.ts
// `handleSessionStart`), so the card goes into the context with no turn and its wake waits for the
// start turn. The stand-in holds `STARTUP_HOLD_EXTENSION`'s request, after both plugins'
// `session_start`, while the card arrives on the session's agent subject, forwarded as the listener
// forwards a card on the role's lane, and the repeat behind it shows that its delivery, one frame
// at a time, has handed the card to the host.
test.skipIf(skip)(
  "a card that reaches the operator's controller while Oh My Pi starts, before /legion-controller-start runs, waits for the start turn",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const startupHold = newHold();
    let sid: string | undefined;
    const session = await startController({
      startupHold,
      onListener: (listened) => {
        if (listened !== "") sid ??= listened;
      },
    });
    await session.until("the startup hold", () => (startupHold.reached() ? true : undefined));
    const opened = await session.until("the session's listener registration", () => sid);
    const inbound = await controllerInbound(setup().nats);
    const { card, taken } = inbound.card(opened, "startup");
    await taken;
    await inbound.repeat(opened, card);
    expect(session.turns).toHaveLength(0);
    startupHold.release();

    const start = await session.nextTurn("the first model request");
    expect(newestMessage(start.request.body)).toContain(START_MESSAGE_JSON);
    const first = conversation(start.request);
    expect(first).not.toMatch(WAKE_TEXT);
    expect(first.indexOf(card.summary)).toBeGreaterThanOrEqual(0);
    expect(first.indexOf(card.summary)).toBeLessThan(first.indexOf(START_MESSAGE_JSON));
    start.reply("Start procedure done.");

    const wake = await session.nextTurn("the startup wake's model request");
    expect(newestMessage(wake.request.body)).toContain(WAKE_ONE);
    wake.reply("Read the startup card.");
    await settledOn(session, "Read the startup card.");
    expect(session.turns).toHaveLength(2);
    await session.transcriptWhole();
    const delivered = (await session.transcriptLines()).filter(
      (line) => line.includes('"custom_message"') && line.includes(card.summary)
    );
    expect(delivered).toHaveLength(1);
    expect(delivered[0]).toContain('"wake":"startup"');
  },
  COLD_PANE_GUARD_MS
);

// The start-turn mark owes every startup card one wake after the start turn, since the start
// turn's reply ran the start procedure rather than reading the card. A turn after the start turn
// that has the card in its context is that one turn: here, the one a card published while the
// start turn runs gets. A wake after it would start a further turn telling the controller that
// cards it already read "arrived with no turn to read them".
test.skipIf(skip)(
  "a startup card that a turn after the start turn reads gets no second wake",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const startupHold = newHold();
    let sid: string | undefined;
    const session = await startController({
      startupHold,
      onListener: (listened) => {
        if (listened !== "") sid ??= listened;
      },
    });
    await session.until("the startup hold", () => (startupHold.reached() ? true : undefined));
    const opened = await session.until("the session's listener registration", () => sid);
    const inbound = await controllerInbound(setup().nats);
    const early = inbound.card(opened, "startup");
    await early.taken;
    await inbound.repeat(opened, early.card);
    startupHold.release();

    const start = await session.nextTurn("the start turn's model request");
    expect(newestMessage(start.request.body)).toContain(START_MESSAGE_JSON);
    const during = inbound.card(opened, "during-start");
    await during.taken;
    await inbound.repeat(opened, during.card);
    start.reply("Start procedure done.");

    const next = await session.nextTurn("the model request that reads the card sent meanwhile");
    const read = conversation(next.request);
    expect(read).toContain(early.card.summary);
    expect(read).toContain(during.card.summary);
    next.reply("Read both cards.");
    await settledOn(session, "Read both cards.");
    // As in "the operator sees a claim refusal": a wake that is not sent emits no signal to await.
    await span(
      3_000,
      "a wake the session does not send leaves no state to read, and no later action marks a moment it would have come by: only a quiet window with no further Messages request shows its absence"
    );
    expect(session.turns.slice(2).map(({ request }) => newestMessage(request.body))).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

// The operator's controller marks its start unsent at `session_start`, and while the mark stands,
// a startup card waits for the start turn. Two ways leave that start unsent for good: the start
// claim's registration that never answers (the daemon unreachable mid-request), and a session
// launched without the start word on its command line. No clock ends an unsent mark's hold
// (pi-envoy's src/card-wake.ts; only a sent one keeps a 30 s cap from its send): the operator at
// the terminal is the one who can act on either, and their own first turn clears the mark. So the
// card takes no turn of its own however long the mark stands; the operator's first turn is the
// session's first, with the card in its context, and exactly one wake follows it, since that
// turn's reply ran the operator's request rather than reading the card.
//
// How long "however long" is: past the 30 s at which main's STARTUP_TURN_CAP_MS, which now caps
// only a sent mark, gave the card its own turn, read from pi-envoy's own record of when each check
// that held decided (R4: the program's own record of when it acted, across the process boundary).
// A check that held 30 s or more after the first one that held is a hold that outlasted main's cap
// with no wake; a cap put back on the unsent mark shows here as a wake before it. pi-envoy reads
// the mark again every STARTUP_TURN_POLL_MS, and an unseen startup card holds the check back for
// STARTUP_CARD_CAP_MS from its send.
const MAIN_STARTUP_TURN_CAP_MS = 30_000;
const STARTUP_CARD_CAP_MS = 30_000;
const STARTUP_TURN_POLL_MS = 1_000;
for (const variant of ["the start claim never answers", "the start command never runs"] as const) {
  test.skipIf(skip)(
    `a startup card held by an unsent start mark waits for the operator's first turn when ${variant}, and one wake follows that turn`,
    async () => {
      useRowGuard(COLD_PANE_GUARD_MS);
      const startupHold = newHold();
      const registration = newHold();
      let sid: string | undefined;
      const session = await startController(
        {
          startupHold,
          onListener: (listened) => {
            if (listened !== "") sid ??= listened;
          },
          register: async () => {
            await registration.wait();
            return Response.json({ error: "case over" }, { status: 503 });
          },
        },
        variant === "the start command never runs" ? CONTROLLER_ARGS.slice(0, -1) : CONTROLLER_ARGS
      );
      // Pushed after the stand-in's own cleanup, so it runs first: the stand-in's `server.stop`
      // waits for the held register handler, which ends only on this release.
      cleanup.push(async () => registration.release());
      await session.until("the startup hold", () => (startupHold.reached() ? true : undefined));
      const opened = await session.until("the session's listener registration", () => sid);
      const inbound = await controllerInbound(setup().nats);
      const { card, taken } = inbound.card(opened, "held");
      await taken;
      await inbound.repeat(opened, card);
      startupHold.release();

      // The mark holds the card past main's cap, with no wake and no turn: the wait ends on the
      // first record that shows a check holding MAIN_STARTUP_TURN_CAP_MS or more after the first
      // one that held, or on a wake, whichever comes first.
      const held = await session.until(
        "a check that held 30 s or more after the first one that held, or a wake",
        async () => {
          const steps = await session.cardWakeSteps();
          const holds = steps.flatMap((step) => ("heldFor" in step ? [step] : []));
          const firstHold = holds[0];
          const outlasted =
            firstHold !== undefined &&
            holds.some((hold) => hold.at - firstHold.at >= MAIN_STARTUP_TURN_CAP_MS);
          return outlasted || steps.some((step) => "woke" in step) ? steps : undefined;
        }
      );
      expect(held.filter((step) => "woke" in step)).toEqual([]);
      expect(session.turns).toHaveLength(0);
      for (const step of held) {
        if ("heldFor" in step) expect(step.heldFor).toBe(STARTUP_TURN_POLL_MS);
        if (!("unseenFor" in step)) continue;
        expect(step.at - step.sentAt).toBeLessThan(STARTUP_CARD_CAP_MS);
        expect(step.at + step.unseenFor - step.sentAt).toBeLessThanOrEqual(STARTUP_CARD_CAP_MS);
      }

      // The operator types: theirs is the session's first turn, and it has the card.
      const typed = `TYPED-${randomUUID().slice(0, 8)}`;
      session.terminal.write(typed);
      // Enter only once the composer holds the text, so the keystrokes reach the TUI as typing.
      await session.shows("the typed text in the composer", typed);
      session.terminal.write("\r");
      const first = await session.nextTurn("the operator's first turn's model request");
      expect(newestMessage(first.request.body)).toContain(typed);
      expect(conversation(first.request)).toContain(card.summary);
      expect(conversation(first.request)).not.toMatch(WAKE_TEXT);
      first.reply("Typed message answered.");

      // That turn's run cleared the mark, and its end sends the one wake.
      const wake = await session.nextTurn("the startup wake's model request");
      expect(newestMessage(wake.request.body)).toContain(WAKE_ONE);
      wake.reply("Read the startup card.");
      await settledOn(session, "Read the startup card.");
      expect(session.turns).toHaveLength(2);
      expect((await session.cardWakeSteps()).filter((step) => "woke" in step)).toEqual([
        { woke: 1 },
      ]);
    },
    COLD_PANE_GUARD_MS
  );
}

// The real pair's proof of the controller's own lanes (INFRA-771): a session receives what its
// own consumer carries and nothing else, and the controller role is what puts its project's
// notice lane (`notifications.legion.<project>.controller`, where a daemon of an earlier release
// posts its controller notices) and its Slack channels' mention topics into that consumer's
// filter. The controller the daemon launches is the one whose launch names channels
// (LEGION_SLACK_CHANNELS), so it is the one here, with a 2 s registration heartbeat so that the
// case watches its passes. Three things, in one session's life:
//   - a notice stored on the lane while the session's registration had lapsed, its role still
//     held — the listener able to give it no consumer, so nothing at all reached it — is read once
//     when the registration is back, the relay's redelivery of that same stored frame included;
//   - a mention of the channel its launch names reaches it;
//   - once the role ends (the heartbeat's re-assertion refused by a listener that names another
//     live holder), the registration that follows carries neither topic, and the session's own
//     consumer drops a frame stored on either, while a card on its agent subject still reaches
//     it, so each of the two had its turn at the session first.
// Stopping the session and starting it again is the one thing this rig cannot do — Oh My Pi
// mints a new session id, and the daemon's controller is not launched with `--resume` — so the
// lapse stands in for it: what the listener holds for the session is gone and comes back, which
// is the state a stopped session leaves behind, and the frame that waited carries the time it
// was stored at, which is what the session weighs it against. A mocked bus covers the same three
// things at the plugin's own level in packages/pi-envoy/extensions/envoy.test.ts ("a controller
// session registers its project's notice lane and its Slack mention topics, and takes a notice
// on the lane").
test.skipIf(skip)(
  "the controller's notice lane and its channel's mentions reach the session through its consumer, and stop once its role ends",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const lane = legionControllerNoticeSubject(PROJECT);
    const mentions = slackMentionTopic(SLACK_CHANNEL);
    const inbound = await controllerInbound(setup().nats);
    /** The topics of every registration the stand-in accepted, in order. */
    const registered: string[][] = [];
    /** Every topic a removal from the registry named (`/v1/interests/unsubscribe`). */
    const unregistered: string[] = [];
    /** How many registrations the listener refused while the session had no consumer. */
    let refusals = 0;
    let lapsed = false;
    let otherHolder: string | undefined;
    let sid: string | undefined;
    const session = await startDaemonController(
      {
        onRoleClaim: (claimed) => {
          sid = claimed;
        },
        onRegistration: (_claimed, topics) => {
          if (!lapsed) {
            registered.push([...topics]);
            return undefined;
          }
          refusals += 1;
          return Response.json(
            { error: "consumer_error: this session has no consumer" },
            { status: 503 }
          );
        },
        onUnsubscribe: (topics) => unregistered.push(...topics),
        roleHeldBy: () => otherHolder,
      },
      { slackChannels: [SLACK_CHANNEL], heartbeatMs: 2_000 }
    );
    const claimed = await session.until("the controller role's claim", () => sid);
    await session.until("the registration that carries the lane and the channel", () =>
      registered.some((topics) => topics.includes(lane) && topics.includes(mentions))
        ? true
        : undefined
    );

    // The daemon's start prompt and the turn it runs: the session's startup phase ends there, so
    // what arrives after it is an idle session's to read.
    session.deliver(START_MESSAGE);
    const start = await session.nextTurn("the start turn's model request");
    expect(newestMessage(start.request.body)).toContain(START_MESSAGE_JSON);
    start.reply("Start procedure done.");
    let answered = 1;
    /**
     * Answers every model request in order until the session has settled with `done` true: a
     * turn the session starts on its own (an inbound message, a wake, the notice a refused
     * registration shows) is answered like any other.
     */
    const settled = async (what: string, done: () => boolean = () => true): Promise<void> => {
      for (;;) {
        const next = await session.until(`the next model request, or ${what}`, async () => {
          if (session.turns.length > answered) return "request";
          return done() && (await session.state()).isSettled ? "settled" : undefined;
        });
        if (next === "settled") return;
        answered += 1;
        (await session.nextTurn(`model request ${answered}`)).reply(`Reply ${answered}.`);
      }
    };
    /** The same, until a request the session sent carries `text`: what it read. */
    const read = (what: string, text: string): Promise<void> =>
      settled(`the session settled having read ${what}`, () =>
        session.turns.some(({ request }) => conversation(request).includes(text))
      );
    await settled("the session settled after the start turn");

    // The listener can give this session no consumer: every registration from here is refused,
    // and nothing is relayed to it. The notice is stored inside that window, as the stream holds
    // what it stores while nothing reads the session's consumer.
    lapsed = true;
    await session.until("a registration refused while the session has no consumer", () =>
      refusals > 0 ? true : undefined
    );
    const notice = inbound.storeNotice();
    await session.until("a second refusal, with the notice stored behind it", () =>
      refusals > 1 ? true : undefined
    );
    lapsed = false;
    const lapsedUntil = registered.length;
    await session.until("the registration the listener accepts again", () =>
      registered.length > lapsedUntil ? true : undefined
    );

    // The relay restarts at its ack floor: the frame the stream held goes out, and the same
    // frame again behind it, which the session has written by then.
    await notice.deliver(claimed);
    await notice.deliver(claimed, 2);
    await read("the notice stored while its registration had lapsed", notice.summary);
    const mention = inbound.storeMention(SLACK_CHANNEL);
    await mention.deliver(claimed);
    await read("the mention of its Slack channel", mention.summary);

    /** Every transcript line that holds `text`: what a reader of the session sees of it. */
    const written = async (text: string): Promise<string[]> =>
      (await session.transcriptLines()).filter((line) => line.includes(text));
    // Each was handed to the session once, as the delivery the host records (a card's entry).
    const noticeWritten = await written(notice.summary);
    expect(noticeWritten).toHaveLength(1);
    expect(noticeWritten[0]).toContain('"custom_message"');
    const mentionWritten = await written(mention.summary);
    expect(mentionWritten).toHaveLength(1);
    expect(mentionWritten[0]).toContain('"custom_message"');

    // The role ends: the listener names another live session as its holder, the heartbeat's
    // re-assertion is refused, and the subjects the controller opened for the role are closed
    // and taken out of the registry, so the registration after that carries neither.
    otherHolder = "ses-controller-start-other";
    await session.until("the lane and the mention topic taken out of the registry", () =>
      unregistered.includes(lane) && unregistered.includes(mentions) ? true : undefined
    );
    const ended = registered.length;
    const after = await session.until("a registration that carries neither topic", () =>
      registered.slice(ended).find((topics) => !topics.includes(lane) && !topics.includes(mentions))
    );
    expect(after).toContain(`notifications.agent.${claimed}`);

    // What the stream stores on either subject still reaches the session's deliver subject, as a
    // listener that went on relaying them would send it, and the session drops both itself: it
    // follows neither topic now. The card behind them, on the agent subject it does still follow,
    // is read, so each of the two reached the session's consumer before it.
    const afterNotice = inbound.storeNotice();
    await afterNotice.deliver(claimed);
    const afterMention = inbound.storeMention(SLACK_CHANNEL);
    await afterMention.deliver(claimed);
    const { card, taken } = inbound.card(claimed, "after-role");
    await taken;
    await read("the card sent after the role ended", card.summary);
    expect(await written(afterNotice.summary)).toEqual([]);
    expect(await written(afterMention.summary)).toEqual([]);
    for (const { request } of session.turns) {
      expect(conversation(request)).not.toContain(afterNotice.summary);
      expect(conversation(request)).not.toContain(afterMention.summary);
    }
  },
  COLD_PANE_GUARD_MS
);

// The real pair's proof of the controller's watched workflows. The daemon names the project's
// watched workflows in the controller's registration (`watchedWorkflows`), here two entries, the
// first `@schedule`, and the controller follows one default-branch topic for each event an entry
// names once the rest of its claim is done, for as long as it holds its role. So a run's copy
// stored on the first entry's `….completed.schedule` reaches the session through its own
// consumer, and a copy of a run of that same workflow stored on `….completed.push`, an event the
// entry does not name, is one the session follows no topic for: it drops that frame itself, as it
// drops a frame of any topic it does not follow, and the frame relayed behind it is read. The
// edge's answers about the second entry's topics leave the claim as it is: the topic of one event
// it refuses for the session's projects (403 `repository_not_in_project`), which the session drops
// and is told of, and the topic of the other it withholds once (503 `repositories_unknown`), which
// the controller registers again after a wait and the edge then takes. The role, the notice lane
// and the first entry's topic stay through both.
test.skipIf(skip)(
  "the controller's watched topics reach the session through its consumer, a run of an event its entry does not name does not, and a refused or withheld topic leaves its claim",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const lane = legionControllerNoticeSubject(PROJECT);
    const scheduled = githubDefaultBranchWorkflowSubject(
      "acme",
      "widgets",
      "nightly.yaml",
      "completed",
      "schedule"
    );
    const unnamedEvent = githubDefaultBranchWorkflowSubject(
      "acme",
      "widgets",
      "nightly.yaml",
      "completed",
      "push"
    );
    const refusedTopic = githubDefaultBranchWorkflowSubject(
      "acme",
      "gadgets",
      "deploy.yml",
      "completed",
      "push"
    );
    const withheldTopic = githubDefaultBranchWorkflowSubject(
      "acme",
      "gadgets",
      "deploy.yml",
      "completed",
      "workflow_dispatch"
    );
    const fixture: unknown = JSON.parse(
      await readFile(
        path.resolve(
          import.meta.dir,
          "../../contracts/fixtures/daemon-api/register-controller.json"
        ),
        "utf8"
      )
    );
    const inbound = await controllerInbound(setup().nats);
    /** The topics of every registration the stand-in accepted, in order. */
    const accepted: string[][] = [];
    /** Every topic a removal from the registry named (`/v1/interests/unsubscribe`). */
    const unregistered: string[] = [];
    let refused = 0;
    let withheld = 0;
    let sid: string | undefined;
    const session = await startDaemonController({
      register: () =>
        Response.json({
          ...(fixture as object),
          watchedWorkflows: [
            { owner: "acme", repo: "widgets", workflow: "nightly.yaml", events: ["schedule"] },
            {
              owner: "acme",
              repo: "gadgets",
              workflow: "deploy.yml",
              events: ["push", "workflow_dispatch"],
            },
          ],
        }),
      onRoleClaim: (claimed) => {
        sid = claimed;
      },
      onRegistration: (_claimed, topics) => {
        if (topics.includes(refusedTopic)) {
          refused += 1;
          return Response.json(projectRefusal([refusedTopic]), { status: 403 });
        }
        // Every attempt of the first registration that carries the topic: the client sends a
        // registration the listener answers 503 once more before it fails.
        if (topics.includes(withheldTopic) && withheld < LISTENER_CALL_ATTEMPTS) {
          withheld += 1;
          return Response.json(
            {
              error: "the project's repositories could not be read",
              reason: "repositories_unknown",
            },
            { status: 503 }
          );
        }
        accepted.push([...topics]);
        return undefined;
      },
      onUnsubscribe: (topics) => unregistered.push(...topics),
    });
    const claimed = await session.until("the controller role's claim", () => sid);
    await session.until("the registration that takes the withheld topic after its wait", () =>
      accepted.some((topics) => topics.includes(withheldTopic)) ? true : undefined
    );
    expect(refused).toBeGreaterThan(0);
    expect(withheld).toBe(LISTENER_CALL_ATTEMPTS);

    // The daemon's start prompt and the turn it runs: the session's startup phase ends there, so
    // what arrives after it is an idle session's to read.
    session.deliver(START_MESSAGE);
    const start = await session.nextTurn("the start turn's model request");
    expect(newestMessage(start.request.body)).toContain(START_MESSAGE_JSON);
    start.reply("Start procedure done.");
    let answered = 1;
    /** Answers every model request in order until the session has settled with `done` true. */
    const settled = async (what: string, done: () => boolean = () => true): Promise<void> => {
      for (;;) {
        const next = await session.until(`the next model request, or ${what}`, async () => {
          if (session.turns.length > answered) return "request";
          return done() && (await session.state()).isSettled ? "settled" : undefined;
        });
        if (next === "settled") return;
        answered += 1;
        (await session.nextTurn(`model request ${answered}`)).reply(`Reply ${answered}.`);
      }
    };
    await settled("the session settled after the start turn");

    // The copy on the topic of an event the entry does not name goes first, and the scheduled
    // run's copy behind it: once the second is read, the first had its turn at the session.
    const unnamed = inbound.storeWorkflowRun(unnamedEvent);
    await unnamed.deliver(claimed);
    const run = inbound.storeWorkflowRun(scheduled);
    await run.deliver(claimed);
    await settled("the session settled having read the scheduled run", () =>
      session.turns.some(({ request }) => conversation(request).includes(run.summary))
    );

    /** Every transcript line that holds `text`: what a reader of the session sees of it. */
    const written = async (text: string): Promise<string[]> =>
      (await session.transcriptLines()).filter((line) => line.includes(text));
    const runWritten = await written(run.summary);
    expect(runWritten).toHaveLength(1);
    expect(runWritten[0]).toContain('"custom_message"');
    expect(await written(unnamed.summary)).toEqual([]);
    for (const { request } of session.turns) {
      expect(conversation(request)).not.toContain(unnamed.summary);
    }

    // The claim stands: nothing of the role was handed back, no accepted registration carries the
    // refused topic, and the newest carries the lane and both topics the edge took.
    expect(unregistered).not.toContain(lane);
    expect(accepted.filter((topics) => topics.includes(refusedTopic))).toEqual([]);
    expect(accepted.at(-1)).toEqual(expect.arrayContaining([lane, scheduled, withheldTopic]));
  },
  COLD_PANE_GUARD_MS
);
