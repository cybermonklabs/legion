import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import * as path from "node:path";
import { controllerToken, LISTENER_CALL_ATTEMPTS, ROLE_TOPIC_PREFIX } from "@legion/contracts";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import { CONTROLLER_START_TAG } from "@legion/pi-shared/startup-turn";
import {
  deleteRelayCapturingStreams,
  newestMessage,
  ompNatsGuard,
  ownMessages,
  type RelayConnection,
  relayFirstAnswers,
  sendRelayFrame,
} from "@legion/pi-shared/test/omp-harness";
<<<<<<< a91fd6e5a7acee5d22580fa28f24e6e1b84ef092
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import {
  completeLines,
  endsWhole,
  type Writer,
  writtenLines,
} from "@legion/test-fixtures/transcript-lines";
import { settled, span, until } from "@legion/test-fixtures/wait";
import { type JetStreamManager, jetstreamManager } from "@nats-io/jetstream";
import { type Msg, headers as natsHeaders } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { z } from "zod";
import pkg from "../package.json";
import { REQUEST_LABEL, REREAD_MARKER, SUMMARY_LIMIT } from "../src/controller-open-records";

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
||||||| 2c843cd0ac79b744dff6d68f94af34223fb7e93f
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
import pkg from "../package.json";
import { REQUEST_LABEL, REREAD_MARKER, SUMMARY_LIMIT } from "../src/controller-open-records";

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
=======
import { restartRowGuard, useRowGuard } from "@legion/test-fixtures/deadline";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { completeLines } from "@legion/test-fixtures/transcript-lines";
import { settled, span } from "@legion/test-fixtures/wait";
import {
  connect,
  type JetStreamManager,
  type Msg,
  headers as natsHeaders,
  StringCodec,
} from "nats";
import {
  BUSY,
  BUSY_FIRST_DELAY_MS,
  COLD_PANE_GUARD_MS,
  CONTROLLER_ARGS,
  type ControllerSession,
  conversation,
  createControllerFixture,
  isSettledOn,
  MessageEntrySchema,
  newHold,
  PROJECT,
>>>>>>> 46ca9037265a3fb1cbaba03c7eb8cc18a52c332f
  START_COMMAND,
  START_MESSAGE,
  START_MESSAGE_JSON,
  settledOn,
  ToolListSchema,
  WAKE_ONE,
  WAKE_TEXT,
} from "../test/controller-start-omp-support";

const { skip, setup, onActions } = ompNatsGuard();
const natsUrl = process.env.LEGION_TEST_NATS_URL;
const { cleanup, controllerInbound, startController, startDaemonController } =
  createControllerFixture();
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

<<<<<<< a91fd6e5a7acee5d22580fa28f24e6e1b84ef092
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
  /** Serve the health response of a daemon from before notice read-back. */
  readonly legacyNotices?: boolean;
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
      if (hooks.legacyNotices === true) return Response.json(health);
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
  hooks: StandinHooks = {},
  args: readonly string[] = CONTROLLER_ARGS,
  launch: { readonly roleClaimRetryFirstDelayMs?: number } = {}
): Promise<ControllerSession> {
  const { binary, nats, root, home, workspace, sessions, state, base, turns } =
    await serveController("state.json", hooks);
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
          : { LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS: String(launch.roleClaimRetryFirstDelayMs) }),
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

async function controllerInbound(nats: string): Promise<ControllerInbound> {
  // The first refusal of a notice nobody awaits, which `fault` hands to every wait of the case.
  let noticeFault: Error | undefined;
  const connection = await connect({ servers: nats });
  cleanup.push(() => connection.close());
  // No stream another suite left on this server may answer the frames
  // (`deleteRelayCapturingStreams`).
  await deleteRelayCapturingStreams(connection);
  const encoder = new TextEncoder();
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
    const frame = encoder.encode(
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
      const frame = encoder.encode(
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

||||||| 2c843cd0ac79b744dff6d68f94af34223fb7e93f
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
  /** Serve the health response of a daemon from before notice read-back. */
  readonly legacyNotices?: boolean;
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
      if (hooks.legacyNotices === true) return Response.json(health);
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
  hooks: StandinHooks = {},
  args: readonly string[] = CONTROLLER_ARGS,
  launch: { readonly roleClaimRetryFirstDelayMs?: number } = {}
): Promise<ControllerSession> {
  const { binary, nats, root, home, workspace, sessions, state, base, turns } =
    await serveController("state.json", hooks);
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
          : { LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS: String(launch.roleClaimRetryFirstDelayMs) }),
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

=======
>>>>>>> 46ca9037265a3fb1cbaba03c7eb8cc18a52c332f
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
// seconds off rather than at this row's guard. The two processes run at once, the silent half's
// once its session listens, so neither waits out the other's deadlines. Each process sends on
// the row's deadline and on a bound of its own (`withinMs`, `sendRelayFrameWithin`), which names
// the cause of its last request: nats.js's no-responders error for the id nobody holds, and its
// own timeout for the session that never answers. The guard holds both processes, including
// their Bun starts and connections: `useRowGuard` and `test` take the same value.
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
    const encoder = new TextEncoder();
    const subject = `${ROLE_TOPIC_PREFIX}${controllerToken(PROJECT)}`;
    const send = (sid: string) =>
      sendRelayFrame({
        connection,
        newHeaders: natsHeaders,
        sessionID: sid,
        subject,
        payload: encoder.encode(JSON.stringify({ event_id: `evt-${randomUUID()}` })),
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
import { headers } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
const connection = await connect({ servers: ${JSON.stringify(natsUrl)} });
const send = (bound) =>
  sendRelayFrame({
    connection,
    newHeaders: headers,
    sessionID: ${JSON.stringify(sid)},
    subject: ${JSON.stringify(subject)},
    payload: new TextEncoder().encode(JSON.stringify({ event_id: "evt-alone" })),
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
            if (message.reply) message.respond("done");
            continue;
          }
          answer(message);
        }
      })();
      await session.flush();
    };
    const answers = (sid: string, word: string): Promise<void> =>
      listens(sid, (frame) => frame.respond(word));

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

    const unheard = `nobody-${randomUUID()}`;
    // Put the error words in the subject so the assertion must match the cause.
    const sid = `silent-no-responders-${randomUUID()}`;
    // Taken and never answered: the send's one request is still out when its deadline comes.
    await listens(sid, () => undefined);
    // Neither half ends before its sends' deadlines, so the two processes send at once.
    const [[unheardOutcome, unheardBounded], [silentOutcome, silentBounded]] = await Promise.all([
      sentAlone(unheard),
      sentAlone(sid),
    ]);

    // The send on the deadline names the subject and its cause with no bound of its own between
    // them (`took no relay frame on <subject>: <cause>`), which only the catch of its wait's
    // deadline writes; the send on a bound of its own names that bound (`within <n> ms`).
    expect(unheardOutcome).toMatch(
      new RegExp(`${unheard} took no relay frame on \\S+: .*no responders`)
    );
    expect(unheardBounded).toMatch(
      new RegExp(`${unheard} took no relay frame .* within \\d+ ms: .*no responders`)
    );

    expect(silentOutcome).toMatch(
      new RegExp(`${sid} took no relay frame on \\S+: .*still unanswered`)
    );
    // A session that never subscribed is the unheard half above, whose send meets nats.js's no
    // responders: the cause text names that error beside "still unanswered" when an earlier
    // request met it, so the silent half refuses it, and holds that the one request out was taken.
    const noRespondersCause = /took no relay frame on \S+(?: within \d+ ms)?: .*no responders/i;
    expect(silentOutcome).not.toMatch(noRespondersCause);
    // On a bound of its own each request waits a second, so the cause the last one met is
    // nats.js's own timeout, and never no responders.
    expect(silentBounded).toMatch(
      new RegExp(`${sid} took no relay frame .* within \\d+ ms: .*TimeoutError: timeout`)
    );
    expect(silentBounded).not.toMatch(noRespondersCause);
  },
  RELAY_ROW_GUARD_MS
);

/**
 * The NATS server with JetStream that the two cases below make a stream on: the first of
 * LEGION_TEST_NATS_URLS, which //packages/pi-legion:bun_test_plugin's nats_jetstream service gives
 * (bazel/go/services.bzl), else LEGION_TEST_NATS_URL where that server runs JetStream, as a pod's
 * `nats-server -js` does. The target's nats service, which the panes and the relay case above read
 * as LEGION_TEST_NATS_URL, runs no JetStream, so no stream can capture a relay subject there and
 * `deleteRelayCapturingStreams` deletes nothing (the relay case above runs that path).
 */
<<<<<<< a91fd6e5a7acee5d22580fa28f24e6e1b84ef092
const natsJetStream =
  natsUrl === undefined
    ? false
    : await (async (): Promise<boolean> => {
        const probe = await connect({ servers: natsUrl });
        try {
          await jetstreamManager(probe);
          return true;
        } catch (error) {
          // nats.js answers a server with no JetStream with its `JetStreamNotEnabled` error, read
          // by name since the package exports the class only from its internal module.
          if (error instanceof Error && error.name === "JetStreamNotEnabled") return false;
          throw error;
        } finally {
          await probe.close();
        }
      })();
||||||| 2c843cd0ac79b744dff6d68f94af34223fb7e93f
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
=======
const jetStreamUrl =
  process.env.LEGION_TEST_NATS_URLS?.split(",")[0] ||
  (natsUrl !== undefined && (await runsJetStream(natsUrl)) ? natsUrl : undefined);

/** Whether the NATS server at `url` runs JetStream. */
async function runsJetStream(url: string): Promise<boolean> {
  const probe = await connect({ servers: url });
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
}

/** Without a JetStream server the two cases skip outside CI and fail under GITHUB_ACTIONS, naming
 *  what is missing (hostGate): the CI target starts one, so a skip there would be a pass that
 *  tested nothing, and the remote cache would keep it. */
const jetStream = hostGate({
  reason:
    jetStreamUrl === undefined
      ? "No NATS server with JetStream: LEGION_TEST_NATS_URLS names none, and LEGION_TEST_NATS_URL names none or one without JetStream."
      : "",
});
>>>>>>> 46ca9037265a3fb1cbaba03c7eb8cc18a52c332f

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
jetStream.test(
  "two cases that delete the same stream on the relay subjects at once both go on, and none is left",
  async () => {
    const connection = await connect({ servers: jetStreamUrl ?? "" });
    cleanup.push(() => connection.close());
    const manager = await jetstreamManager(connection);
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
jetStream.test(
  "a stream on the relay subjects made again after its delete fails the call, naming it",
  async () => {
    const connection = await connect({ servers: jetStreamUrl ?? "" });
    cleanup.push(() => connection.close());
    const manager = await jetstreamManager(connection);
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
    // A Messages request after the start turn's, before the probe below is typed, is a turn the
    // host started on its own after the abort: each wait until the probe fails on it at once.
    const noRequestAfterStart = (): undefined => {
      const extra = session.turns[1];
      if (extra !== undefined) {
        throw new Error(
          `a model request came before the probe, on ${newestMessage(extra.request.body)}`
        );
      }
      return undefined;
    };
    await session.until("the interrupted start turn's assistant entry", async () => {
      noRequestAfterStart();
      return (await session.messages()).find(
        ({ message }) =>
          message.role === "assistant" &&
          message.stopReason === "aborted" &&
          message.errorMessage === "Interrupted by user"
      );
    });
    await session.until("the busy row to leave the screen", () => {
      noRequestAfterStart();
      return session.terminal.screen().includes(BUSY) ? undefined : true;
    });
    // The proposition is that the interrupted session starts no further turn, and a host that
    // does nothing emits no signal to await.
    await span(
      3_000,
      "a turn the host does not start leaves no state to read, and no later action marks a moment it would have come by: only a quiet window with no Messages request shows the absence"
    );
    expect(session.turns.length).toBe(1);

    // A turn the host starts after that window is caught by the operator's own message, typed
    // once the window has passed, as the RPC abort row's probe does: such a turn would be the
    // second Messages request, ahead of the probe's, or a third once the probe's turn has settled.
    const probe = `PROBE-${randomUUID().slice(0, 8)}`;
    session.terminal.write(probe);
    // Enter only once the composer holds the text, so the keystrokes reach the TUI as typing.
    await session.shows("the probe in the composer", probe);
    session.terminal.write("\r");
    const next = await session.nextTurn("the probe's model request");
    expect(newestMessage(next.request.body)).toContain(probe);
    next.reply("Probe answered.");
    await session.until("the session to settle on the probe's reply", async () => {
      const extra = session.turns[2];
      if (extra !== undefined) {
        throw new Error(
          `a model request came after the probe, on ${newestMessage(extra.request.body)}`
        );
      }
      return (await isSettledOn(session, "Probe answered.")) ? true : undefined;
    });
    expect(session.turns).toHaveLength(2);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip)(
  "the start message starts the first turn, once",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const session = await startController();
    const start = await session.nextTurn("the start turn's model request");
    const prompt = ownMessages(start.request.body).find((message) =>
      JSON.stringify(message).includes(START_MESSAGE_JSON)
    );
    expect(prompt).toMatchObject({ role: "user" });
    // The tag marks the start in the session's journal alone: no request carries it.
    expect(conversation(start.request)).not.toContain(CONTROLLER_START_TAG);
    expect(ToolListSchema.parse(start.request.body).tools.map(({ name }) => name)).toContain("ask");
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
    const entries = (await session.messages()).filter(({ message }) => message.role === "user");
    expect(entries[0]?.message.tag).toBe(CONTROLLER_START_TAG);
    const userMessages = entries.map((entry) => JSON.stringify(entry));
    expect(userMessages[0]).toContain(START_MESSAGE_JSON);
    expect(userMessages.filter((entry) => entry.includes(START_MESSAGE_JSON))).toHaveLength(1);
  },
  COLD_PANE_GUARD_MS
);

// The claim runs from the start command, after startup, in the terminal the operator reads: a
// refusal there is shown as one warning naming the daemon's answer and the command that claims
// again, and no start message is sent, so the operator's next message is the first the model gets.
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
    // A start message sent after that window is caught by the operator's own message, typed once
    // the window has passed: such a message would stand ahead of it in the session, so the first
    // model request would carry the start message, as the start turn's own or ahead of the typed
    // text. A request after the typed text's, before its turn has settled, fails the wait for that
    // settle at once; once settled, the typed text's is the only request.
    const typed = `TYPED-${randomUUID().slice(0, 8)}`;
    session.terminal.write(typed);
    // Enter only once the composer holds the text, so the keystrokes reach the TUI as typing.
    await session.shows("the typed text in the composer", typed);
    session.terminal.write("\r");
    const first = await session.nextTurn("the first model request after the refusal");
    expect(conversation(first.request)).not.toContain(START_MESSAGE_JSON);
    expect(newestMessage(first.request.body)).toContain(typed);
    first.reply("Typed message answered.");
    await session.until("the typed text's turn to settle", async () => {
      const extra = session.turns[1];
      if (extra !== undefined) {
        throw new Error(
          `a model request came after the typed text's, on ${newestMessage(extra.request.body)}`
        );
      }
      return (await isSettledOn(session, "Typed message answered.")) ? true : undefined;
    });
    expect(session.turns).toHaveLength(1);
  },
  COLD_PANE_GUARD_MS
);

// A claim the listener answers 503 wrote nothing, and a person's claim makes it again after a
// growing wait, each wait on screen with its attempt, until a counted number of tries: then the
// command fails with the listener's answer where the person reads it. The start message goes out
// before the role claim (`claimWith`), so it is sent either way. The listener answers 503 to each
// transport attempt of a claim (LISTENER_CALL_ATTEMPTS), so a claim answered 503 costs that many
// requests. The control is a listener that answers one claim's attempts 503 and then takes the
// claim: the wait shows, and the role lands. Both panes wait BUSY_FIRST_DELAY_MS first, not 1 s,
// and the first wait's line on screen names it, so a pane that ignored the setting fails both.

/** The first wait of the busy claim, as its line on screen names it (`claiming it again in <n>
 *  ms`, `claimRoleAgainOnBusy`), once the screen shows that line. */
async function firstBusyWait(session: ControllerSession): Promise<number> {
  const shown = await session.until(
    "a wait of the busy claim on screen",
    () =>
      /was answered 503 at attempt 1; claiming it again in (\d+) ms/.exec(
        session.terminal.screen()
      )?.[1]
  );
  return Number(shown);
}

test.skipIf(skip)(
  "a person's controller claim the listener keeps answering 503 shows each wait and then fails on screen",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    let landed = false;
    const session = await startController(
      {
        roleSetBusy: () => true,
        onRoleClaim: () => {
          landed = true;
        },
      },
      CONTROLLER_ARGS,
      { roleClaimRetryFirstDelayMs: BUSY_FIRST_DELAY_MS }
    );
    expect(await firstBusyWait(session)).toBe(BUSY_FIRST_DELAY_MS);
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
    const session = await startController(
      {
        roleSetBusy: () => ++claims <= LISTENER_CALL_ATTEMPTS,
        onRoleClaim: () => landed.resolve(),
      },
      CONTROLLER_ARGS,
      { roleClaimRetryFirstDelayMs: BUSY_FIRST_DELAY_MS }
    );
    expect(await firstBusyWait(session)).toBe(BUSY_FIRST_DELAY_MS);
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
    expect(conversation(start.request)).toContain(START_MESSAGE_JSON);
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
        input: {
          agent: "task",
          task: "Reply with done.",
          solutionSpace: "Nothing to explore.",
        },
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

// The start command's claim sends the start message, then claims the role and subscribes to the
// controller topic, so a card the listener forwards on the role's lane and a notice on the topic,
// as a daemon of an earlier release posts it, reach the session while the start turn runs. The
// stand-in holds the registration that follows the topic's subscription, which the claim awaits,
// and the start turn's model request, until both have reached the session. The start turn's request
// carries neither; each reaches the model in a request after it, behind the start message.
test.skipIf(skip)(
  "a peer card and a legacy daemon notice that arrive while the start turn runs each reach the operator after the start prompt",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const noticeRegistration = newHold();
    const inbound = await controllerInbound(setup().nats);
    let sid: string | undefined;
    const session = await startController({
      onRoleClaim: (claimed) => {
        sid = claimed;
      },
      onNoticeInterest: () => noticeRegistration.wait(),
      fault: inbound.fault,
    });
    cleanup.push(async () => noticeRegistration.release());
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
    const first = conversation(start.request);
    expect(first).toContain(START_MESSAGE_JSON);
    expect(first).not.toContain(card.summary);
    expect(first).not.toContain(notice);
    noticeRegistration.release();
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

// A peer's message can arrive just after the role claim, while the controller still waits for the
// daemon to deliver its start prompt. It reaches the session as a follow-up that starts no turn:
// the start prompt is the first turn, whose request carries the card before the start message,
// and the card's wake waits for the start turn and runs after it.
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
    expect(ToolListSchema.parse(start.request.body).tools.map(({ name }) => name)).not.toContain(
      "ask"
    );
    const first = conversation(start.request);
    expect(first).toContain(START_MESSAGE_JSON);
    expect(first).not.toMatch(WAKE_TEXT);
    expect(first.indexOf(card.summary)).toBeGreaterThanOrEqual(0);
    expect(first.indexOf(card.summary)).toBeLessThan(first.indexOf(START_MESSAGE_JSON));
    start.reply("Start procedure done.");

    const wake = await session.nextTurn("the startup wake's model request");
    expect(conversation(wake.request)).toContain(WAKE_ONE);
    wake.reply("Read the startup card.");
    await session.until("the session to settle", async () =>
      (await session.state()).isSettled ? true : undefined
    );
    expect(session.turns).toHaveLength(2);
  },
  COLD_PANE_GUARD_MS
);

// The row's subject is the turn after a stuck tool's deadline, not the cold pane start before it:
// the start runs under the file's cold-pane guard, as every other daemon-controller row's does,
// and once the pane is ready the turn has STUCK_TURN_GUARD_MS of its own (restartRowGuard), so a
// slow start on a loaded machine no longer eats into it, and a turn that does not continue still
// fails within it.
const STUCK_TURN_GUARD_MS = 25_000;

test.skipIf(skip)(
  "the daemon-launched controller continues its turn after a stuck tool reaches its deadline",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const ready = newHold();
    const session = await startDaemonController({ ready }, { stuckToolDeadlineMs: 100 });
    await session.until("the controller's ready", () => (ready.reached() ? true : undefined));
    restartRowGuard(STUCK_TURN_GUARD_MS);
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
<<<<<<< a91fd6e5a7acee5d22580fa28f24e6e1b84ef092
  30_000
);

// A person's request to a daemon-launched controller becomes an open Dispatch record, an issue
// with the label `REQUEST_LABEL`, and the first model request after a compaction and after a
// restart holds the controller's job, its open records, and the records closed since its last
// read with their outcomes, with no second message from the person. Dispatch is the real server
// this checkout builds (`startDispatchStack`, on a database of its own), and every write and read
// of the records is that server's: the files and the closes the real `dispatch issue` and
// `dispatch issue-update` make as the controller's session, as a controller keeps its records,
// and the re-read's own reads. A person's message is the real Dispatch's too, sent as a person
// sends it (POST /api/v1/agents/<session>/messages, header identity), and so is the accept the
// session asks Dispatch for before it takes the message as its turn. What stands in is what stands
// in for every case of this file: the model, whose requests the case reads and answers; the
// daemon; and the Envoy listener, which here also serves the two routes Dispatch delivers a
// message through (`dispatchListener`).
//
// Three requests a person sends, one of them before the controller's start turn, which waits in
// the relay until that turn is over; the controller files each as a labelled issue, closes one as
// done and one as declined; an agent sends a message for its person through Dispatch (its actor's
// `act` names the agent) and an agent's own Envoy message arrives, and neither reaches the model.
// Then, each followed by a prompt of the daemon's:
//   - a compaction, Oh My Pi's own (RPC `compact`), under `compaction.keepRecentTokens: 1`, so the
//     turns that carried the requests are summarized;
//   - a restart of the process that resumes the session (`--resume`), as the daemon resumes its
//     controller's recorded session after a death;
//   - a restart into a new session, as the daemon's controller starts one when it replaces a
//     session, which has no transcript of any request and a session id of its own.
// The first request after each holds the open record in the newest re-read. After the compaction
// it also holds the two closed records with their outcomes, which closed after the read at the
// start; after the resume it holds neither, since they closed before the read it takes its time
// from; and the new session, which holds no read of its own, holds them again from the day before.
// Outside the re-read, the open request's words are in fewer texts after the compaction than
// before it: what carries them there is pi-envoy's reference of what people wrote to the session in
// the last 72 hours, which it reads from Dispatch by the session's id. A new session's id reads
// none of it, so in the new session the re-read, read again from Dispatch by the label, is the one
// path the open request's words come by.
//
// The control is LEGION_TEST_CONTROLLER_REREAD=off, which a person sets by hand (nothing in CI or
// in this repository sets it): an extension loaded after both plugins takes every re-read out of
// each request from the moment the compaction is asked for, as a controller with the re-read
// turned off sends them, and the case fails on the first request after the compaction, by name.
//
// The case needs a real Dispatch, which builds ./cmd/dispatch with Go and makes a database on the
// Postgres DISPATCH_TEST_DATABASE_URL names, so it runs only where LEGION_E2E_DISPATCH_STACK=1
// says both are there (`dispatchStackEnabled`), beside LEGION_TEST_OMP and LEGION_TEST_NATS_URL.
const REREAD_ARMS = ["off"] as const;
const rereadArm = ((): (typeof REREAD_ARMS)[number] | undefined => {
  const given = process.env.LEGION_TEST_CONTROLLER_REREAD;
  if (given === undefined) return undefined;
  if (!(REREAD_ARMS as readonly string[]).includes(given)) {
    throw new Error(
      `LEGION_TEST_CONTROLLER_REREAD is ${JSON.stringify(given)}, which is none of ` +
        `${REREAD_ARMS.join(", ")}; leave it unset for the shipped shape`
    );
  }
  return given as (typeof REREAD_ARMS)[number];
})();

/**
 * The control's extension: once the file LEGION_TEST_REREAD_OFF_FROM names exists, each request
 * carries no re-read (a user message whose first text opens with `REREAD_MARKER`).
 */
const REREAD_OFF_EXTENSION = `import { existsSync } from "node:fs";
const marker = ${JSON.stringify(REREAD_MARKER)};
const reread = (message) =>
  message?.role === "user" &&
  Array.isArray(message.content) &&
  typeof message.content[0]?.text === "string" &&
  message.content[0].text.startsWith(marker);
export default function rereadOff(pi) {
  pi.on("context", (event) => {
    if (!existsSync(process.env.LEGION_TEST_REREAD_OFF_FROM)) return undefined;
    return { messages: event.messages.filter((message) => !reread(message)) };
  });
}
`;

/** The directories the case's Dispatch works in: the stack's own and the CLI's state. */
const recordsDirectories = useDispatchCliDirectories();
/** The directories of the hand-over case's Dispatch, of the outage case's, and of the case whose
 *  re-read Dispatch refuses. */
const handoverDirectories = useDispatchCliDirectories();
const outageDirectories = useDispatchCliDirectories();
const refusedReadDirectories = useDispatchCliDirectories();

/**
 * The Dispatch server all four cases start, built once from this checkout by the first of them to
 * start a stack and handed to each stack (`server`), rather than linked again into each stack's
 * own directory.
 */
const dispatchServer = useDispatchServerBuild();

/** The project's key in Dispatch: the daemon's project, as pi-legion names the re-read's project. */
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
  /** Lets later sends go straight to the relay without replaying the frames already kept. */
  resume(sid: string): void;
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
    options: {
      readonly deliveries: number;
      readonly before?: (delivery: number) => void | Promise<void>;
    }
  ): SettlingFrame;
  /** Each copy a role claim's hand-over made, in the order the claims arrived. */
  readonly handovers: readonly Handover[];
  /**
   * Holds each delivery of a hand-over copy after its first until `ready` resolves, in place of
   * the listener's own wait before it delivers a frame the session sent back
   * (`relayNakDelayFor`: 1 s, then twice the wait before it). A case gives the moment the
   * session can take the copy, which ends that wait for the listener as surely as its clock does.
   */
  redeliverHandoversWhen(ready: () => Promise<unknown>): void;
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
  const encoder = new TextEncoder();
  const registrations = new Map<string, Record<string, unknown>>();
  const sends: { readonly target: string; readonly envelope: Record<string, unknown> }[] = [];
  const holding = new Set<string>();
  const kept = new Map<string, StoredFrame[]>();
  const successors = new Map<string, string[]>();
  const handovers: Handover[] = [];
  let handoverReady: (() => Promise<unknown>) | undefined;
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
          payload: encoder.encode(JSON.stringify(envelope)),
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
          const word = message.string();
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
        connection.publish(deliverSubject(sid), JSON.stringify(frame.envelope), {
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
        await before?.(delivered);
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
                before: async (delivery) => {
                  if (delivery > 1) await handoverReady?.();
                },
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
    resume: (sid) => {
      holding.delete(sid);
      kept.delete(sid);
    },
    held: (sid) => kept.get(sid) ?? [],
    deliverUntilSettled,
    handovers,
    redeliverHandoversWhen: (ready) => {
      handoverReady = ready;
    },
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

/** What a request holds of the re-read: each re-read message, in order, and every other text it
 *  carries. */
function rereadIn(request: Request): {
  readonly rereads: readonly string[];
  readonly rest: string;
} {
  const texts = requestTexts(request);
  return {
    rereads: texts.filter((each) => each.startsWith(REREAD_MARKER)),
    rest: texts.filter((each) => !each.startsWith(REREAD_MARKER)).join("\n"),
  };
}

/** A request a person sent the controller: the person's words, and the key of the issue with the
 *  label that the controller filed for it, titled with the words. */
interface PersonRequest {
  readonly words: string;
  readonly key: string;
}

/** A request the controller closed, with the outcome it closed the issue with. */
interface ClosedRequest extends PersonRequest {
  readonly outcome: string;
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

/** Each place outside the re-read `words` appear in `rest`: the 300 characters before, and the
 *  words. */
function placesOutsideTheReread(rest: string, words: string): string[] {
  return rest
    .split(words)
    .slice(0, -1)
    .map((before) => `${before.slice(-300)}${words}`);
}

/**
 * Holds that `request`, the first model request after `when`, carries a re-read whose open records
 * name `open` and none of `closed`, and whose closed records name each of `closed` with its outcome
 * where `closedShown`, else none of them. Answers the places outside the re-read the open request's
 * words appear in it. With `only`, there are none: the re-read is the one path they came by. What
 * it read is recorded first (`recordProof`), so a failing run keeps it too.
 */
async function expectTheRecords(
  request: Request,
  open: PersonRequest,
  closed: readonly ClosedRequest[],
  when: string,
  { only, closedShown }: { readonly only: boolean; readonly closedShown: boolean }
): Promise<number> {
  const { rereads, rest } = rereadIn(request);
  const newest = rereads.at(-1);
  const elsewhere = placesOutsideTheReread(rest, open.words);
  await recordProof({
    when: `the first model request ${when}`,
    rereads: rereads.length,
    newest: newest ?? null,
    openWordsOutsideTheReread: elsewhere,
    closedWordsOutsideTheReread: closed.flatMap((each) => placesOutsideTheReread(rest, each.words)),
  });
  if (newest === undefined) {
    throw new Error(`the first model request ${when} holds no re-read of the open records`);
  }
  const [openPart = "", closedPart] = newest.split("\nRecords closed since ");
  if (closedPart === undefined) {
    throw new Error(`the newest re-read of the first model request ${when} read no records`);
  }
  expect(openPart).toContain(`- dispatch://${open.key} · `);
  expect(openPart).toContain(open.words);
  for (const each of closed) {
    expect(openPart).not.toContain(`dispatch://${each.key} · `);
    if (closedShown) {
      expect(closedPart).toContain(`- dispatch://${each.key} · ${each.words}: closed at `);
      expect(closedPart).toContain(each.outcome);
    } else {
      expect(closedPart).not.toContain(`dispatch://${each.key} · `);
    }
  }
  if (only) {
    expect(elsewhere).toEqual([]);
    for (const each of closed) expect(rest).not.toContain(each.words);
  }
  return elsewhere.length;
}

/** Files `words` as an issue of the project with the label, as the controller's session files a
 *  person's request with the real CLI, and answers the issue's key. */
async function fileRequest(
  live: DispatchCliLive,
  controller: string,
  words: string
): Promise<string> {
  const filed = await live.runAs(controller, "issue", [
    "--project",
    DISPATCH_PROJECT,
    "--title",
    words,
    "--label",
    REQUEST_LABEL,
    "--force",
  ]);
  if (filed.code !== 0) {
    throw new Error(`dispatch issue exited ${filed.code}: ${filed.stdout}${filed.stderr}`);
  }
  const labelled = await live.asPerson<readonly { readonly key: string; readonly title: string }[]>(
    "GET",
    `/api/v1/issues?project=${DISPATCH_PROJECT}&label=${REQUEST_LABEL}`
  );
  const key = labelled.find((issue) => issue.title === words)?.key;
  if (key === undefined) throw new Error(`no issue with the label is titled ${words}`);
  return key;
}

/** Closes issue `key` with `outcome` as its reason, as the controller's session closes a record
 *  with the real CLI. */
async function closeRequest(
  live: DispatchCliLive,
  controller: string,
  key: string,
  outcome: string
): Promise<void> {
  const closed = await live.runAs(controller, "issue-update", [
    "--issue",
    key,
    "--status",
    "done",
    "--reason",
    outcome,
  ]);
  if (closed.code !== 0) {
    throw new Error(
      `dispatch issue-update exited ${closed.code}: ${closed.stdout}${closed.stderr}`
    );
  }
}

test.skipIf(skip || !dispatchStackEnabled)(
  "a person's requests are labelled issues on a real Dispatch, and the first model request after a compaction, a resume and a new session holds the open one and the ones closed since the last read with their outcomes",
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
      directories: recordsDirectories,
    });
    const listener = await dispatchListener(setup().nats);
    const rereadOff = path.join(recordsDirectories.state, "reread-off.ts");
    const rereadOffFrom = path.join(recordsDirectories.state, "reread-off-from");
    if (rereadArm === "off") await writeFile(rereadOff, REREAD_OFF_EXTENSION);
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
        extensions: rereadArm === "off" ? [rereadOff] : [],
        environment: async (base) => {
          stack = await startCaseDispatch(recordsDirectories, base);
          cleanup.push(() => running().stop());
          await live.asPerson("POST", "/api/v1/projects", {
            key: DISPATCH_PROJECT,
            name: "Legion open records",
          });
          return {
            LEGION_ROLE_PROFILE: "rebuilt",
            DISPATCH_URL: running().url,
            DISPATCH_TOKEN: running().token,
            LEGION_TEST_REREAD_OFF_FROM: rereadOffFrom,
          };
        },
      }
    );
    const settles = async (what: string): Promise<void> => {
      await session.until(what, async () => ((await session.state()).isSettled ? true : undefined));
    };

    await session.until("the controller's ready", () => (ready.reached() ? true : undefined));
    const controller = await session.until("the controller role's claim", () => sid);
    listener.hold(controller);
    // Send through Dispatch while the daemon still holds the startup sequence.
    const earlyWords = `REQUEST-DONE-${randomUUID().slice(0, 8)}: please look at the board.`;
    const early = await live.asPerson<{ readonly id: string }>(
      "POST",
      `/api/v1/agents/${controller}/messages`,
      { body: earlyWords, delivery: "steer" }
    );
    const frame = await session.until(
      "Dispatch's early delivery",
      () => listener.held(controller)[0]
    );
    const afterStart = Promise.withResolvers<void>();
    const delivering = listener.deliverUntilSettled(controller, frame, {
      deliveries: 2,
      before: (delivery) => {
        if (delivery === 2) return afterStart.promise;
      },
    });
    const earlyOutcome = await session.until(
      "the early request to wait in the relay",
      () => delivering.answers[0] ?? (session.turns.length > 0 ? "started a turn" : undefined)
    );
    expect(earlyOutcome).toBe("nak");
    expect(session.turns).toHaveLength(0);
    ready.release();
    await session.state();
    session.deliver(START_MESSAGE);
    const start = await session.nextTurn("the start turn's model request");
    expect(conversation(start.request)).toContain(START_MESSAGE_JSON);
    // The process's first request reads the records, and the project holds none yet.
    expect(rereadIn(start.request).rereads.at(-1)).toContain("- None is open.");
    start.reply("Start procedure done.");
    await settles("the startup turn to settle");
    afterStart.resolve();

    // Three requests a person sends: each is the turn it starts, and the controller files each as
    // an issue with the label before it ends the turn.
    const requests: PersonRequest[] = [];
    for (const label of ["DONE", "DECLINED", "OPEN"]) {
      const words =
        label === "DONE"
          ? earlyWords
          : `REQUEST-${label}-${randomUUID().slice(0, 8)}: please look at the board.`;
      const sent =
        label === "DONE"
          ? early
          : await live.asPerson<{ readonly id: string }>(
              "POST",
              `/api/v1/agents/${controller}/messages`,
              { body: words, delivery: "steer" }
            );
      const turn = await session.nextTurn(`the model request of the person's ${label} request`);
      await recordProof({
        when: `the model request of the person's ${label} request`,
        message: sent.id,
      });
      expect(rereadIn(turn.request).rest).toContain(words);
      const key = await fileRequest(live, controller, words);
      requests.push({ words, key });
      turn.reply(`Filed ${key}.`);
      await settles(`the turn of the ${label} request to settle`);
      if (label === "DONE") {
        await session.until("the early request's direct delivery to settle", () =>
          delivering.settled ? true : undefined
        );
        expect(delivering.answers).toEqual(["nak", "done"]);
        listener.resume(controller);
      }
    }
    const [done, declined, open] = requests;
    if (done === undefined || declined === undefined || open === undefined) {
      throw new Error("three requests were sent");
    }

    // Messages that are no person's request. An agent's Envoy message on a topic that is not
    // addressed to the controller, relayed first, is dropped: no model request carries it and it
    // starts no turn. The requests other agents address to the controller reach it, each as a
    // card whose wake starts a turn: an agent's own Envoy message to the controller's session,
    // and a message an agent sends through Dispatch for its person, whose actor's `act` names the
    // agent. Dispatch does not accept that one as a person's turn, so it stays a card, and the
    // controller refuses it to no one.
    const strayCard = `STRAY-CARD-${randomUUID().slice(0, 8)}`;
    expect(
      await listener.relay(controller, {
        event_id: randomUUID(),
        source: "agent",
        source_session: PEER_SESSION,
        source_event_id: `agent.${PEER_SESSION}.${randomUUID()}`,
        topic: "notifications.role.legion-other-reviewer",
        dedupe_key: `agent.${controller}.${randomUUID()}`,
        issued_at: Date.now(),
        payload_summary: strayCard,
        payload: "",
        trace_id: randomUUID(),
      })
    ).toBe("received");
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
    const peerTurn = await session.nextTurn("the model request the peer's card wakes");
    expect(conversation(peerTurn.request)).toContain(peerCard);
    expect(conversation(peerTurn.request)).not.toContain(strayCard);
    peerTurn.reply("Read the peer's message.");
    await settles("the peer card's turn to settle");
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
    const agentTurn = await session.nextTurn("the model request of the agent's Dispatch message");
    expect(conversation(agentTurn.request)).toContain(peerWords);
    agentTurn.reply("Read the agent's message.");
    await settles("the agent message's turn to settle");
    const stored = JSON.stringify(
      await live.asPerson<unknown>("GET", `/api/v1/messages/${agentMessage.id}`)
    );
    await recordProof({ when: "the agent's message, as Dispatch reads it", message: stored });
    expect(stored).not.toContain("The message was not sent");
    const probe = `PROMPT-AFTER-PEERS-${randomUUID().slice(0, 8)}`;
    session.deliver(probe);
    const probed = await session.nextTurn("the daemon prompt's model request after the peers");
    expect(rereadIn(probed.request).rest).toContain(probe);
    // The texts outside the re-read that carry the open request's words before the compaction:
    // the turn it started, and pi-envoy's reference of what people wrote to this session in the
    // last 72 hours, which it reads from Dispatch by the session's id.
    const carriersBefore = placesOutsideTheReread(rereadIn(probed.request).rest, open.words).length;
    await recordProof({ when: "the last model request before the compaction", carriersBefore });
    expect(conversation(probed.request)).not.toContain(strayCard);
    probed.reply("Prompt answered.");
    await settles("the daemon prompt's turn to settle");
    // One turn each: the start, the three requests, the peer's card, the agent's Dispatch message
    // and the prompt; the dropped message started none.
    expect(session.turns).toHaveLength(7);

    // The controller closes two, as its job says it closes a record: with its outcome.
    const closed: ClosedRequest[] = [
      { ...done, outcome: `done: the board shows it (${randomUUID().slice(0, 8)})` },
      {
        ...declined,
        outcome: `declined: the project holds no such board (${randomUUID().slice(0, 8)})`,
      },
    ];
    for (const each of closed) await closeRequest(live, controller, each.key, each.outcome);

    // The compaction, and the daemon's next prompt.
    if (rereadArm === "off") await writeFile(rereadOffFrom, "");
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
    // The re-read goes after the request's last message, the daemon's prompt.
    expect(rereadIn(compacted.request).rest).toContain(afterCompaction);
    expect(conversation(compacted.request)).toContain(summary);
    // The compaction summarized the turn the open request started, so fewer texts outside the
    // re-read carry its words than before it. The two closes came after the read at the start, so
    // this read names them with their outcomes.
    const carriersAfter = await expectTheRecords(
      compacted.request,
      open,
      closed,
      "after the compaction",
      { only: false, closedShown: true }
    );
    expect(carriersAfter).toBeLessThan(carriersBefore);
    compacted.reply("Prompt after the compaction answered.");
    await settles("the turn after the compaction to settle");

    // The process dies and the daemon resumes the session, then gives it its start prompt. The
    // session records the read after the compaction, and the two closes came before it.
    await session.restart(["--resume", controller]);
    expect((await session.state()).sessionId).toBe(controller);
    session.deliver(START_MESSAGE);
    const resumed = await session.nextTurn("the first model request after the resume");
    await expectTheRecords(resumed.request, open, closed, "after the resume", {
      only: false,
      closedShown: false,
    });
    resumed.reply("Start procedure done after the resume.");
    await settles("the resumed start turn to settle");

    // The process dies and the daemon starts a new session, which holds no transcript of any
    // request and no read of its own: the records on Dispatch are all it has, and it reads the
    // closes of the day before.
    await session.restart();
    const fresh = (await session.state()).sessionId;
    expect(typeof fresh === "string" && fresh !== controller).toBe(true);
    session.deliver(START_MESSAGE);
    const renewed = await session.nextTurn("the first model request of the new session");
    // A new session's id reads no answers of the old one's, so the re-read is the one path here.
    await expectTheRecords(renewed.request, open, closed, "of the new session", {
      only: true,
      closedShown: true,
    });
    renewed.reply("Start procedure done in the new session.");
    await settles("the new session's start turn to settle");

    // No message of the person's but the three, and the agent's.
    expect(listener.sends.map((each) => each.target)).toEqual([
      controller,
      controller,
      controller,
      controller,
    ]);

    // A person's side turn and a comment side turn each reach the model and get their replies
    // to Dispatch, once each passes the check against the copy Dispatch stored.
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
  },
  COLD_PANE_GUARD_MS
);

/** A daemon-launched controller on a real Dispatch, past its start turn. */
interface RecordsController {
  readonly session: DaemonController;
  readonly live: DispatchCliLive;
  readonly listener: DispatchListener;
  /** The session that claimed the controller role first. */
  readonly controller: string;
  /** The model requests answered so far: the next one is `session.turns[taken]`, and the start
   *  turn's is `session.turns[taken - 1]`. */
  readonly taken: number;
}

/**
 * Forwards `request`, which a case's proxy in front of the Dispatch stack took, to the stack at
 * `upstream`, and answers what the stack answered, as the stack sent it. Dispatch gzips an answer
 * of 1 KiB or more for a caller that takes gzip (`compressAnswers`,
 * packages/envoy/internal/dispatch/api/response_compression.go). Bun's fetch decodes such an answer
 * and keeps its `Content-Encoding: gzip`, so the controller's own fetch would decode it a second
 * time and fail with `ZlibError`; `decompress: false` passes the compressed body on with its
 * header, as the rig's Dispatch proxy does (scripts/skill-scenarios/dispatch-proxy.ts, `forward`).
 */
function forwardToStack(upstream: string, request: Request): Promise<Response> {
  const url = new URL(request.url);
  return fetch(new Request(new URL(url.pathname + url.search, upstream), request), {
    decompress: false,
  });
}

/**
 * Starts a case's real Dispatch in `directories`, its Envoy listener the stand-in at `base`, on
 * the server this file builds once (`dispatchServer`). Dispatch makes every send to a session on
 * its own identity at the listener, and with none it refuses each send before it calls the
 * listener (`ErrNoListenerIdentity`, packages/envoy/internal/dispatch/envoy/client.go, `Send`), so
 * a person's message would never reach the stand-in. The stack is given an account token file, as
 * a deployment gives Dispatch its projected token and as cmd/dispatch's own tests give theirs
 * (`startDispatchProcessWith`): any token, since the stand-in checks no bearer.
 */
async function startCaseDispatch(
  directories: DispatchCliDirectories,
  base: string
): Promise<DispatchStack> {
  const accountToken = path.join(directories.state, "envoy-account-token");
  await writeFile(accountToken, `${fixtureSecret("envoy")}\n`, { mode: 0o600 });
  return startDispatchStack({
    work: directories.stack,
    server: await dispatchServer(),
    env: { ENVOY_URL: base, ENVOY_ACCOUNT_TOKEN_FILE: accountToken },
  });
}

/**
 * Starts the controller the daemon launches, as the open-records case above does, on a real
 * Dispatch (`startDispatchStack`, in `directories`, on a database of its own, the stand-in its
 * Envoy listener) whose project holds no record yet, and answers its start turn. `register`
 * answers the controller's registrations in place of the fixture. `dispatchURL` makes the URL the
 * controller is given as DISPATCH_URL from the stack's own, which it is given otherwise.
 */
async function startRecordsController(
  directories: DispatchCliDirectories,
  options: {
    readonly register?: NonNullable<StandinHooks["register"]>;
    readonly dispatchURL?: (stack: string) => Promise<string>;
  } = {}
): Promise<RecordsController> {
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
        stack = await startCaseDispatch(directories, base);
        cleanup.push(() => running().stop());
        await live.asPerson("POST", "/api/v1/projects", {
          key: DISPATCH_PROJECT,
          name: "Legion open records",
        });
        return {
          LEGION_ROLE_PROFILE: "rebuilt",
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
  return { session, live, listener, controller, taken: session.turns.length };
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
// new session checks the copy against the one Dispatch stored, which names the dead session as
// its recipient and the new one as its successor, settles it, and takes it as its turn.
//
// Dispatch and the person's message are the real server's, sent as a person sends it. What stands
// in is the listener (`dispatchListener`): its store of the message while no consumer reads it,
// its copy at the claim, its successor answer, and its relay's redelivery of a copy the session
// sends back. The copy lands at the claim, before the new session's start turn, and the session
// sends it back while its start turn is still to run (the startup mark, `checkControllerRequest`
// in packages/pi-envoy/extensions/envoy.ts). The listener delivers it again only after a wait of
// its own (`relayNakDelayFor`, 1 s and then doubling), which outlasts that hold; the stand-in
// delivers it again once the new session's start turn has reached the model, the moment the hold
// has ended, so the copy is taken whatever the machine's load makes of the time between the claim
// and that turn. A session that kept sending the copy back after its start turn still answers
// `nak` to every delivery the case allows, and fails the row.
test.skipIf(skip || !dispatchStackEnabled)(
  "a person's message that the listener hands from the controller's dead session to the session replacing it reaches the new session's model",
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
    const { session, live, listener, controller, taken } = await startRecordsController(
      handoverDirectories,
      {
        register: (body) => {
          const registering = typeof body.sessionId === "string" ? body.sessionId : "";
          first ??= registering;
          return Response.json(
            registering === first ? registered : { ...registered, replaces: first }
          );
        },
      }
    );

    listener.redeliverHandoversWhen(() =>
      session.until("the new session's start turn at the model", () =>
        session.turns.length > taken ? true : undefined
      )
    );
    listener.hold(controller);
    const words = `REQUEST-HANDED-${randomUUID().slice(0, 8)}: please look at the board.`;
    await live.asPerson<{ readonly id: string }>("POST", `/api/v1/agents/${controller}/messages`, {
      body: words,
      delivery: "steer",
    });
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
    expect(answered.value.at(-1)).toBe("done");
    await answerUntilWordsReachTheModel(session, answered.next, words);
  },
  COLD_PANE_GUARD_MS
);

// Dispatch answers 503 to the read of a person's stored message for the first three deliveries of
// its frame, as a Dispatch that restarts does. The controller cannot check the frame against the
// copy Dispatch stored, so it sends the frame back to the relay each time, and takes it as its turn
// once the read answers.
test.skipIf(skip || !dispatchStackEnabled)(
  "a person's request waits in the relay while Dispatch cannot answer the read of its stored copy, and reaches the model after recovery",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    let unavailable = true;
    let threadPath: string | undefined;
    let refusedCalls = 0;
    const { session, live, listener, controller, taken } = await startRecordsController(
      outageDirectories,
      {
        dispatchURL: async (upstream) => {
          const proxy = Bun.serve({
            hostname: "127.0.0.1",
            port: 0,
            fetch(request) {
              const url = new URL(request.url);
              if (unavailable && request.method === "GET" && url.pathname === threadPath) {
                refusedCalls += 1;
                return Response.json(
                  { code: "UNAVAILABLE", message: "Dispatch restarting" },
                  { status: 503 }
                );
              }
              return forwardToStack(upstream, request);
            },
          });
          cleanup.push(() => proxy.stop(true));
          return proxy.url.href;
        },
      }
    );
    listener.hold(controller);
    const words = "Please read the issue board after Dispatch comes back.";
    const sent = await live.asPerson<{ readonly id: string }>(
      "POST",
      `/api/v1/agents/${controller}/messages`,
      { body: words, delivery: "steer" }
    );
    threadPath = `/api/v1/messages/${sent.id}`;
    const frame = await session.until(
      "Dispatch's stored delivery",
      () => listener.held(controller)[0]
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
    await answerUntilWordsReachTheModel(session, answered.next, words);
  },
  COLD_PANE_GUARD_MS
);

// Dispatch refuses the re-read's reads of the labelled issues from the controller's start on, and
// answers them once more from its second prompt. The start turn's request says that the open
// records could not be read, never that none is open, and the next request, which the failed read
// left due, reads them again and names the record the controller filed meanwhile.
test.skipIf(skip || !dispatchStackEnabled)(
  "a re-read that Dispatch refuses says that the records could not be read, and the next request reads them again",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    let refusing = true;
    let refusedReads = 0;
    const { session, live, controller, taken } = await startRecordsController(
      refusedReadDirectories,
      {
        dispatchURL: async (upstream) => {
          const proxy = Bun.serve({
            hostname: "127.0.0.1",
            port: 0,
            fetch(request) {
              const url = new URL(request.url);
              if (
                refusing &&
                request.method === "GET" &&
                url.pathname === "/api/v1/issues" &&
                url.searchParams.get("label") === REQUEST_LABEL
              ) {
                refusedReads += 1;
                return Response.json(
                  { code: "FORBIDDEN", error: "The issue list is closed to this token" },
                  { status: 403 }
                );
              }
              return forwardToStack(upstream, request);
            },
          });
          cleanup.push(() => proxy.stop(true));
          return proxy.url.href;
        },
      }
    );
    const start = session.turns[taken - 1];
    if (start === undefined) throw new Error("the controller made no start request");
    const failed = rereadIn(start.request).rereads.at(-1);
    await recordProof({ when: "the start request under the refused read", newest: failed ?? null });
    expect(refusedReads).toBeGreaterThan(0);
    expect(failed).toContain("could not be read");
    expect(failed).not.toContain("None is open");

    refusing = false;
    // Long enough that Dispatch's answer to the re-read's list is past the 1 KiB it gzips from
    // (`compressAnswers`) whatever else the row holds, so the read through the case's proxy is a
    // compressed answer every time (`forwardToStack`), and within the re-read's cut
    // (`SUMMARY_LIMIT`), which shows the words whole.
    const words = `REQUEST-AFTER-REFUSAL-${randomUUID().slice(0, 8)}: please look at the board. ${"Each open card needs its owner named and its next step written down before the review. ".repeat(4).trimEnd()}`;
    expect(words.length).toBeLessThanOrEqual(SUMMARY_LIMIT);
    const key = await fileRequest(live, controller, words);
    const prompt = `PROMPT-AFTER-REFUSAL-${randomUUID().slice(0, 8)}`;
    session.deliver(prompt);
    const next = await session.nextTurn("the model request after the refused re-read");
    const read = rereadIn(next.request).rereads.at(-1);
    await recordProof({ when: "the request after the refused read", newest: read ?? null });
    expect(read).toContain(`- dispatch://${key} · `);
    expect(read).toContain(words);
    next.reply("Prompt answered.");
    await session.until("the prompt's turn to settle", async () =>
      (await session.state()).isSettled ? true : undefined
    );
  },
  COLD_PANE_GUARD_MS
);

// An RPC abort stops the daemon's start turn. The next deliberate prompt still works.
test.skipIf(skip)(
  "an RPC abort stops the daemon-launched controller's start turn without starting another",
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
    expect(conversation(start.request)).toContain(START_MESSAGE_JSON);
    expect(conversation(start.request)).not.toContain(card.summary);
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
    expect(conversation(probe.request)).toContain(prompt);
    expect(conversation(probe.request)).not.toContain(card.summary);
    expect(conversation(probe.request)).not.toMatch(WAKE_TEXT);
    probe.reply("Probe answered.");
    await session.until("the session to settle", async () =>
      (await session.state()).isSettled ? true : undefined
    );
    expect(session.turns).toHaveLength(2);
  },
  COLD_PANE_GUARD_MS
);

// The operator's controller already listens during startup, before the start command runs.
test.skipIf(skip)(
  "a peer card cannot start the operator's controller before its start command runs",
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
    const first = conversation(start.request);
    expect(first).toContain(START_MESSAGE_JSON);
    expect(first).not.toContain(card.summary);
    expect(first).not.toMatch(WAKE_TEXT);
    start.reply("Start procedure done.");

    await settledOn(session, "Start procedure done.");
    expect(session.turns).toHaveLength(1);
    await session.transcriptWhole();
    expect((await session.transcriptLines()).some((line) => line.includes(card.summary))).toBe(
      false
    );
  },
  COLD_PANE_GUARD_MS
);

// If no start prompt is sent, the operator still owns the first turn.
for (const variant of ["the start claim never answers", "the start command never runs"] as const) {
  test.skipIf(skip)(
    `the operator can start the first turn when ${variant}`,
    async () => {
      useRowGuard(COLD_PANE_GUARD_MS);
      const startupHold = newHold();
      const registration = newHold();
      const session = await startController(
        {
          startupHold,
          register: async () => {
            await registration.wait();
            return Response.json({ error: "case over" }, { status: 503 });
          },
        },
        variant === "the start command never runs" ? CONTROLLER_ARGS.slice(0, -1) : CONTROLLER_ARGS
      );
      cleanup.push(async () => registration.release());
      cleanup.push(async () => startupHold.release());
      await session.until("both controller extensions to start", () =>
        startupHold.reached() ? true : undefined
      );
      startupHold.release();
      if (variant === "the start claim never answers") {
        await session.until("the start claim to reach the daemon", () =>
          registration.reached() ? true : undefined
        );
      }
      const typed = `TYPED-${randomUUID().slice(0, 8)}`;
      session.terminal.write(typed);
      await session.shows("the typed text in the composer", typed);
      expect(session.turns).toHaveLength(0);
      session.terminal.write("\r");
      const first = await session.nextTurn("the operator's first turn's model request");
      expect(conversation(first.request)).toContain(typed);
      expect(conversation(first.request)).not.toContain(START_MESSAGE_JSON);
      first.reply("Typed message answered.");
      await settledOn(session, "Typed message answered.");
      expect(session.turns).toHaveLength(1);
    },
    COLD_PANE_GUARD_MS
  );
}

// An older daemon's notice waits while its listener registration lapses. When it returns, the
// controller reads the notice once. When the controller loses its role both lanes close. The
// controller runs on a 250 ms registration heartbeat (ENVOY_HEARTBEAT_MS, which pi-envoy reads),
// since each step the row waits for - a refused registration, the one accepted again, the role's
// end - comes at a heartbeat's pass.
test.skipIf(skip)(
  "a legacy notice is read once after registration returns and the controller lanes close when the role ends",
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
        legacyNotices: true,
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
      { slackChannels: [SLACK_CHANNEL], heartbeatMs: 250 }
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
    expect(conversation(start.request)).toContain(START_MESSAGE_JSON);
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

    /** Every transcript line that holds `text`: what a reader of the session sees of it. */
    const written = async (text: string): Promise<string[]> =>
      (await session.transcriptLines()).filter((line) => line.includes(text));
    // The redelivery did not create a second card.
    const noticeWritten = await written(notice.summary);
    expect(noticeWritten).toHaveLength(1);
    expect(noticeWritten[0]).toContain('"custom_message"');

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

    // Deliver to the old session after it has removed both subjects. A deliberate RPC prompt
    // then shows what reached the model.
    const afterNotice = inbound.storeNotice();
    await afterNotice.deliver(claimed);
    const afterMention = inbound.storeMention(SLACK_CHANNEL);
    await afterMention.deliver(claimed);
    const probe = `PROBE-${randomUUID().slice(0, 8)}`;
    session.deliver(probe);
    await read("the deliberate prompt after the role ended", probe);
    expect(await written(afterNotice.summary)).toEqual([]);
    expect(await written(afterMention.summary)).toEqual([]);
    for (const { request } of session.turns) {
      expect(conversation(request)).not.toContain(afterNotice.summary);
      expect(conversation(request)).not.toContain(afterMention.summary);
    }
  },
  COLD_PANE_GUARD_MS
||||||| 2c843cd0ac79b744dff6d68f94af34223fb7e93f
  30_000
);

// A person's request to a daemon-launched controller becomes an open Dispatch record, an issue
// with the label `REQUEST_LABEL`, and the first model request after a compaction and after a
// restart holds the controller's job, its open records, and the records closed since its last
// read with their outcomes, with no second message from the person. Dispatch is the real server
// this checkout builds (`startDispatchStack`, on a database of its own), and every write and read
// of the records is that server's: the files and the closes the real `dispatch issue` and
// `dispatch issue-update` make as the controller's session, as a controller keeps its records,
// and the re-read's own reads. A person's message is the real Dispatch's too, sent as a person
// sends it (POST /api/v1/agents/<session>/messages, header identity), and so is the accept the
// session asks Dispatch for before it takes the message as its turn. What stands in is what stands
// in for every case of this file: the model, whose requests the case reads and answers; the
// daemon; and the Envoy listener, which here also serves the two routes Dispatch delivers a
// message through (`dispatchListener`).
//
// Three requests a person sends, one of them before the controller's start turn, which waits in
// the relay until that turn is over; the controller files each as a labelled issue, closes one as
// done and one as declined; an agent sends a message for its person through Dispatch (its actor's
// `act` names the agent) and an agent's own Envoy message arrives, and neither reaches the model.
// Then, each followed by a prompt of the daemon's:
//   - a compaction, Oh My Pi's own (RPC `compact`), under `compaction.keepRecentTokens: 1`, so the
//     turns that carried the requests are summarized;
//   - a restart of the process that resumes the session (`--resume`), as the daemon resumes its
//     controller's recorded session after a death;
//   - a restart into a new session, as the daemon's controller starts one when it replaces a
//     session, which has no transcript of any request and a session id of its own.
// The first request after each holds the open record in the newest re-read. After the compaction
// it also holds the two closed records with their outcomes, which closed after the read at the
// start; after the resume it holds neither, since they closed before the read it takes its time
// from; and the new session, which holds no read of its own, holds them again from the day before.
// Outside the re-read, the open request's words are in fewer texts after the compaction than
// before it: what carries them there is pi-envoy's reference of what people wrote to the session in
// the last 72 hours, which it reads from Dispatch by the session's id. A new session's id reads
// none of it, so in the new session the re-read, read again from Dispatch by the label, is the one
// path the open request's words come by.
//
// The control is LEGION_TEST_CONTROLLER_REREAD=off, which a person sets by hand (nothing in CI or
// in this repository sets it): an extension loaded after both plugins takes every re-read out of
// each request from the moment the compaction is asked for, as a controller with the re-read
// turned off sends them, and the case fails on the first request after the compaction, by name.
//
// The case needs a real Dispatch, which builds ./cmd/dispatch with Go and makes a database on the
// Postgres DISPATCH_TEST_DATABASE_URL names, so it runs only where LEGION_E2E_DISPATCH_STACK=1
// says both are there (`dispatchStackEnabled`), beside LEGION_TEST_OMP and LEGION_TEST_NATS_URL.
const REREAD_ARMS = ["off"] as const;
const rereadArm = ((): (typeof REREAD_ARMS)[number] | undefined => {
  const given = process.env.LEGION_TEST_CONTROLLER_REREAD;
  if (given === undefined) return undefined;
  if (!(REREAD_ARMS as readonly string[]).includes(given)) {
    throw new Error(
      `LEGION_TEST_CONTROLLER_REREAD is ${JSON.stringify(given)}, which is none of ` +
        `${REREAD_ARMS.join(", ")}; leave it unset for the shipped shape`
    );
  }
  return given as (typeof REREAD_ARMS)[number];
})();

/**
 * The control's extension: once the file LEGION_TEST_REREAD_OFF_FROM names exists, each request
 * carries no re-read (a user message whose first text opens with `REREAD_MARKER`).
 */
const REREAD_OFF_EXTENSION = `import { existsSync } from "node:fs";
const marker = ${JSON.stringify(REREAD_MARKER)};
const reread = (message) =>
  message?.role === "user" &&
  Array.isArray(message.content) &&
  typeof message.content[0]?.text === "string" &&
  message.content[0].text.startsWith(marker);
export default function rereadOff(pi) {
  pi.on("context", (event) => {
    if (!existsSync(process.env.LEGION_TEST_REREAD_OFF_FROM)) return undefined;
    return { messages: event.messages.filter((message) => !reread(message)) };
  });
}
`;

/** The directories the case's Dispatch works in: the stack's own and the CLI's state. */
const recordsDirectories = useDispatchCliDirectories();
/** The directories of the hand-over case's Dispatch, of the outage case's, and of the case whose
 *  re-read Dispatch refuses. */
const handoverDirectories = useDispatchCliDirectories();
const outageDirectories = useDispatchCliDirectories();
const refusedReadDirectories = useDispatchCliDirectories();

/**
 * The Dispatch server all four cases start, built once from this checkout by the first of them to
 * start a stack and handed to each stack (`server`), rather than linked again into each stack's
 * own directory.
 */
const dispatchServer = useDispatchServerBuild();

/** The project's key in Dispatch: the daemon's project, as pi-legion names the re-read's project. */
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
  /** Lets later sends go straight to the relay without replaying the frames already kept. */
  resume(sid: string): void;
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
    options: {
      readonly deliveries: number;
      readonly before?: (delivery: number) => void | Promise<void>;
    }
  ): SettlingFrame;
  /** Each copy a role claim's hand-over made, in the order the claims arrived. */
  readonly handovers: readonly Handover[];
  /**
   * Holds each delivery of a hand-over copy after its first until `ready` resolves, in place of
   * the listener's own wait before it delivers a frame the session sent back
   * (`relayNakDelayFor`: 1 s, then twice the wait before it). A case gives the moment the
   * session can take the copy, which ends that wait for the listener as surely as its clock does.
   */
  redeliverHandoversWhen(ready: () => Promise<unknown>): void;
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
  let handoverReady: (() => Promise<unknown>) | undefined;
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
        await before?.(delivered);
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
                before: async (delivery) => {
                  if (delivery > 1) await handoverReady?.();
                },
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
    resume: (sid) => {
      holding.delete(sid);
      kept.delete(sid);
    },
    held: (sid) => kept.get(sid) ?? [],
    deliverUntilSettled,
    handovers,
    redeliverHandoversWhen: (ready) => {
      handoverReady = ready;
    },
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

/** What a request holds of the re-read: each re-read message, in order, and every other text it
 *  carries. */
function rereadIn(request: Request): {
  readonly rereads: readonly string[];
  readonly rest: string;
} {
  const texts = requestTexts(request);
  return {
    rereads: texts.filter((each) => each.startsWith(REREAD_MARKER)),
    rest: texts.filter((each) => !each.startsWith(REREAD_MARKER)).join("\n"),
  };
}

/** A request a person sent the controller: the person's words, and the key of the issue with the
 *  label that the controller filed for it, titled with the words. */
interface PersonRequest {
  readonly words: string;
  readonly key: string;
}

/** A request the controller closed, with the outcome it closed the issue with. */
interface ClosedRequest extends PersonRequest {
  readonly outcome: string;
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

/** Each place outside the re-read `words` appear in `rest`: the 300 characters before, and the
 *  words. */
function placesOutsideTheReread(rest: string, words: string): string[] {
  return rest
    .split(words)
    .slice(0, -1)
    .map((before) => `${before.slice(-300)}${words}`);
}

/**
 * Holds that `request`, the first model request after `when`, carries a re-read whose open records
 * name `open` and none of `closed`, and whose closed records name each of `closed` with its outcome
 * where `closedShown`, else none of them. Answers the places outside the re-read the open request's
 * words appear in it. With `only`, there are none: the re-read is the one path they came by. What
 * it read is recorded first (`recordProof`), so a failing run keeps it too.
 */
async function expectTheRecords(
  request: Request,
  open: PersonRequest,
  closed: readonly ClosedRequest[],
  when: string,
  { only, closedShown }: { readonly only: boolean; readonly closedShown: boolean }
): Promise<number> {
  const { rereads, rest } = rereadIn(request);
  const newest = rereads.at(-1);
  const elsewhere = placesOutsideTheReread(rest, open.words);
  await recordProof({
    when: `the first model request ${when}`,
    rereads: rereads.length,
    newest: newest ?? null,
    openWordsOutsideTheReread: elsewhere,
    closedWordsOutsideTheReread: closed.flatMap((each) => placesOutsideTheReread(rest, each.words)),
  });
  if (newest === undefined) {
    throw new Error(`the first model request ${when} holds no re-read of the open records`);
  }
  const [openPart = "", closedPart] = newest.split("\nRecords closed since ");
  if (closedPart === undefined) {
    throw new Error(`the newest re-read of the first model request ${when} read no records`);
  }
  expect(openPart).toContain(`- dispatch://${open.key} · `);
  expect(openPart).toContain(open.words);
  for (const each of closed) {
    expect(openPart).not.toContain(`dispatch://${each.key} · `);
    if (closedShown) {
      expect(closedPart).toContain(`- dispatch://${each.key} · ${each.words}: closed at `);
      expect(closedPart).toContain(each.outcome);
    } else {
      expect(closedPart).not.toContain(`dispatch://${each.key} · `);
    }
  }
  if (only) {
    expect(elsewhere).toEqual([]);
    for (const each of closed) expect(rest).not.toContain(each.words);
  }
  return elsewhere.length;
}

/** Files `words` as an issue of the project with the label, as the controller's session files a
 *  person's request with the real CLI, and answers the issue's key. */
async function fileRequest(
  live: DispatchCliLive,
  controller: string,
  words: string
): Promise<string> {
  const filed = await live.runAs(controller, "issue", [
    "--project",
    DISPATCH_PROJECT,
    "--title",
    words,
    "--label",
    REQUEST_LABEL,
    "--force",
  ]);
  if (filed.code !== 0) {
    throw new Error(`dispatch issue exited ${filed.code}: ${filed.stdout}${filed.stderr}`);
  }
  const labelled = await live.asPerson<readonly { readonly key: string; readonly title: string }[]>(
    "GET",
    `/api/v1/issues?project=${DISPATCH_PROJECT}&label=${REQUEST_LABEL}`
  );
  const key = labelled.find((issue) => issue.title === words)?.key;
  if (key === undefined) throw new Error(`no issue with the label is titled ${words}`);
  return key;
}

/** Closes issue `key` with `outcome` as its reason, as the controller's session closes a record
 *  with the real CLI. */
async function closeRequest(
  live: DispatchCliLive,
  controller: string,
  key: string,
  outcome: string
): Promise<void> {
  const closed = await live.runAs(controller, "issue-update", [
    "--issue",
    key,
    "--status",
    "done",
    "--reason",
    outcome,
  ]);
  if (closed.code !== 0) {
    throw new Error(
      `dispatch issue-update exited ${closed.code}: ${closed.stdout}${closed.stderr}`
    );
  }
}

test.skipIf(skip || !dispatchStackEnabled)(
  "a person's requests are labelled issues on a real Dispatch, and the first model request after a compaction, a resume and a new session holds the open one and the ones closed since the last read with their outcomes",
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
      directories: recordsDirectories,
    });
    const listener = await dispatchListener(setup().nats);
    const rereadOff = path.join(recordsDirectories.state, "reread-off.ts");
    const rereadOffFrom = path.join(recordsDirectories.state, "reread-off-from");
    if (rereadArm === "off") await writeFile(rereadOff, REREAD_OFF_EXTENSION);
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
        extensions: rereadArm === "off" ? [rereadOff] : [],
        environment: async (base) => {
          stack = await startCaseDispatch(recordsDirectories, base);
          cleanup.push(() => running().stop());
          await live.asPerson("POST", "/api/v1/projects", {
            key: DISPATCH_PROJECT,
            name: "Legion open records",
          });
          return {
            LEGION_ROLE_PROFILE: "rebuilt",
            DISPATCH_URL: running().url,
            DISPATCH_TOKEN: running().token,
            LEGION_TEST_REREAD_OFF_FROM: rereadOffFrom,
          };
        },
      }
    );
    const settles = async (what: string): Promise<void> => {
      await session.until(what, async () => ((await session.state()).isSettled ? true : undefined));
    };

    await session.until("the controller's ready", () => (ready.reached() ? true : undefined));
    const controller = await session.until("the controller role's claim", () => sid);
    listener.hold(controller);
    // Send through Dispatch while the daemon still holds the startup sequence.
    const earlyWords = `REQUEST-DONE-${randomUUID().slice(0, 8)}: please look at the board.`;
    const early = await live.asPerson<{ readonly id: string }>(
      "POST",
      `/api/v1/agents/${controller}/messages`,
      { body: earlyWords, delivery: "steer" }
    );
    const frame = await session.until(
      "Dispatch's early delivery",
      () => listener.held(controller)[0]
    );
    const afterStart = Promise.withResolvers<void>();
    const delivering = listener.deliverUntilSettled(controller, frame, {
      deliveries: 2,
      before: (delivery) => {
        if (delivery === 2) return afterStart.promise;
      },
    });
    const earlyOutcome = await session.until(
      "the early request to wait in the relay",
      () => delivering.answers[0] ?? (session.turns.length > 0 ? "started a turn" : undefined)
    );
    expect(earlyOutcome).toBe("nak");
    expect(session.turns).toHaveLength(0);
    ready.release();
    await session.state();
    session.deliver(START_MESSAGE);
    const start = await session.nextTurn("the start turn's model request");
    expect(conversation(start.request)).toContain(START_MESSAGE_JSON);
    // The process's first request reads the records, and the project holds none yet.
    expect(rereadIn(start.request).rereads.at(-1)).toContain("- None is open.");
    start.reply("Start procedure done.");
    await settles("the startup turn to settle");
    afterStart.resolve();

    // Three requests a person sends: each is the turn it starts, and the controller files each as
    // an issue with the label before it ends the turn.
    const requests: PersonRequest[] = [];
    for (const label of ["DONE", "DECLINED", "OPEN"]) {
      const words =
        label === "DONE"
          ? earlyWords
          : `REQUEST-${label}-${randomUUID().slice(0, 8)}: please look at the board.`;
      const sent =
        label === "DONE"
          ? early
          : await live.asPerson<{ readonly id: string }>(
              "POST",
              `/api/v1/agents/${controller}/messages`,
              { body: words, delivery: "steer" }
            );
      const turn = await session.nextTurn(`the model request of the person's ${label} request`);
      await recordProof({
        when: `the model request of the person's ${label} request`,
        message: sent.id,
      });
      expect(rereadIn(turn.request).rest).toContain(words);
      const key = await fileRequest(live, controller, words);
      requests.push({ words, key });
      turn.reply(`Filed ${key}.`);
      await settles(`the turn of the ${label} request to settle`);
      if (label === "DONE") {
        await session.until("the early request's direct delivery to settle", () =>
          delivering.settled ? true : undefined
        );
        expect(delivering.answers).toEqual(["nak", "done"]);
        listener.resume(controller);
      }
    }
    const [done, declined, open] = requests;
    if (done === undefined || declined === undefined || open === undefined) {
      throw new Error("three requests were sent");
    }

    // Messages that are no person's request. An agent's Envoy message on a topic that is not
    // addressed to the controller, relayed first, is dropped: no model request carries it and it
    // starts no turn. The requests other agents address to the controller reach it, each as a
    // card whose wake starts a turn: an agent's own Envoy message to the controller's session,
    // and a message an agent sends through Dispatch for its person, whose actor's `act` names the
    // agent. Dispatch does not accept that one as a person's turn, so it stays a card, and the
    // controller refuses it to no one.
    const strayCard = `STRAY-CARD-${randomUUID().slice(0, 8)}`;
    expect(
      await listener.relay(controller, {
        event_id: randomUUID(),
        source: "agent",
        source_session: PEER_SESSION,
        source_event_id: `agent.${PEER_SESSION}.${randomUUID()}`,
        topic: "notifications.role.legion-other-reviewer",
        dedupe_key: `agent.${controller}.${randomUUID()}`,
        issued_at: Date.now(),
        payload_summary: strayCard,
        payload: "",
        trace_id: randomUUID(),
      })
    ).toBe("received");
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
    const peerTurn = await session.nextTurn("the model request the peer's card wakes");
    expect(conversation(peerTurn.request)).toContain(peerCard);
    expect(conversation(peerTurn.request)).not.toContain(strayCard);
    peerTurn.reply("Read the peer's message.");
    await settles("the peer card's turn to settle");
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
    const agentTurn = await session.nextTurn("the model request of the agent's Dispatch message");
    expect(conversation(agentTurn.request)).toContain(peerWords);
    agentTurn.reply("Read the agent's message.");
    await settles("the agent message's turn to settle");
    const stored = JSON.stringify(
      await live.asPerson<unknown>("GET", `/api/v1/messages/${agentMessage.id}`)
    );
    await recordProof({ when: "the agent's message, as Dispatch reads it", message: stored });
    expect(stored).not.toContain("The message was not sent");
    const probe = `PROMPT-AFTER-PEERS-${randomUUID().slice(0, 8)}`;
    session.deliver(probe);
    const probed = await session.nextTurn("the daemon prompt's model request after the peers");
    expect(rereadIn(probed.request).rest).toContain(probe);
    // The texts outside the re-read that carry the open request's words before the compaction:
    // the turn it started, and pi-envoy's reference of what people wrote to this session in the
    // last 72 hours, which it reads from Dispatch by the session's id.
    const carriersBefore = placesOutsideTheReread(rereadIn(probed.request).rest, open.words).length;
    await recordProof({ when: "the last model request before the compaction", carriersBefore });
    expect(conversation(probed.request)).not.toContain(strayCard);
    probed.reply("Prompt answered.");
    await settles("the daemon prompt's turn to settle");
    // One turn each: the start, the three requests, the peer's card, the agent's Dispatch message
    // and the prompt; the dropped message started none.
    expect(session.turns).toHaveLength(7);

    // The controller closes two, as its job says it closes a record: with its outcome.
    const closed: ClosedRequest[] = [
      { ...done, outcome: `done: the board shows it (${randomUUID().slice(0, 8)})` },
      {
        ...declined,
        outcome: `declined: the project holds no such board (${randomUUID().slice(0, 8)})`,
      },
    ];
    for (const each of closed) await closeRequest(live, controller, each.key, each.outcome);

    // The compaction, and the daemon's next prompt.
    if (rereadArm === "off") await writeFile(rereadOffFrom, "");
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
    // The re-read goes after the request's last message, the daemon's prompt.
    expect(rereadIn(compacted.request).rest).toContain(afterCompaction);
    expect(conversation(compacted.request)).toContain(summary);
    // The compaction summarized the turn the open request started, so fewer texts outside the
    // re-read carry its words than before it. The two closes came after the read at the start, so
    // this read names them with their outcomes.
    const carriersAfter = await expectTheRecords(
      compacted.request,
      open,
      closed,
      "after the compaction",
      { only: false, closedShown: true }
    );
    expect(carriersAfter).toBeLessThan(carriersBefore);
    compacted.reply("Prompt after the compaction answered.");
    await settles("the turn after the compaction to settle");

    // The process dies and the daemon resumes the session, then gives it its start prompt. The
    // session records the read after the compaction, and the two closes came before it.
    await session.restart(["--resume", controller]);
    expect((await session.state()).sessionId).toBe(controller);
    session.deliver(START_MESSAGE);
    const resumed = await session.nextTurn("the first model request after the resume");
    await expectTheRecords(resumed.request, open, closed, "after the resume", {
      only: false,
      closedShown: false,
    });
    resumed.reply("Start procedure done after the resume.");
    await settles("the resumed start turn to settle");

    // The process dies and the daemon starts a new session, which holds no transcript of any
    // request and no read of its own: the records on Dispatch are all it has, and it reads the
    // closes of the day before.
    await session.restart();
    const fresh = (await session.state()).sessionId;
    expect(typeof fresh === "string" && fresh !== controller).toBe(true);
    session.deliver(START_MESSAGE);
    const renewed = await session.nextTurn("the first model request of the new session");
    // A new session's id reads no answers of the old one's, so the re-read is the one path here.
    await expectTheRecords(renewed.request, open, closed, "of the new session", {
      only: true,
      closedShown: true,
    });
    renewed.reply("Start procedure done in the new session.");
    await settles("the new session's start turn to settle");

    // No message of the person's but the three, and the agent's.
    expect(listener.sends.map((each) => each.target)).toEqual([
      controller,
      controller,
      controller,
      controller,
    ]);

    // A person's side turn and a comment side turn each reach the model and get their replies
    // to Dispatch, once each passes the check against the copy Dispatch stored.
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
  },
  COLD_PANE_GUARD_MS
);

/** A daemon-launched controller on a real Dispatch, past its start turn. */
interface RecordsController {
  readonly session: DaemonController;
  readonly live: DispatchCliLive;
  readonly listener: DispatchListener;
  /** The session that claimed the controller role first. */
  readonly controller: string;
  /** The model requests answered so far: the next one is `session.turns[taken]`, and the start
   *  turn's is `session.turns[taken - 1]`. */
  readonly taken: number;
}

/**
 * Forwards `request`, which a case's proxy in front of the Dispatch stack took, to the stack at
 * `upstream`, and answers what the stack answered, as the stack sent it. Dispatch gzips an answer
 * of 1 KiB or more for a caller that takes gzip (`compressAnswers`,
 * packages/envoy/internal/dispatch/api/response_compression.go). Bun's fetch decodes such an answer
 * and keeps its `Content-Encoding: gzip`, so the controller's own fetch would decode it a second
 * time and fail with `ZlibError`; `decompress: false` passes the compressed body on with its
 * header, as the rig's Dispatch proxy does (scripts/skill-scenarios/dispatch-proxy.ts, `forward`).
 */
function forwardToStack(upstream: string, request: Request): Promise<Response> {
  const url = new URL(request.url);
  return fetch(new Request(new URL(url.pathname + url.search, upstream), request), {
    decompress: false,
  });
}

/**
 * Starts a case's real Dispatch in `directories`, its Envoy listener the stand-in at `base`, on
 * the server this file builds once (`dispatchServer`). Dispatch makes every send to a session on
 * its own identity at the listener, and with none it refuses each send before it calls the
 * listener (`ErrNoListenerIdentity`, packages/envoy/internal/dispatch/envoy/client.go, `Send`), so
 * a person's message would never reach the stand-in. The stack is given an account token file, as
 * a deployment gives Dispatch its projected token and as cmd/dispatch's own tests give theirs
 * (`startDispatchProcessWith`): any token, since the stand-in checks no bearer.
 */
async function startCaseDispatch(
  directories: DispatchCliDirectories,
  base: string
): Promise<DispatchStack> {
  const accountToken = path.join(directories.state, "envoy-account-token");
  await writeFile(accountToken, `${fixtureSecret("envoy")}\n`, { mode: 0o600 });
  return startDispatchStack({
    work: directories.stack,
    server: await dispatchServer(),
    env: { ENVOY_URL: base, ENVOY_ACCOUNT_TOKEN_FILE: accountToken },
  });
}

/**
 * Starts the controller the daemon launches, as the open-records case above does, on a real
 * Dispatch (`startDispatchStack`, in `directories`, on a database of its own, the stand-in its
 * Envoy listener) whose project holds no record yet, and answers its start turn. `register`
 * answers the controller's registrations in place of the fixture. `dispatchURL` makes the URL the
 * controller is given as DISPATCH_URL from the stack's own, which it is given otherwise.
 */
async function startRecordsController(
  directories: DispatchCliDirectories,
  options: {
    readonly register?: NonNullable<StandinHooks["register"]>;
    readonly dispatchURL?: (stack: string) => Promise<string>;
  } = {}
): Promise<RecordsController> {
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
        stack = await startCaseDispatch(directories, base);
        cleanup.push(() => running().stop());
        await live.asPerson("POST", "/api/v1/projects", {
          key: DISPATCH_PROJECT,
          name: "Legion open records",
        });
        return {
          LEGION_ROLE_PROFILE: "rebuilt",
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
  return { session, live, listener, controller, taken: session.turns.length };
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
// new session checks the copy against the one Dispatch stored, which names the dead session as
// its recipient and the new one as its successor, settles it, and takes it as its turn.
//
// Dispatch and the person's message are the real server's, sent as a person sends it. What stands
// in is the listener (`dispatchListener`): its store of the message while no consumer reads it,
// its copy at the claim, its successor answer, and its relay's redelivery of a copy the session
// sends back. The copy lands at the claim, before the new session's start turn, and the session
// sends it back while its start turn is still to run (the startup mark, `checkControllerRequest`
// in packages/pi-envoy/extensions/envoy.ts). The listener delivers it again only after a wait of
// its own (`relayNakDelayFor`, 1 s and then doubling), which outlasts that hold; the stand-in
// delivers it again once the new session's start turn has reached the model, the moment the hold
// has ended, so the copy is taken whatever the machine's load makes of the time between the claim
// and that turn. A session that kept sending the copy back after its start turn still answers
// `nak` to every delivery the case allows, and fails the row.
test.skipIf(skip || !dispatchStackEnabled)(
  "a person's message that the listener hands from the controller's dead session to the session replacing it reaches the new session's model",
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
    const { session, live, listener, controller, taken } = await startRecordsController(
      handoverDirectories,
      {
        register: (body) => {
          const registering = typeof body.sessionId === "string" ? body.sessionId : "";
          first ??= registering;
          return Response.json(
            registering === first ? registered : { ...registered, replaces: first }
          );
        },
      }
    );

    listener.redeliverHandoversWhen(() =>
      session.until("the new session's start turn at the model", () =>
        session.turns.length > taken ? true : undefined
      )
    );
    listener.hold(controller);
    const words = `REQUEST-HANDED-${randomUUID().slice(0, 8)}: please look at the board.`;
    await live.asPerson<{ readonly id: string }>("POST", `/api/v1/agents/${controller}/messages`, {
      body: words,
      delivery: "steer",
    });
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
    expect(answered.value.at(-1)).toBe("done");
    await answerUntilWordsReachTheModel(session, answered.next, words);
  },
  COLD_PANE_GUARD_MS
);

// Dispatch answers 503 to the read of a person's stored message for the first three deliveries of
// its frame, as a Dispatch that restarts does. The controller cannot check the frame against the
// copy Dispatch stored, so it sends the frame back to the relay each time, and takes it as its turn
// once the read answers.
test.skipIf(skip || !dispatchStackEnabled)(
  "a person's request waits in the relay while Dispatch cannot answer the read of its stored copy, and reaches the model after recovery",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    let unavailable = true;
    let threadPath: string | undefined;
    let refusedCalls = 0;
    const { session, live, listener, controller, taken } = await startRecordsController(
      outageDirectories,
      {
        dispatchURL: async (upstream) => {
          const proxy = Bun.serve({
            hostname: "127.0.0.1",
            port: 0,
            fetch(request) {
              const url = new URL(request.url);
              if (unavailable && request.method === "GET" && url.pathname === threadPath) {
                refusedCalls += 1;
                return Response.json(
                  { code: "UNAVAILABLE", message: "Dispatch restarting" },
                  { status: 503 }
                );
              }
              return forwardToStack(upstream, request);
            },
          });
          cleanup.push(() => proxy.stop(true));
          return proxy.url.href;
        },
      }
    );
    listener.hold(controller);
    const words = "Please read the issue board after Dispatch comes back.";
    const sent = await live.asPerson<{ readonly id: string }>(
      "POST",
      `/api/v1/agents/${controller}/messages`,
      { body: words, delivery: "steer" }
    );
    threadPath = `/api/v1/messages/${sent.id}`;
    const frame = await session.until(
      "Dispatch's stored delivery",
      () => listener.held(controller)[0]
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
    await answerUntilWordsReachTheModel(session, answered.next, words);
  },
  COLD_PANE_GUARD_MS
);

// Dispatch refuses the re-read's reads of the labelled issues from the controller's start on, and
// answers them once more from its second prompt. The start turn's request says that the open
// records could not be read, never that none is open, and the next request, which the failed read
// left due, reads them again and names the record the controller filed meanwhile.
test.skipIf(skip || !dispatchStackEnabled)(
  "a re-read that Dispatch refuses says that the records could not be read, and the next request reads them again",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    let refusing = true;
    let refusedReads = 0;
    const { session, live, controller, taken } = await startRecordsController(
      refusedReadDirectories,
      {
        dispatchURL: async (upstream) => {
          const proxy = Bun.serve({
            hostname: "127.0.0.1",
            port: 0,
            fetch(request) {
              const url = new URL(request.url);
              if (
                refusing &&
                request.method === "GET" &&
                url.pathname === "/api/v1/issues" &&
                url.searchParams.get("label") === REQUEST_LABEL
              ) {
                refusedReads += 1;
                return Response.json(
                  { code: "FORBIDDEN", error: "The issue list is closed to this token" },
                  { status: 403 }
                );
              }
              return forwardToStack(upstream, request);
            },
          });
          cleanup.push(() => proxy.stop(true));
          return proxy.url.href;
        },
      }
    );
    const start = session.turns[taken - 1];
    if (start === undefined) throw new Error("the controller made no start request");
    const failed = rereadIn(start.request).rereads.at(-1);
    await recordProof({ when: "the start request under the refused read", newest: failed ?? null });
    expect(refusedReads).toBeGreaterThan(0);
    expect(failed).toContain("could not be read");
    expect(failed).not.toContain("None is open");

    refusing = false;
    // Long enough that Dispatch's answer to the re-read's list is past the 1 KiB it gzips from
    // (`compressAnswers`) whatever else the row holds, so the read through the case's proxy is a
    // compressed answer every time (`forwardToStack`), and within the re-read's cut
    // (`SUMMARY_LIMIT`), which shows the words whole.
    const words = `REQUEST-AFTER-REFUSAL-${randomUUID().slice(0, 8)}: please look at the board. ${"Each open card needs its owner named and its next step written down before the review. ".repeat(4).trimEnd()}`;
    expect(words.length).toBeLessThanOrEqual(SUMMARY_LIMIT);
    const key = await fileRequest(live, controller, words);
    const prompt = `PROMPT-AFTER-REFUSAL-${randomUUID().slice(0, 8)}`;
    session.deliver(prompt);
    const next = await session.nextTurn("the model request after the refused re-read");
    const read = rereadIn(next.request).rereads.at(-1);
    await recordProof({ when: "the request after the refused read", newest: read ?? null });
    expect(read).toContain(`- dispatch://${key} · `);
    expect(read).toContain(words);
    next.reply("Prompt answered.");
    await session.until("the prompt's turn to settle", async () =>
      (await session.state()).isSettled ? true : undefined
    );
  },
  COLD_PANE_GUARD_MS
);

// An RPC abort stops the daemon's start turn. The next deliberate prompt still works.
test.skipIf(skip)(
  "an RPC abort stops the daemon-launched controller's start turn without starting another",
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
    expect(conversation(start.request)).toContain(START_MESSAGE_JSON);
    expect(conversation(start.request)).not.toContain(card.summary);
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
    expect(conversation(probe.request)).toContain(prompt);
    expect(conversation(probe.request)).not.toContain(card.summary);
    expect(conversation(probe.request)).not.toMatch(WAKE_TEXT);
    probe.reply("Probe answered.");
    await session.until("the session to settle", async () =>
      (await session.state()).isSettled ? true : undefined
    );
    expect(session.turns).toHaveLength(2);
  },
  COLD_PANE_GUARD_MS
);

// The operator's controller already listens during startup, before the start command runs.
test.skipIf(skip)(
  "a peer card cannot start the operator's controller before its start command runs",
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
    const first = conversation(start.request);
    expect(first).toContain(START_MESSAGE_JSON);
    expect(first).not.toContain(card.summary);
    expect(first).not.toMatch(WAKE_TEXT);
    start.reply("Start procedure done.");

    await settledOn(session, "Start procedure done.");
    expect(session.turns).toHaveLength(1);
    await session.transcriptWhole();
    expect((await session.transcriptLines()).some((line) => line.includes(card.summary))).toBe(
      false
    );
  },
  COLD_PANE_GUARD_MS
);

// If no start prompt is sent, the operator still owns the first turn.
for (const variant of ["the start claim never answers", "the start command never runs"] as const) {
  test.skipIf(skip)(
    `the operator can start the first turn when ${variant}`,
    async () => {
      useRowGuard(COLD_PANE_GUARD_MS);
      const startupHold = newHold();
      const registration = newHold();
      const session = await startController(
        {
          startupHold,
          register: async () => {
            await registration.wait();
            return Response.json({ error: "case over" }, { status: 503 });
          },
        },
        variant === "the start command never runs" ? CONTROLLER_ARGS.slice(0, -1) : CONTROLLER_ARGS
      );
      cleanup.push(async () => registration.release());
      cleanup.push(async () => startupHold.release());
      await session.until("both controller extensions to start", () =>
        startupHold.reached() ? true : undefined
      );
      startupHold.release();
      if (variant === "the start claim never answers") {
        await session.until("the start claim to reach the daemon", () =>
          registration.reached() ? true : undefined
        );
      }
      const typed = `TYPED-${randomUUID().slice(0, 8)}`;
      session.terminal.write(typed);
      await session.shows("the typed text in the composer", typed);
      expect(session.turns).toHaveLength(0);
      session.terminal.write("\r");
      const first = await session.nextTurn("the operator's first turn's model request");
      expect(conversation(first.request)).toContain(typed);
      expect(conversation(first.request)).not.toContain(START_MESSAGE_JSON);
      first.reply("Typed message answered.");
      await settledOn(session, "Typed message answered.");
      expect(session.turns).toHaveLength(1);
    },
    COLD_PANE_GUARD_MS
  );
}

// An older daemon's notice waits while its listener registration lapses. When it returns, the
// controller reads the notice once. When the controller loses its role both lanes close. The
// controller runs on a 250 ms registration heartbeat (ENVOY_HEARTBEAT_MS, which pi-envoy reads),
// since each step the row waits for - a refused registration, the one accepted again, the role's
// end - comes at a heartbeat's pass.
test.skipIf(skip)(
  "a legacy notice is read once after registration returns and the controller lanes close when the role ends",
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
        legacyNotices: true,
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
      { slackChannels: [SLACK_CHANNEL], heartbeatMs: 250 }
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
    expect(conversation(start.request)).toContain(START_MESSAGE_JSON);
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

    /** Every transcript line that holds `text`: what a reader of the session sees of it. */
    const written = async (text: string): Promise<string[]> =>
      (await session.transcriptLines()).filter((line) => line.includes(text));
    // The redelivery did not create a second card.
    const noticeWritten = await written(notice.summary);
    expect(noticeWritten).toHaveLength(1);
    expect(noticeWritten[0]).toContain('"custom_message"');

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

    // Deliver to the old session after it has removed both subjects. A deliberate RPC prompt
    // then shows what reached the model.
    const afterNotice = inbound.storeNotice();
    await afterNotice.deliver(claimed);
    const afterMention = inbound.storeMention(SLACK_CHANNEL);
    await afterMention.deliver(claimed);
    const probe = `PROBE-${randomUUID().slice(0, 8)}`;
    session.deliver(probe);
    await read("the deliberate prompt after the role ended", probe);
    expect(await written(afterNotice.summary)).toEqual([]);
    expect(await written(afterMention.summary)).toEqual([]);
    for (const { request } of session.turns) {
      expect(conversation(request)).not.toContain(afterNotice.summary);
      expect(conversation(request)).not.toContain(afterMention.summary);
    }
  },
  COLD_PANE_GUARD_MS
=======
  COLD_PANE_GUARD_MS + STUCK_TURN_GUARD_MS
>>>>>>> 46ca9037265a3fb1cbaba03c7eb8cc18a52c332f
);
