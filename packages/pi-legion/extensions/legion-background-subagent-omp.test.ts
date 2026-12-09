import { afterEach, expect, test } from "bun:test";
import { createHash, randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import * as path from "node:path";
import {
  type Block,
  bunOptionsPath,
  type Cleanup,
  call,
  deleteRelayCapturingStreams,
  deliveryFor,
  isRequestOf,
  isSelfCheck,
  messageStream,
  newestMessage,
  type OmpNatsRun,
  ompNatsGuard,
  ompRoot,
  type Request,
  sendRelayFrame,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { observeAction } from "@legion/test-fixtures/action-observation";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import {
  markIndex,
  markRecord,
  stampAfter,
  stepsOf,
  TIMER_APIS,
  TIMER_RECORD_FILE,
  TIMER_RECORD_ROOTS,
  type TimerOnTheWay,
  type TimerStep,
  timersBetween,
} from "@legion/test-fixtures/timer-record";
import { completeLines } from "@legion/test-fixtures/transcript-lines";
import { timeLeft, until } from "@legion/test-fixtures/wait";

// On the real Oh My Pi: a Legion role pane dispatches `deep-worker`, gets its
// `task` call back while the subagent is still running, reads a message that arrives in the
// meantime, and is woken by the job's own result. Legion writes no Oh My Pi settings overlay,
// so `async.enabled` and `bash.autoBackground.enabled` are the pinned binary's own defaults,
// and no agent the plugin ships declares `blocking`; nothing in the plugin decides any of this,
// which is exactly why only the real binary can say it. A pin whose defaults turned background
// work off, or a `blocking: true` put back into agents/deep-worker.md, would hold the pane in the
// foreground for the whole subagent — deaf to its messages — with every unit test still green.
// The pane is a role session as a pod runs one: pi-envoy's extension and this package's root
// (the root, not extensions/legion.ts, so Oh My Pi discovers the `agents/` beside it), the role's
// LEGION_* environment against a stand-in daemon, real NATS, and no `--config` overlay and no
// `async` or `bash` settings in the profile, so the pin's own `--mode rpc` defaults decide.
// LEGION_TEST_OMP names the binary and LEGION_TEST_NATS_URL the NATS server, as in
// controller-start-omp.test.ts. A run without both skips, except on GitHub Actions, where the
// pi-legion job supplies both (`ompNatsGuard`). The message is published over the core NATS
// client protocol on a socket rather than through the `nats` package: extensions/legion.test.ts
// and extensions/legion-role-claim.test.ts replace `nats` for their whole process, and a socket
// keeps this case green in a run that loads them.
const { skip, setup } = ompNatsGuard();

/** The pane's role, tree and issue; the stand-in daemon answers that this claim owes nothing. */
const ROLE = "implementer";
const TREE = "BGSUB-1";
const ISSUE = "BGSUB-2";

/** The registration secret the stand-in daemon answers, and the boot token the pane starts with. */
const REGISTRATION_SECRET = fixtureSecret("reg");
const BOOT_TOKEN = fixtureSecret("boot");

/**
 * The daemon's assignment, sent as the RPC prompt. Every turn of the role's own conversation
 * carries it, and nothing else the pane sends the gateway does, so it is what tells a role turn
 * from the subagent's turn and from a side request.
 */
const ASSIGNMENT = `Implement ${ISSUE}. BGSUB-ROLE-ASSIGNMENT.`;

/** The spec's bound on a message the role is sent while its worker runs: it is in the role's
 *  context at a model turn within 30 s of reaching the session. */
const MESSAGE_BOUND_MS = 30_000;

/** The pane's own plugin code, whose timers the record keeps: pi-envoy, this package and the
 *  sources both run (`@legion/test-fixtures/timer-record`). */
const PANE_ROOTS = [
  path.resolve(import.meta.dir, "../../pi-envoy/extensions"),
  path.resolve(import.meta.dir, "../../pi-envoy/src"),
  path.resolve(import.meta.dir, "../../envoy-client/src"),
  path.resolve(import.meta.dir, "../../pi-shared/src"),
  import.meta.dir,
  path.resolve(import.meta.dir, "../src"),
];

/** What the subagent reports, which the finished job's result must carry back to the role. */
const SUBAGENT_REPORT = "BGSUB-SUBAGENT-REPORT: the scratch check passed.";

/** What the message published while the subagent runs says. */
const MESSAGE_SUMMARY = "BGSUB-MESSAGE: answer the reviewer's question about the retry bound.";

// The one row of this file starts a cold role pane (a pinned Oh My Pi binary spawning and
// registering over NATS), which reads 5-6 s, more than Bun's 5000 ms default. It takes a guard of
// its own, in every mode (`bun test`, `--parallel`, `bun run test`): the row body calls
// `useRowGuard` for the shared wait's deadline and passes the same value as `test`'s third argument
// for Bun's row kill, and the afterEach passes it as its own hook timeout, because the cleanup's
// raw awaits (killing omp, stopping the stub server) also outlast 5000 ms under load. See
// packages/pi-legion/package.json's "//" note for the reading and its run.
const COLD_PANE_GUARD_MS = 300_000;
const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

/** A Messages request's whole conversation, as one string to find texts in. */
function conversation(request: Request): string {
  return JSON.stringify(request.body.messages ?? null);
}

/** Whether a Messages request is the subagent's own: only its system prompt carries the body of
 *  agents/deep-worker.md, which the pane loads from this package's root. The body tells it, never
 *  its place in the order: the pane also sends side requests the host answers at once (the task
 *  label, the run-end self-check, a skill's routing-hint compression), and those arrive among the
 *  turns. */
const isSubagentRequest = isRequestOf(
  path.resolve(import.meta.dir, "..", "agents", "deep-worker.md")
);

/**
 * Whether a Messages request is a turn of the role's own conversation: it carries the daemon's
 * assignment and is not a side turn. A side turn (pi-envoy's run-end self-check, `isSelfCheck`)
 * is an ordinary Messages request over a snapshot of that same conversation, so the assignment
 * alone would take it for a turn.
 */
function isRoleTurn(request: Request): boolean {
  if (isSubagentRequest(request) || isSelfCheck(request)) return false;
  return conversation(request).includes("BGSUB-ROLE-ASSIGNMENT");
}

/**
 * One moment the case observed: `at` is the wall clock, which the report at the end is measured
 * in, and `order` is a counter minted with it, which is what every assertion is made on.
 * Date.now() has a one-millisecond floor, and the moments this case orders are
 * separated by the host's own work rather than by any wait: a request the stand-in takes and the
 * reply the case sends next land inside one millisecond often enough on a loaded runner that a
 * `<` between their stamps fails on an order that is in fact right. Every moment here is minted
 * by this process, in the order the process saw them, so the counter cannot tie.
 */
interface Moment {
  readonly at: number;
  readonly order: number;
}

let moments = 0;

/** Stamps the moment it is called; the case's only source of a `Moment`. */
function moment(): Moment {
  moments += 1;
  return { at: Date.now(), order: moments };
}

/** One Messages request the stand-in holds until the case answers it, and when it arrived. */
interface Held {
  readonly request: Request;
  /** When the stand-in took it, which for the subagent's is when the subagent really started. */
  readonly arrived: Moment;
  /** Answers it, returning the moment the stand-in let it go. */
  reply(blocks: readonly Block[]): Moment;
}

/**
 * A role-lane message as the Envoy listener forwards it to the role holder's agent subject: the
 * envelope keeps the role topic. The listener forwards each role message once from one shared
 * role-lane queue group, stored only, with no receipt
 * (.dispatch/architecture/envoy-listener.md), so this one is published with no reply inbox and
 * the case's stamp is the publish, under a dedupe key minted per label as pi-envoy's
 * card-delivery-omp.test.ts builds it.
 */
function forwardedRoleEnvelope(summary: string, label: string): string {
  const minted = createHash("sha256").update(label).digest("hex").slice(0, 32);
  return JSON.stringify({
    event_id: `evt-${label}`,
    source: "envoy",
    source_event_id: `source-${label}`,
    topic: `${"notifications.role"}.legion-bgsub-${ROLE}`,
    dedupe_key: `envoy.role.forward.publish.${minted}`,
    issued_at: Date.now(),
    payload_summary: summary,
    trace_id: `trace-${label}`,
  });
}

/**
 * A core NATS client on a socket, which relays one frame of the session's consumer as the
 * listener does. The `nats` package is deliberately not imported (see the file header), so the
 * socket is written here; what a relay frame is, and what counts as the session taking one, is
 * not written here at all. This implements the one call `sendRelayFrame` needs of a connection
 * (`RelayConnection`, packages/pi-shared/test/omp-harness.ts) - one request on a reply inbox of
 * its own, answered with the session's own word - and that shared helper does the rest: the
 * header block, the resend while the pane has not subscribed its deliver subject yet, the
 * deadline, and the refusal by name of a `nak` or any other word that is no take. A rig that
 * read the arrival of any reply as a take would read a closed session's refusal as one.
 *
 * A session takes its messages from that relay alone now (INFRA-771), so nothing reaches it on
 * its agent subject. The stamp returned is the moment the answered send went out, which is the
 * message's arrival: it is earlier than the session's own reply, so measuring the role's next
 * turn against it is the stronger of the two readings.
 */
async function natsRelay(
  url: string,
  /** The pane's own ending: its error fails a send at once, rather than at the row's deadline. */
  stopped: { readonly error?: unknown }
): Promise<(sessionID: string, payload: string, seq: number) => Promise<Moment>> {
  const address = new URL(url);
  const inbox = `_INBOX.bgsub.${randomUUID()}`;
  // One waiter per request, under the inbox subject that request named: the socket hands it the
  // first answer on that subject and forgets it.
  const waiting = new Map<string, (answer: { word: string; noResponders: boolean }) => void>();
  let requests = 0;
  let buffered = Buffer.alloc(0);
  const socket = await Bun.connect({
    hostname: address.hostname,
    port: Number(address.port),
    socket: {
      data(nats, chunk) {
        buffered = Buffer.concat([buffered, chunk]);
        for (;;) {
          const end = buffered.indexOf("\r\n");
          if (end === -1) return;
          const line = buffered.subarray(0, end).toString();
          // A MSG's payload follows its line and can hold anything, so its byte count — the
          // line's last field — is what says where the next line starts.
          if (line.startsWith("MSG ") || line.startsWith("HMSG ")) {
            // MSG <subject> <sid> [reply] <bytes>, and HMSG the same with <header bytes> before
            // <bytes>: the last field says where the next line starts, and for an HMSG the one
            // before it says how much of that is the header block.
            const fields = line.split(" ");
            const bytes = Number(fields[fields.length - 1]);
            if (buffered.length < end + 2 + bytes + 2) return;
            const read = buffered.subarray(end + 2, end + 2 + bytes).toString();
            buffered = buffered.subarray(end + 2 + bytes + 2);
            const headerBytes = line.startsWith("HMSG ") ? Number(fields[fields.length - 2]) : 0;
            const subject = fields[1] ?? "";
            const answer = waiting.get(subject);
            if (answer !== undefined) {
              waiting.delete(subject);
              // The server answers a request nobody is subscribed for itself, with a header
              // block carrying 503 and no body at all (`no_responders` in the CONNECT below).
              // A session's own answer is its word, with no header block.
              answer({
                word: read.slice(headerBytes),
                noResponders: read.slice(0, headerBytes).includes(" 503"),
              });
            }
            continue;
          }
          buffered = buffered.subarray(end + 2);
          if (line.startsWith("PING")) nats.write("PONG\r\n");
        }
      },
    },
  });
  cleanup.push(async () => {
    socket.end();
  });
  // `no_responders` is what makes a frame sent before the session subscribed fail at once
  // rather than at the request's own timeout, so the helper sends it again straight away.
  socket.write(
    'CONNECT {"verbose":false,"pedantic":false,"protocol":1,"headers":true,"no_responders":true}\r\n'
  );
  socket.write(`SUB ${inbox}.* 1\r\n`);

  /** The header set `sendRelayFrame` fills, which this writes out as the wire block it sends. */
  interface FrameHeaders {
    set(name: string, value: string): void;
    /** The header block as the wire carries it, its trailing blank line included. */
    block(): string;
  }
  const newHeaders = (): FrameHeaders => {
    const held: string[] = [];
    return {
      set(name: string, value: string): void {
        held.push(`${name}: ${value}\r\n`);
      },
      block(): string {
        return `NATS/1.0\r\n${held.join("")}\r\n`;
      },
    };
  };
  // One connection view per send, each writing the moment of its own requests into that send's
  // own variable: nothing is shared between sends, so two running at once would still each read
  // the send the session answered.
  const connectionStamping = (stamp: (at: Moment) => void) => ({
    request(
      subject: string,
      payload: Uint8Array,
      options: { readonly timeout: number; readonly headers?: FrameHeaders }
    ): Promise<{ readonly data: Uint8Array }> {
      requests += 1;
      const reply = `${inbox}.${requests}`;
      // A request with no header set, as `deleteRelayCapturingStreams` sends to the JetStream
      // API, goes out with an empty header block.
      const headers = (options.headers ?? newHeaders()).block();
      const headerBytes = Buffer.byteLength(headers);
      const total = headerBytes + payload.byteLength;
      const answered = Promise.withResolvers<{ readonly data: Uint8Array }>();
      // The one real timer here: the server says nothing at all about a send no session has
      // subscribed for, so only this bound tells the helper to send the frame again.
      const timer = setTimeout(() => {
        waiting.delete(reply);
        answered.reject(new Error(`no answer on ${reply} within ${options.timeout} ms`));
      }, options.timeout);
      waiting.set(reply, ({ word, noResponders }) => {
        clearTimeout(timer);
        if (noResponders) {
          // The code nats.js gives the same answer, which `deleteRelayCapturingStreams` reads as a
          // server with no JetStream.
          answered.reject(Object.assign(new Error(`no responder on ${subject}`), { code: "503" }));
          return;
        }
        answered.resolve({ data: new TextEncoder().encode(word) });
      });
      stamp(moment());
      socket.write(
        `HPUB ${subject} ${reply} ${headerBytes} ${total}\r\n${headers}${Buffer.from(payload).toString()}\r\n`
      );
      return answered.promise;
    },
  });
  // No stream another suite left on this server may answer the frames
  // (`deleteRelayCapturingStreams`).
  await deleteRelayCapturingStreams(connectionStamping(() => {}));
  return async (sessionID, payload, seq) => {
    // The moment of the send the session answered: the helper resends until one is answered, and
    // each request of this send writes its own moment here as it goes out. The sends end at the
    // row's deadline, as every other wait of the row does, rather than a fixed span after they
    // start (the helper's own default); `timeLeft()` is floored, as the helper's refusal names the
    // bound it kept.
    let sent = moment();
    await sendRelayFrame({
      connection: connectionStamping((at) => {
        sent = at;
      }),
      newHeaders,
      sessionID,
      subject: `notifications.agent.${sessionID}`,
      payload: new TextEncoder().encode(payload),
      seq,
      withinMs: Math.floor(timeLeft()),
      stopped,
    });
    return sent;
  };
}

/** The role pane the case runs, and what it lets the case do to it. */
interface RolePane {
  /** Every Messages request the stand-in holds, in arrival order. */
  readonly held: readonly Held[];
  /** The session id the pane registered with the listener, whose consumer the relay frames feed. */
  readonly sessionId: string;
  /** When the host printed its first `agent_end` frame, once it has. */
  firstAgentEnd(): Moment | undefined;
  /** Waits for a held Messages request `match` accepts that the case has not taken yet. */
  next(what: string, match: (request: Request) => boolean): Promise<Held>;
  /** Relays `payload` to the pane as its consumer's frame, returning the frame's stamp. */
  publish(payload: string): Promise<Moment>;
  /** Waits through the shared wait until `probe` returns a value, failing at the row's deadline
   * or when omp exits. */
  until<T>(what: string, probe: () => T | undefined): Promise<T>;
  /** Every timer the pane's own plugin code armed and fired so far, in the pane process's order
   *  (`@legion/test-fixtures/timer-record`, loaded into the pane as one more extension). */
  timerRecord(): Promise<readonly TimerStep[]>;
  /** Writes a mark named `mark` into the timer record, from the test's process. */
  markRecord(mark: string): void;
  /**
   * Waits until a read of the timer record holds the mark `mark` and a stamp of its writer past
   * it, and returns that read: the record was still being written, and its reads see the writes,
   * after the mark. A writer that stopped, or a read that returns an old copy, fails the wait by
   * name at the row's deadline. A stamp whose canary misses a timer call the record wraps fails
   * at once: the record could not see that call's timers.
   */
  recordThrough(mark: string): Promise<readonly TimerStep[]>;
}

/**
 * Starts one Legion role pane on the real Oh My Pi: pi-envoy's extension and this package's root,
 * the role's LEGION_* environment against a stand-in that is the model gateway, the daemon's
 * claim and grant routes and the Envoy listener, and the real NATS server. The daemon answers that
 * the claim owes nothing (`POST /legion/v1/claims/owed`), so the phase reminder
 * (src/phase-reminder.ts) puts no reminder in front of the pane and adds no turn of its own. Every
 * Messages request is held for the case except a side request — the task label, a self-check, a
 * skill's routing-hint compression — which is answered at once with one word, since none of them
 * is a turn and a held one would stall the host inside the work the case is timing.
 */
async function startRolePane(run: OmpNatsRun): Promise<RolePane> {
  const { binary, nats } = run;
  const registered: Record<string, unknown> = JSON.parse(
    await readFile(
      path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/register.json"),
      "utf8"
    )
  );
  const { home, workspace, sessions } = await ompRoot(binary, "legion-bgsub-", cleanup);

  const held: Held[] = [];
  let sides = 0;
  let grants = 0;
  const { requests, base } = serveStandin(cleanup, async (url, body) => {
    if (url.pathname === "/anthropic/v1/messages") {
      const request: Request = { path: url.pathname, body };
      if (!isSubagentRequest(request) && !isRoleTurn(request)) {
        sides += 1;
        return new Response(
          messageStream([{ type: "text", text: "PROCEEDING" }], `side_${sides}`),
          {
            headers: { "content-type": "text/event-stream" },
          }
        );
      }
      const answer = Promise.withResolvers<string>();
      const index = held.length;
      held.push({
        request,
        arrived: moment(),
        reply(blocks) {
          const released = moment();
          answer.resolve(messageStream(blocks, `msg_${index}`));
          return released;
        },
      });
      return new Response(await answer.promise, {
        headers: { "content-type": "text/event-stream" },
      });
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    if (url.pathname === "/legion/v1/claims/register") {
      return Response.json({
        ...registered,
        claimToken: `legion-bgsub-${ISSUE.toLowerCase()}-${ROLE}`,
        tree: TREE,
        issue: ISSUE,
        role: ROLE,
        generation: 1,
        secret: REGISTRATION_SECRET,
      });
    }
    if (url.pathname === "/legion/v1/claims/ready") return new Response(null, { status: 204 });
    if (url.pathname === "/legion/v1/grants") {
      grants += 1;
      return Response.json({
        grantId: `bgsub-grant-${grants}`,
        expiresAt: "2099-01-01T00:00:00Z",
      });
    }
    if (url.pathname === "/legion/v1/claims/owed") return Response.json({ owes: false, work: "" });
    if (url.pathname.startsWith("/legion/")) {
      return Response.json({ error: `no stand-in route ${url.pathname}` }, { status: 404 });
    }
    // The Envoy listener, which serves `/v1/` and nothing else: registration, the role claim, and
    // any other `/v1/` read answer with an interest. A path outside it is a route this stand-in
    // does not serve, and it is refused. A registration is answered a consumer on the session's
    // own relay subject, the one path a message reaches a session by (INFRA-771); an answer
    // without one leaves the pane deaf and its claim boot fails.
    if (!url.pathname.startsWith("/v1/")) {
      return Response.json({ error: `no stand-in route ${url.pathname}` }, { status: 404 });
    }
    return Response.json({
      session_id: typeof body.session_id === "string" ? body.session_id : "",
      machine_id: "bgsub-machine",
      dir: workspace,
      topics: [],
      ...deliveryFor(url.pathname, body, "ses_bgsub"),
    });
  });
  // A request still held when the case ends is answered, so the stand-in stops at once.
  cleanup.push(async () => {
    for (const request of held) request.reply([{ type: "text", text: "Case over." }]);
  });
  // No `--config` overlay and no `async` or `bash` line: the profile only maps the model roles,
  // `deep` among them, which agents/deep-worker.md asks for as `@deep` and which no role pane's
  // own profile would otherwise carry.
  await writeStandinProfile(home, base, ["  deep: standin/standin-model"]);

  const frames: object[] = [];
  const agentEnds: Moment[] = [];
  const closed: { error?: unknown } = {};
  const timerRecordFile = path.join(home, "timer-record.jsonl");
  // The tests' record of the plugins' own timers, as a preload of the pane's process (the pinned
  // binary is a compiled Bun executable, which reads `BUN_OPTIONS`), so it is installed before the
  // host or any extension loads `node:timers/promises`, which keeps the `setTimeout` it finds when
  // it first loads: loaded as an extension, the record came after the host had loaded it, and a
  // plugin's timer armed through it never reached the record. A module of no effect but the
  // record, which only this case hands the pane.
  const timerRecordPreload = bunOptionsPath(
    Bun.resolveSync("@legion/test-fixtures/timer-record-preload", import.meta.dir)
  );
  const rpc = spawnRpc(
    binary,
    {
      extensions: [
        path.resolve(import.meta.dir, "../../pi-envoy/extensions/envoy.ts"),
        // The package root, not its extension file: Oh My Pi discovers an extension package's
        // `agents/` from its root, and `deep-worker` lives there.
        path.resolve(import.meta.dir, ".."),
      ],
      home,
      workspace,
      sessions,
      env: {
        ENVOY_URL: base,
        ENVOY_NATS_URL: nats,
        LEGION_DAEMON_URL: base,
        LEGION_ROLE: ROLE,
        LEGION_TREE: TREE,
        LEGION_ISSUE: ISSUE,
        LEGION_GENERATION: "1",
        LEGION_PROJECT: "bgsub",
        LEGION_BOOT_TOKEN: BOOT_TOKEN,
        LEGION_STATE_DIR: path.join(workspace, ".state"),
        LEGION_WORKSPACE: workspace,
        [TIMER_RECORD_FILE]: timerRecordFile,
        [TIMER_RECORD_ROOTS]: PANE_ROOTS.join(":"),
        BUN_OPTIONS: `--preload ${timerRecordPreload}`,
      },
      onFrame: (frame) => {
        frames.push(frame);
        // The first `agent_end` is recorded whatever its `isTerminal` says, and it says false:
        // the run that ends with an agent-owned job still pending is not the session's last, so a
        // wait on the terminal flag (the harness's `runLegionPane`) would never fire here. That
        // frame is the moment the `task` call's turn ended, which is what the case times.
        if ("type" in frame && frame.type === "agent_end") agentEnds.push(moment());
      },
    },
    cleanup
  );
  rpc.closed.catch((error: unknown) => {
    closed.error = error;
  });
  rpc.send({ type: "prompt", message: ASSIGNMENT });

  /** Waits through the shared wait until `probe` returns a value; omp's exit ends it at once. */
  const waitFor = async <T>(what: string, probe: () => T | undefined): Promise<T> => {
    const answered = await until(what, () => {
      if (closed.error !== undefined) throw closed.error;
      const value = probe();
      return value === undefined ? undefined : { value };
    });
    return answered.value;
  };

  const sessionId = await waitFor("the pane's registration with the Envoy listener", () => {
    const subscribe = requests.find((request) => request.path === "/v1/interests/subscribe");
    const id = subscribe?.body.session_id;
    return typeof id === "string" && id !== "" ? id : undefined;
  });
  const relay = await natsRelay(nats, closed);
  // The stand-in stream's sequence: one case is one stream, so its frames are ordered by this.
  let seq = 1;

  const taken = new Set<Held>();
  const timerRecord = async (): Promise<readonly TimerStep[]> => {
    // A record that is missing or cannot be read fails the row, never reads as empty: an empty
    // record sums to 0 ms and would pass the bound below whatever the plugins did.
    let text: string;
    try {
      text = await readFile(timerRecordFile, "utf8");
    } catch (error) {
      throw new Error(
        `the pane's timer record ${timerRecordFile} could not be read: ${String(error)}`
      );
    }
    // Only the pane's own steps, and the case's marks: a child of the pane that writes into the
    // same file (the record hands its variables to none, but a child given them anyway would)
    // writes under its own process id, and is no witness of the pane's timers or of its writer.
    return stepsOf(
      completeLines(text).map((line) => JSON.parse(line) as unknown),
      rpc.pid
    ) as TimerStep[];
  };
  return {
    held,
    sessionId,
    firstAgentEnd: () => agentEnds[0],
    async next(what, match) {
      const request = await waitFor(what, () =>
        held.find((candidate) => !taken.has(candidate) && match(candidate.request))
      );
      taken.add(request);
      return request;
    },
    publish: (payload) => relay(sessionId, payload, seq++),
    until: waitFor,
    timerRecord,
    markRecord: (mark) => markRecord(timerRecordFile, mark),
    async recordThrough(mark) {
      const { steps, stamp } = await until(
        `the pane's timer record to be written after the mark ${JSON.stringify(mark)} (a ` +
          "record whose writer stopped, or a read that returns an old copy, never is)",
        async () => {
          if (closed.error !== undefined) throw closed.error;
          const read = await timerRecord();
          const after = stampAfter(read, markIndex(read, mark));
          return markIndex(read, mark) >= 0 && after !== undefined
            ? { steps: read, stamp: after }
            : undefined;
        }
      );
      const unseen = TIMER_APIS.filter((api) => !stamp.canary.includes(api));
      if (unseen.length > 0) {
        throw new Error(
          "the pane's timer record holds no canary, so its timer wrapping is not installed: " +
            `the stamp after ${JSON.stringify(mark)} saw no canary through ${unseen.join(", ")}`
        );
      }
      return steps;
    },
  };
}

/** This file as a timing driver names its rows, from the repository's root. The case hands
 * `observeAction` its own title, the full name the driver selects it by, and asserts on what the
 * action returned once the action's time is recorded. */
const THIS_FILE = "packages/pi-legion/extensions/legion-background-subagent-omp.test.ts";

/** A Messages request the stand-in held, as the case reads it: the request and when the stand-in
 * took it. */
type Arrival = Pick<Held, "request" | "arrived">;

/** What the case's pane showed, each part read where the case reads it: what the case asserts on,
 * and all it asserts on. */
interface BackgroundWorker {
  /** The subagent's own first Messages request, held until after the message's turn. */
  readonly subagent: Arrival;
  /** The model request of the role's turn that the `task` call's tool result started. */
  readonly started: Request;
  /** When the host printed its first `agent_end`, which ended that turn. */
  readonly ended: Moment;
  /** How many steps the pane's timer record held before the frame was sent. */
  readonly beforePublish: number;
  /** The stamp of the relay frame the session answered. */
  readonly published: Moment;
  /** The role's turn that carried the message. */
  readonly read: Arrival;
  /** Where the record read through the second mark holds the mark of the frame being sent, or -1
   * where it holds none. */
  readonly sentAt: number;
  /** Every Messages request the stand-in held once that record was read, before the case answered
   * the message's turn. */
  readonly held: readonly Arrival[];
  /**
   * The timers the plugins' own code armed after the frame was sent and ran before the turn that
   * read it was seen (`timersBetween`), read from that same record, or the error the read threw:
   * it refuses a timer whose arming named no file, and the case names that refusal where it sums
   * the timers, after what it asserts before them.
   */
  readonly waits: { readonly value: readonly TimerOnTheWay[] } | { readonly error: unknown };
  /** When the stand-in let the subagent's request go. */
  readonly released: Moment;
  /** The role's turn that the finished job woke. */
  readonly woken: Arrival;
}

/**
 * The whole action of the case: starts the role pane, answers the assignment's turn with the
 * `task` call that dispatches the worker, takes the subagent's first request and holds it, answers
 * the role's turn the call's result started and waits for that turn to end, reads how many steps
 * the pane's timer record holds, publishes the message between two marks of the record, takes the
 * role's turn that carried it, reads the record through the second mark with the window's timers
 * and the requests held so far, answers that turn, lets the subagent's request go, and takes and
 * answers the role's turn the finished job woke. It asserts nothing.
 */
async function observeBackgroundWorker(run: OmpNatsRun): Promise<BackgroundWorker> {
  const pane = await startRolePane(run);

  // The assignment's turn dispatches the worker. `solutionSpace` rides the child's first prompt
  // into the thinking classifier; the batch shape's `context` is required shared background.
  const dispatch = await pane.next("the role's first turn", isRoleTurn);
  dispatch.reply([
    call("task", {
      context: `The scratch check of ${ISSUE}.`,
      tasks: [
        {
          name: "DeepWorker",
          agent: "deep-worker",
          task: "Run the scratch check in the workspace and report what it printed.",
          solutionSpace: "one check: the command is given",
        },
      ],
    }),
  ]);

  // The subagent's own first Messages request, held from here until after the message's turn:
  // nothing in this case is gated on a sleep, and while it is held the subagent cannot end.
  const subagent = await pane.next("the subagent's own model request", isSubagentRequest);

  // The `task` call came back at once: its tool result started a second turn, which ends — the
  // host's first `agent_end` — while the subagent's request is still held.
  const started = await pane.next("the role's turn after the task call", isRoleTurn);
  started.reply([{ type: "text", text: "The worker is running; I will be woken by its result." }]);
  const ended = await pane.until("the role's turn to end", () => pane.firstAgentEnd());

  // The pane's timer record holds steps before the frame was sent.
  const beforePublish = (await pane.timerRecord()).length;
  // The window runs between two marks the case writes into the record itself, and is read from
  // the one read that shows the record still written after the second: no earlier read, which
  // could be an old copy, supplies it.
  const sentMark = `the frame is sent (${randomUUID()})`;
  pane.markRecord(sentMark);
  const published = await pane.publish(
    forwardedRoleEnvelope(MESSAGE_SUMMARY, `bgsub-${randomUUID()}`)
  );
  const read = await pane.next("the role's turn carrying the message", (request) =>
    isRoleTurn(request) ? conversation(request).includes(MESSAGE_SUMMARY) : false
  );
  const turnMark = `the turn that read it is seen (${randomUUID()})`;
  pane.markRecord(turnMark);
  const record = await pane.recordThrough(turnMark);
  const sentAt = markIndex(record, sentMark);
  const held = [...pane.held];
  let waits: BackgroundWorker["waits"];
  try {
    waits = { value: timersBetween(record, sentAt, markIndex(record, turnMark)) };
  } catch (error) {
    waits = { error };
  }
  read.reply([{ type: "text", text: "Noted; the retry bound is three." }]);

  const released = subagent.reply([{ type: "text", text: SUBAGENT_REPORT }]);

  // The finished job wakes the role into a turn nothing prompted, carrying the worker's report.
  const woken = await pane.next("the role's turn woken by the finished job", (request) =>
    isRoleTurn(request) ? conversation(request).includes(SUBAGENT_REPORT) : false
  );
  woken.reply([{ type: "text", text: "The worker is done." }]);
  return {
    subagent,
    started: started.request,
    ended,
    beforePublish,
    published,
    read,
    sentAt,
    held,
    waits,
    released,
    woken,
  };
}

test.skipIf(skip)(
  "a role's deep-worker runs in the background: the task call returns before it ends, a message sent meanwhile is read, and the job's result wakes the role",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const run = setup();
    const {
      subagent,
      started,
      ended,
      beforePublish,
      published,
      read,
      sentAt,
      held,
      waits: waited,
      released,
      woken,
    } = await observeAction(
      {
        file: THIS_FILE,
        name: "a role's deep-worker runs in the background: the task call returns before it ends, a message sent meanwhile is read, and the job's result wakes the role",
      },
      () => observeBackgroundWorker(run)
    );

    // The `task` call came back at once: the role's turn its tool result started carries it.
    expect(conversation(started)).toContain("Spawned");

    // Ordering, by the session's own facts rather than by a clock the case set: the subagent had
    // started before the role's turn ended, and the role's turn ended before the stand-in let the
    // subagent's request go. Each is asserted on the moments' order, not on their clock stamps,
    // which are a millisecond apart at best and tie whenever the host does this work fast.
    expect(subagent.arrived.order).toBeLessThan(ended.order);

    // The preload's writer stamps the record every `TIMER_RECORD_ALIVE_MS`, and the pane arms its
    // Envoy heartbeat as its session starts (`context.setInterval` in
    // packages/pi-envoy/extensions/envoy.ts), so by then the record held steps. One that holds none
    // is a record the pane's preload never wrote, which could show no plugin's timer either.
    expect(
      beforePublish,
      "the pane's timer record holds none of its timers before the frame was sent"
    ).toBeGreaterThan(0);
    expect(sentAt, "the pane's timer record holds no mark of the frame being sent").toBeGreaterThan(
      -1
    );
    // The message is in the role's context at its next model turn: no turn of the role came
    // between the frame's arrival and the turn that read it.
    expect(published.order).toBeLessThan(read.arrived.order);
    expect(
      held.filter(
        ({ request, arrived }) =>
          isRoleTurn(request) &&
          arrived.order > published.order &&
          arrived.order < read.arrived.order
      )
    ).toEqual([]);
    // And within the 30 s, by what the plugins chose rather than a clock (R4): each timer their
    // own code armed after the frame was sent and ran before the turn that read it was seen here,
    // with the delay it chose - a card put off, a wake held, a retry spaced, a deadline - stays
    // under the bound together. A plugin that holds the card for a timer of its own shows here
    // with that timer's delay, however the pane's load stretched the time either side of it: one
    // it armed through the host (`activeSessionContext.setTimeout`, whose frames are the host's
    // compiled bundle) included, and the read refuses a timer whose arming named no file at all.
    if ("error" in waited) throw waited.error;
    const waits = waited.value;
    expect(
      waits.reduce((sum, wait) => sum + wait.delayMs, 0),
      `the plugins' own timers between the frame and the turn that read it: ${JSON.stringify(waits)}`
    ).toBeLessThan(MESSAGE_BOUND_MS);

    expect(ended.order).toBeLessThan(released.order);
    // The message's own turn ran while the subagent's request was still held: the role read it
    // while the worker was running, not once the worker had ended.
    expect(read.arrived.order).toBeLessThan(released.order);

    // The finished job woke the role into a turn nothing prompted, carrying the worker's report.
    expect(newestMessage(woken.request.body)).toMatch(/[Bb]ackground job/);
    expect(woken.arrived.order).toBeGreaterThan(released.order);

    console.error(
      `the subagent started ${ended.at - subagent.arrived.at} ms before the role's turn ended; ` +
        `the role's turn ended ${released.at - ended.at} ms before the subagent's request was released; ` +
        `the message was read ${read.arrived.at - published.at} ms after it was published; ` +
        `the job woke the role ${woken.arrived.at - released.at} ms after the release`
    );
  },
  COLD_PANE_GUARD_MS
);
