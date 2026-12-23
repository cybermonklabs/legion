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

const { skip, setup } = ompNatsGuard();

const ROLE = "implementer";
const TREE = "BGSUB-1";
const ISSUE = "BGSUB-2";

const REGISTRATION_SECRET = fixtureSecret("reg");
const BOOT_TOKEN = fixtureSecret("boot");

const ASSIGNMENT = `Implement ${ISSUE}. BGSUB-ROLE-ASSIGNMENT.`;

const MESSAGE_BOUND_MS = 30_000;

const PANE_ROOTS = [
  path.resolve(import.meta.dir, "../../pi-envoy/extensions"),
  path.resolve(import.meta.dir, "../../pi-envoy/src"),
  path.resolve(import.meta.dir, "../../envoy-client/src"),
  path.resolve(import.meta.dir, "../../pi-shared/src"),
  import.meta.dir,
  path.resolve(import.meta.dir, "../src"),
];

const SUBAGENT_REPORT = "BGSUB-SUBAGENT-REPORT: the scratch check passed.";

const MESSAGE_SUMMARY = "BGSUB-MESSAGE: answer the reviewer's question about the retry bound.";

const COLD_PANE_GUARD_MS = 300_000;
const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

function conversation(request: Request): string {
  return JSON.stringify(request.body.messages ?? null);
}

const isSubagentRequest = isRequestOf(
  path.resolve(import.meta.dir, "..", "agents", "deep-worker.md")
);

function isRoleTurn(request: Request): boolean {
  if (isSubagentRequest(request) || isSelfCheck(request)) return false;
  return conversation(request).includes("BGSUB-ROLE-ASSIGNMENT");
}

interface Moment {
  readonly at: number;
  readonly order: number;
}

let moments = 0;

function moment(): Moment {
  moments += 1;
  return { at: Date.now(), order: moments };
}

interface Held {
  readonly request: Request;
  readonly arrived: Moment;
  reply(blocks: readonly Block[]): Moment;
}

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

async function natsRelay(
  url: string,
  stopped: { readonly error?: unknown }
): Promise<(sessionID: string, payload: string, seq: number) => Promise<Moment>> {
  const address = new URL(url);
  const inbox = `_INBOX.bgsub.${randomUUID()}`;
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
          if (line.startsWith("MSG ") || line.startsWith("HMSG ")) {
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
  socket.write(
    'CONNECT {"verbose":false,"pedantic":false,"protocol":1,"headers":true,"no_responders":true}\r\n'
  );
  socket.write(`SUB ${inbox}.* 1\r\n`);

  interface FrameHeaders {
    set(name: string, value: string): void;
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
  const connectionStamping = (stamp: (at: Moment) => void) => ({
    request(
      subject: string,
      payload: Uint8Array,
      options: { readonly timeout: number; readonly headers?: FrameHeaders }
    ): Promise<{ readonly data: Uint8Array }> {
      requests += 1;
      const reply = `${inbox}.${requests}`;
      const headers = (options.headers ?? newHeaders()).block();
      const headerBytes = Buffer.byteLength(headers);
      const total = headerBytes + payload.byteLength;
      const answered = Promise.withResolvers<{ readonly data: Uint8Array }>();
      const timer = setTimeout(() => {
        waiting.delete(reply);
        answered.reject(new Error(`no answer on ${reply} within ${options.timeout} ms`));
      }, options.timeout);
      waiting.set(reply, ({ word, noResponders }) => {
        clearTimeout(timer);
        if (noResponders) {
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
  await deleteRelayCapturingStreams(connectionStamping(() => {}));
  return async (sessionID, payload, seq) => {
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

interface RolePane {
  readonly held: readonly Held[];
  readonly sessionId: string;
  firstAgentEnd(): Moment | undefined;
  next(what: string, match: (request: Request) => boolean): Promise<Held>;
  publish(payload: string): Promise<Moment>;
  until<T>(what: string, probe: () => T | undefined): Promise<T>;
  timerRecord(): Promise<readonly TimerStep[]>;
  markRecord(mark: string): void;
  recordThrough(mark: string): Promise<readonly TimerStep[]>;
}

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
  cleanup.push(async () => {
    for (const request of held) request.reply([{ type: "text", text: "Case over." }]);
  });
  await writeStandinProfile(home, base, ["  deep: standin/standin-model"]);

  const frames: object[] = [];
  const agentEnds: Moment[] = [];
  const closed: { error?: unknown } = {};
  const timerRecordFile = path.join(home, "timer-record.jsonl");
  const timerRecordPreload = bunOptionsPath(
    Bun.resolveSync("@legion/test-fixtures/timer-record-preload", import.meta.dir)
  );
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
        if ("type" in frame && frame.type === "agent_end") agentEnds.push(moment());
      },
    },
    cleanup
  );
  rpc.closed.catch((error: unknown) => {
    closed.error = error;
  });
  rpc.send({ type: "prompt", message: ASSIGNMENT });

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
  let seq = 1;

  const taken = new Set<Held>();
  const timerRecord = async (): Promise<readonly TimerStep[]> => {
    let text: string;
    try {
      text = await readFile(timerRecordFile, "utf8");
    } catch (error) {
      throw new Error(
        `the pane's timer record ${timerRecordFile} could not be read: ${String(error)}`
      );
    }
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

const THIS_FILE = "packages/pi-legion/extensions/legion-background-subagent-omp.test.ts";

type Arrival = Pick<Held, "request" | "arrived">;

interface BackgroundWorker {
  readonly subagent: Arrival;
  readonly started: Request;
  readonly ended: Moment;
  readonly beforePublish: number;
  readonly published: Moment;
  readonly read: Arrival;
  readonly sentAt: number;
  readonly held: readonly Arrival[];
  readonly waits: { readonly value: readonly TimerOnTheWay[] } | { readonly error: unknown };
  readonly released: Moment;
  readonly woken: Arrival;
}

async function observeBackgroundWorker(run: OmpNatsRun): Promise<BackgroundWorker> {
  const pane = await startRolePane(run);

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

  const subagent = await pane.next("the subagent's own model request", isSubagentRequest);

  const started = await pane.next("the role's turn after the task call", isRoleTurn);
  started.reply([{ type: "text", text: "The worker is running; I will be woken by its result." }]);
  const ended = await pane.until("the role's turn to end", () => pane.firstAgentEnd());

  const beforePublish = (await pane.timerRecord()).length;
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

    expect(conversation(started)).toContain("Spawned");

    expect(subagent.arrived.order).toBeLessThan(ended.order);

    expect(
      beforePublish,
      "the pane's timer record holds none of its timers before the frame was sent"
    ).toBeGreaterThan(0);
    expect(sentAt, "the pane's timer record holds no mark of the frame being sent").toBeGreaterThan(
      -1
    );
    expect(published.order).toBeLessThan(read.arrived.order);
    expect(
      held.filter(
        ({ request, arrived }) =>
          isRoleTurn(request) &&
          arrived.order > published.order &&
          arrived.order < read.arrived.order
      )
    ).toEqual([]);
    if ("error" in waited) throw waited.error;
    const waits = waited.value;
    expect(
      waits.reduce((sum, wait) => sum + wait.delayMs, 0),
      `the plugins' own timers between the frame and the turn that read it: ${JSON.stringify(waits)}`
    ).toBeLessThan(MESSAGE_BOUND_MS);

    expect(ended.order).toBeLessThan(released.order);
    expect(read.arrived.order).toBeLessThan(released.order);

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
