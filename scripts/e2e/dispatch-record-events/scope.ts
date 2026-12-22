/**
 * `bun scope.ts --nats <url> --listener <bin> --project <KEY>[,<KEY>...] --topic <pattern>
 *  [--topic <pattern>...] --out <jsonl> [--seconds <n>] [--control-project <KEY>[,<KEY>...]]
 *  [--publish <subject>...] [--ready <file>] [--fixturebuckets <bin>]`
 *
 * Which Dispatch frames a session scoped to some projects receives at the edge: a real
 * `cmd/listener` in edge mode (ENVOY_EDGE_PROJECTS) between the NATS server at --nats and agent
 * sessions that reach it as an outside agent does: over HTTP, with a DPoP-bound broker token, and
 * through the relay socket (`GET /v1/sessions/<session>/relay`, subprotocol envoy-relay.v1). It
 * prints every frame each session receives, as JSON lines, to --out and to stdout.
 *
 * What it starts, all of it stopped before it exits:
 *   - a stand-in for the secrets broker on 127.0.0.1: its introspection route
 *     (`POST /v1/oauth/introspect`) answers each session's token as a live `person` token of that
 *     session's projects, bound to the session's own key, and its repositories route answers every
 *     project with none, so the edge follows no GitHub topic;
 *   - fixturebuckets (beside --listener unless --fixturebuckets names it) on --nats, which creates
 *     the buckets a listener copies and no listener creates; the server must already hold the
 *     ENVOY_NOTIFICATIONS stream (natsd -envoy-stream provisions it);
 *   - the listener, as an edge listener serving every session's projects, with a HOME, a TMPDIR
 *     and a log of its own in a directory beside --out.
 *
 * The sessions: s1 holds --project's projects; with --control-project, s2 holds those. Each
 * registers its own agent subject and every --topic, as a session plugin does: a 403 that names
 * refused topics is written as a `registration` line, and the session registers again without
 * them. The edge takes a topic only when contracts.SubjectProject gives it one of the session's
 * projects, so a pattern whose project is a wildcard (notifications.dispatch.record.>) and a family
 * with no subject-project row are refused at this step, before any frame. Each session then opens
 * its relay socket, holds its relay subject there, and answers every frame `done`.
 *
 * Once every session is held, the `ready` line is written, and --ready's file when given; a caller
 * that drives Dispatch writes starts them then. Each session then sends itself one message through
 * the edge (`POST /v1/messages/send`), its probe: the same consumer, relay and socket carry it, so
 * a session that got its probe could have got any frame of its topics. Each --publish subject gets
 * one Dispatch-shaped envelope, published to JetStream: `issue.updated` on the issue family
 * (notifications.dispatch.issue.<PROJECT>.<KEY>.issue.updated, the shape of a captured outbox
 * envelope, packages/daemon/internal/intake/testdata/dispatch-readback/issue-updated.envelope.json)
 * or `step.recorded` on the record family
 * (notifications.dispatch.record.<PROJECT>.<KEY>.step.recorded, the event a step write records,
 * which no issue owns, so its seq is 0, and which is quiet). It collects for --seconds (20 by
 * default) after that.
 *
 * Lines (each has `kind` and `at`): `start`; `fixturebuckets`; `listener` (its URL and log);
 * `registration` (one per attempt: status, topics asked, topics refused with the reason, topics
 * kept); `ready`; `probe-sent`; `published` (subject, event id, stream sequence); `frame` (session,
 * the relay's Envoy-Subject, the envelope's topic, event id, the event's type, issue_key and
 * project, whether it is the session's probe or a frame seen before, and the whole envelope);
 * `socket-error`, and `socket-closed` for a close the harness did not make; `withheld`
 * (envoy_edge_github_withheld_total by reason, and the listener's log lines naming a withheld
 * frame); `end` (each session's frame count, probes left out, and the verdict); `error` when the
 * harness could not run.
 *
 * Exit status: 0 when every session got its probe and its socket stayed open, so a count of zero
 * is a frame that did not come; 3 when a session's probe never came or its socket closed, so its
 * counts are UNKNOWN (the `end` line says `unknown` and names why); 2 when the harness could not
 * run (bad arguments, a listener that did not start, a registration answered neither 2xx nor a
 * 403 naming refused topics, a socket that did not open or did not hold its subject, a probe the
 * edge did not take, or a socket that closed before the probes went).
 */
import { createHash, randomBytes } from "node:crypto";
import {
  appendFileSync,
  closeSync,
  mkdirSync,
  mkdtempSync,
  openSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { dirname, join, resolve } from "node:path";
import { jetstream } from "@nats-io/jetstream";
import type { NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import type { Server, Subprocess } from "bun";
import { type DpopKey, newDpopKey } from "../../../packages/cipher-client/src/dpop.ts";

/** contracts.ProjectKeyPattern: a project key Dispatch, the broker and the edge all accept. */
const projectKey = /^[A-Z][A-Z0-9]{1,9}$/;
/** bus.DeliverSubjectPrefix: a session's relay subject is this and its id. */
const deliverPrefix = "notifications.envoy.deliver.";
/** A subject no socket carries: its refusal comes only after every frame sent before it is handled. */
const neverCarried = "agentstream.scope.frames";
const relaySubprotocol = "envoy-relay.v1";
/** oauthwire.ExchangeClientID: the client every session token is issued to. */
const exchangeClientId = "dispatch-token-exchange";
const callMs = 15_000;

// Bun's WebSocket takes request headers and a subprotocol; the DOM type does not.
const BunWebSocket = WebSocket as unknown as new (
  url: string,
  options: { readonly headers: Record<string, string>; readonly protocols: string }
) => WebSocket;

class HarnessError extends Error {}

interface Options {
  readonly nats: string;
  readonly listener: string;
  readonly fixturebuckets: string;
  readonly projects: readonly string[];
  readonly control: readonly string[] | undefined;
  readonly topics: readonly string[];
  readonly out: string;
  readonly seconds: number;
  readonly publish: readonly string[];
  readonly ready: string | undefined;
}

function usage(why: string): never {
  throw new HarnessError(
    `${why}\nusage: bun scope.ts --nats <url> --listener <bin> --project <KEY>[,<KEY>...] --topic <pattern> [--topic <pattern>...] --out <jsonl> [--seconds <n>] [--control-project <KEY>[,<KEY>...]] [--publish <subject>...] [--ready <file>] [--fixturebuckets <bin>]`
  );
}

function projectList(flag: string, value: string): string[] {
  const keys = [...new Set(value.split(/[\s,]+/).filter((key) => key !== ""))].sort();
  if (keys.length === 0) usage(`${flag} names no project`);
  for (const key of keys) {
    if (!projectKey.test(key)) {
      usage(
        `${flag}: ${key} is no project key (${projectKey.source}, contracts.ProjectKeyPattern)`
      );
    }
  }
  return keys;
}

function parse(argv: readonly string[]): Options {
  const single = new Map<string, string>();
  const topics: string[] = [];
  const publish: string[] = [];
  for (let i = 0; i < argv.length; i += 2) {
    const flag = argv[i] ?? "";
    const value = argv[i + 1];
    if (value === undefined) usage(`${flag} has no value`);
    if (flag === "--topic") topics.push(value);
    else if (flag === "--publish") publish.push(value);
    else if (
      [
        "--nats",
        "--listener",
        "--fixturebuckets",
        "--project",
        "--control-project",
        "--out",
        "--seconds",
        "--ready",
      ].includes(flag)
    ) {
      if (single.has(flag)) usage(`${flag} is given twice`);
      single.set(flag, value);
    } else usage(`unknown argument ${flag}`);
  }
  const required = (flag: string): string => single.get(flag) ?? usage(`${flag} is required`);
  if (topics.length === 0) usage("--topic is required");
  const seconds = Number(single.get("--seconds") ?? "20");
  if (!Number.isFinite(seconds) || seconds < 0) usage("--seconds is no number of seconds");
  const listener = resolve(required("--listener"));
  const control = single.get("--control-project");
  for (const subject of publish) envelopeFor(subject, 0);
  return {
    nats: required("--nats"),
    listener,
    fixturebuckets: resolve(
      single.get("--fixturebuckets") ?? join(dirname(listener), "fixturebuckets")
    ),
    projects: projectList("--project", required("--project")),
    control: control === undefined ? undefined : projectList("--control-project", control),
    topics,
    out: resolve(required("--out")),
    seconds,
    publish,
    ready: single.get("--ready"),
  };
}

let outFile = "";

function emit(kind: string, fields: Record<string, unknown>): void {
  const line = JSON.stringify({ kind, at: new Date().toISOString(), ...fields });
  if (outFile !== "") appendFileSync(outFile, `${line}\n`);
  process.stdout.write(`${line}\n`);
}

const hex = (bytes: number): string => randomBytes(bytes).toString("hex");

/** The RFC 7638 thumbprint of an EC public key: what the broker binds a token to (`jkt`). */
function thumbprint(key: DpopKey): string {
  const { crv, kty, x, y } = key.publicJwk;
  return createHash("sha256").update(JSON.stringify({ crv, kty, x, y })).digest("base64url");
}

// --- Dispatch-shaped envelopes ------------------------------------------------------------------

function issueEvent(id: number, project: string, key: string, at: string): Record<string, unknown> {
  const actor = { kind: "user", id: "smoke", proven: true };
  return {
    id,
    issue_key: key,
    artifact_id: null,
    project,
    seq: 2,
    type: "issue.updated",
    actor,
    notify: true,
    created_at: at,
    payload: {
      advances: [],
      advances_revision: 0,
      ancestors: [],
      assignee: "smoke",
      blocked_by: [],
      changed: ["status"],
      claim: null,
      closed_at: null,
      components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
      created_at: at,
      created_by: { id: "smoke", kind: "user", proven: true },
      decisions_artifact_id: "",
      external_links: [],
      key,
      labels: [],
      last_seq: 2,
      number: Number(key.slice(project.length + 1)),
      parent: null,
      plan_artifact_id: "",
      primary_artifact_id: "5baf1fe9-eab1-4423-8466-cd3843e1a4f2",
      priority: null,
      priority_from: null,
      project,
      rank: "U",
      repo: null,
      resolved_priority: null,
      resolved_repo: "acme/widgets",
      route: null,
      status: "todo",
      thread_logins: [],
      title: "Lifecycle of one issue",
      updated_at: at,
      verification_artifact_id: "",
    },
    quiet: false,
  };
}

function stepRecordedEvent(
  id: number,
  project: string,
  key: string,
  at: string
): Record<string, unknown> {
  const role = `legion-${project.toLowerCase()}-${key.toLowerCase()}-implementer`;
  return {
    id,
    issue_key: key,
    artifact_id: null,
    project,
    seq: 0,
    type: "step.recorded",
    actor: { kind: "session", id: `legion-daemon:${project}` },
    notify: false,
    created_at: at,
    payload: {
      id: "7a1c0d2e-3b4f-4a5b-8c6d-7e8f9a0b1c2d",
      kind: "step",
      role: "implementer",
      step: 2,
      task: "default",
      type: "implementation",
      agent: role,
      issue: key,
      model: "",
      rating: null,
      report: null,
      result: "",
      answers: null,
      attempt: 1,
      changed: [
        "issue",
        "generation",
        "task",
        "kind",
        "step",
        "role",
        "type",
        "agent",
        "started_at",
      ],
      profile: null,
      session: "",
      variant: null,
      ended_at: null,
      fix_check: null,
      set_model: "",
      end_commit: null,
      experiment: null,
      generation: 1,
      started_at: at,
      returned_to: null,
      start_commit: null,
      rating_reason: null,
    },
    quiet: true,
  };
}

/** The envelope Dispatch's outbox would publish on subject, as event id. */
function envelopeFor(subject: string, id: number): Record<string, unknown> {
  const tokens = subject.split(".");
  const [notifications, dispatch, family, project = "", key = "", ...typeTokens] = tokens;
  const type = typeTokens.join(".");
  const shapes: Record<string, string> = { issue: "issue.updated", record: "step.recorded" };
  if (
    notifications !== "notifications" ||
    dispatch !== "dispatch" ||
    family === undefined ||
    shapes[family] !== type ||
    !projectKey.test(project) ||
    !key.startsWith(`${project}-`) ||
    !/^[0-9]+$/.test(key.slice(project.length + 1))
  ) {
    usage(
      `--publish ${subject}: give notifications.dispatch.issue.<PROJECT>.<KEY>.issue.updated or notifications.dispatch.record.<PROJECT>.<KEY>.step.recorded, KEY an issue of PROJECT`
    );
  }
  const at = new Date().toISOString();
  const event =
    family === "issue" ? issueEvent(id, project, key, at) : stepRecordedEvent(id, project, key, at);
  const eventId = `dispatch-${id}`;
  return {
    event_id: eventId,
    source: "dispatch",
    source_event_id: String(id),
    topic: subject,
    dedupe_key: eventId,
    issued_at: Date.now(),
    payload_summary: `${key} ${type.replace(".", " ")}`,
    payload: JSON.stringify(event),
    trace_id: eventId,
  };
}

// --- The broker stand-in -------------------------------------------------------------------------

interface Introspection {
  readonly active: true;
  readonly session: string;
  readonly person: string;
  readonly project_scope: "person";
  readonly projects: readonly string[];
  readonly client_id: string;
  readonly jkt: string;
  readonly exp: number;
}

function startBroker(answers: ReadonlyMap<string, Introspection>): Server<undefined> {
  return Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      if (request.method === "POST" && url.pathname === "/v1/oauth/introspect") {
        const token = new URLSearchParams(await request.text()).get("token") ?? "";
        return Response.json(answers.get(token) ?? { active: false });
      }
      if (request.method === "GET" && url.pathname === "/v1/project-repositories") {
        return Response.json({ project: url.searchParams.get("project") ?? "", repositories: [] });
      }
      return new Response("not a route of this stand-in", { status: 404 });
    },
  });
}

// --- The listener --------------------------------------------------------------------------------

function freePort(): number {
  const probe = Bun.listen({ hostname: "127.0.0.1", port: 0, socket: { data() {} } });
  const port = probe.port;
  probe.stop(true);
  return port;
}

function lastLines(path: string, count: number): string {
  try {
    return readFileSync(path, "utf8").trimEnd().split("\n").slice(-count).join("\n");
  } catch {
    return "(no log)";
  }
}

async function waitHealthy(origin: string, proc: Subprocess, log: string): Promise<void> {
  const until = Date.now() + 120_000;
  let answer = "no answer";
  while (Date.now() < until) {
    if (proc.exitCode !== null) {
      throw new HarnessError(
        `the listener exited ${proc.exitCode} during its start:\n${lastLines(log, 20)}`
      );
    }
    try {
      const response = await fetch(`${origin}/healthz`, { signal: AbortSignal.timeout(2_000) });
      const body = (await response.json()) as { status?: string; error?: string };
      if (body.status === "healthy") return;
      answer = `${response.status} ${body.status ?? ""} ${body.error ?? ""}`;
    } catch (error) {
      answer = error instanceof Error ? error.message : String(error);
    }
    await Bun.sleep(250);
  }
  throw new HarnessError(
    `the listener did not answer /healthz healthy in 120 s (last: ${answer}):\n${lastLines(log, 20)}`
  );
}

// --- Sessions ------------------------------------------------------------------------------------

interface Session {
  readonly name: string;
  readonly id: string;
  readonly projects: readonly string[];
  readonly key: DpopKey;
  readonly token: string;
  readonly probe: string;
  socket?: WebSocket;
  closed?: { code: number; reason: string };
  /** Set once the harness closes the socket itself, whose close is then no event of the run. */
  closing?: boolean;
  probed: boolean;
  frames: number;
  readonly seen: Set<string>;
}

async function call(
  origin: string,
  session: Session,
  method: string,
  path: string,
  body?: unknown
) {
  const url = `${origin}${path}`;
  const headers: Record<string, string> = {
    Authorization: `DPoP ${session.token}`,
    DPoP: await session.key.proof({ method, url, accessToken: session.token }),
  };
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const response = await fetch(url, {
    method,
    headers,
    body: body === undefined ? undefined : JSON.stringify(body),
    signal: AbortSignal.timeout(callMs),
  });
  const text = await response.text();
  let parsed: unknown = text;
  try {
    parsed = JSON.parse(text);
  } catch {
    // A body that is no JSON is kept as its text.
  }
  return { status: response.status, body: parsed };
}

const field = (value: unknown, name: string): unknown =>
  typeof value === "object" && value !== null ? Reflect.get(value, name) : undefined;

/** Registers session with its agent subject and topics, dropping each topic a 403 refuses and
 *  registering again with the rest, as a session plugin does. */
async function register(origin: string, session: Session, topics: readonly string[], dir: string) {
  let asked = [`notifications.agent.${session.id}`, ...topics];
  const delivery = { consumer: true, epoch: hex(8) };
  for (let attempt = 1; attempt <= topics.length + 1; attempt++) {
    const answer = await call(origin, session, "POST", "/v1/interests/subscribe", {
      session_id: session.id,
      dir,
      title: `scope.ts ${session.name}`,
      topics: asked,
      delivery,
    });
    const refused = field(answer.body, "refused");
    const line = {
      session: session.name,
      session_id: session.id,
      projects: session.projects,
      attempt,
      status: answer.status,
      asked,
    };
    if (answer.status >= 200 && answer.status < 300) {
      const mode = field(field(answer.body, "delivery"), "mode") ?? field(answer.body, "mode");
      const text = JSON.stringify(answer.body);
      if (
        !text.includes(`"mode":"consumer"`) ||
        !text.includes(`"subject":"${deliverPrefix}${session.id}"`)
      ) {
        throw new HarnessError(
          `${session.name}'s registration was not answered consumer delivery on its relay subject (mode ${String(mode)}): ${text}`
        );
      }
      emit("registration", {
        ...line,
        kept: asked,
        warnings: field(answer.body, "warnings") ?? null,
      });
      return;
    }
    if (answer.status === 403 && Array.isArray(refused) && refused.length > 0) {
      emit("registration", {
        ...line,
        refused,
        reason: field(answer.body, "reason") ?? null,
        error: field(answer.body, "error") ?? null,
      });
      asked = asked.filter((topic) => !refused.includes(topic));
      continue;
    }
    emit("registration", { ...line, answer: answer.body });
    throw new HarnessError(
      `${session.name}'s registration answered ${answer.status}: ${JSON.stringify(answer.body)}`
    );
  }
  throw new HarnessError(`${session.name}'s registration was refused on every attempt`);
}

interface RelayFrame {
  readonly op?: string;
  readonly sid?: number;
  readonly subject?: string;
  readonly reply?: string;
  readonly headers?: Record<string, readonly string[]>;
  readonly data?: string;
  readonly code?: string;
}

function decodeEnvelope(data: string | undefined): Record<string, unknown> | undefined {
  try {
    const value: unknown = JSON.parse(Buffer.from(data ?? "", "base64").toString("utf8"));
    return typeof value === "object" && value !== null
      ? (value as Record<string, unknown>)
      : undefined;
  } catch {
    return undefined;
  }
}

/** The Dispatch event an envelope's payload carries: the payload itself, or a targeted frame's
 *  `event`. */
function eventOf(
  envelope: Record<string, unknown> | undefined
): Record<string, unknown> | undefined {
  const payload = envelope?.payload;
  if (typeof payload !== "string") return undefined;
  try {
    const value: unknown = JSON.parse(payload);
    const inner = field(value, "event");
    const event = typeof inner === "object" && inner !== null ? inner : value;
    return typeof event === "object" && event !== null
      ? (event as Record<string, unknown>)
      : undefined;
  } catch {
    return undefined;
  }
}

function onFrame(session: Session, frame: RelayFrame): void {
  const socket = session.socket;
  if (frame.op === "err") {
    if (frame.sid !== 2)
      emit("socket-error", {
        session: session.name,
        sid: frame.sid ?? null,
        code: frame.code ?? null,
      });
    return;
  }
  if (frame.op !== "msg") return;
  if (socket !== undefined && frame.reply !== undefined && frame.reply !== "") {
    socket.send(
      JSON.stringify({
        op: "pub",
        subject: frame.reply,
        data: Buffer.from("done").toString("base64"),
      })
    );
  }
  const envelope = decodeEnvelope(frame.data);
  const event = eventOf(envelope);
  const eventId = typeof envelope?.event_id === "string" ? envelope.event_id : "";
  const probe = envelope?.payload_summary === session.probe || envelope?.payload === session.probe;
  const repeat = eventId !== "" && session.seen.has(eventId);
  if (eventId !== "") session.seen.add(eventId);
  if (probe) session.probed = true;
  else if (!repeat) session.frames += 1;
  emit("frame", {
    session: session.name,
    session_id: session.id,
    projects: session.projects,
    subject: frame.headers?.["Envoy-Subject"]?.[0] ?? null,
    topic: envelope?.topic ?? null,
    event_id: eventId || null,
    event_type: event?.type ?? null,
    issue_key: event?.issue_key ?? null,
    event_project: event?.project ?? null,
    probe,
    repeat,
    envelope: envelope ?? frame.data ?? null,
  });
}

async function openRelay(origin: string, session: Session): Promise<void> {
  const url = `${origin}/v1/sessions/${encodeURIComponent(session.id)}/relay`;
  const socket = new BunWebSocket(url.replace(/^http/, "ws"), {
    headers: {
      Authorization: `DPoP ${session.token}`,
      DPoP: await session.key.proof({ method: "GET", url, accessToken: session.token }),
    },
    protocols: relaySubprotocol,
  });
  session.socket = socket;
  const opened = Promise.withResolvers<void>();
  const held = Promise.withResolvers<void>();
  // A close after the open failed rejects a promise no one awaits any longer.
  opened.promise.catch(() => {});
  held.promise.catch(() => {});
  socket.addEventListener("open", () => opened.resolve());
  socket.addEventListener("error", () =>
    opened.reject(new HarnessError(`${session.name}'s relay socket did not open`))
  );
  socket.addEventListener("close", (event) => {
    if (session.closing) return;
    session.closed = { code: event.code, reason: event.reason };
    emit("socket-closed", { session: session.name, code: event.code, reason: event.reason });
    opened.reject(
      new HarnessError(`${session.name}'s relay socket closed ${event.code} ${event.reason}`)
    );
    held.reject(
      new HarnessError(`${session.name}'s relay socket closed ${event.code} ${event.reason}`)
    );
  });
  socket.addEventListener("message", (message) => {
    let frame: RelayFrame;
    try {
      frame = JSON.parse(String(message.data)) as RelayFrame;
    } catch {
      emit("socket-error", {
        session: session.name,
        code: "unreadable",
        data: String(message.data),
      });
      return;
    }
    if (frame.op === "err" && frame.sid === 1) {
      held.reject(
        new HarnessError(`${session.name}'s relay socket refused its relay subject: ${frame.code}`)
      );
    }
    if (frame.op === "err" && frame.sid === 2) held.resolve();
    onFrame(session, frame);
  });
  const timer = setTimeout(() => {
    opened.reject(new HarnessError(`${session.name}'s relay socket did not open in ${callMs} ms`));
    held.reject(new HarnessError(`${session.name}'s relay socket did not answer in ${callMs} ms`));
  }, callMs);
  try {
    await opened.promise;
    socket.send(JSON.stringify({ op: "sub", sid: 1, subject: `${deliverPrefix}${session.id}` }));
    socket.send(JSON.stringify({ op: "sub", sid: 2, subject: neverCarried }));
    await held.promise;
  } finally {
    clearTimeout(timer);
  }
}

// --- The run -------------------------------------------------------------------------------------

async function withheld(origin: string, log: string): Promise<void> {
  let counts: Record<string, number> | string = {};
  try {
    const text = await (
      await fetch(`${origin}/metrics`, { signal: AbortSignal.timeout(5_000) })
    ).text();
    for (const line of text.split("\n")) {
      const match = /^envoy_edge_github_withheld_total\{([^}]*)\}\s+([0-9.e+]+)$/.exec(line);
      if (match?.[1] !== undefined && match[2] !== undefined) counts[match[1]] = Number(match[2]);
    }
  } catch (error) {
    counts = `unread: ${error instanceof Error ? error.message : String(error)}`;
  }
  let lines: string[] = [];
  try {
    lines = readFileSync(log, "utf8")
      .split("\n")
      .filter((line) => /withh(e|o)ld/i.test(line))
      .slice(0, 50);
  } catch {
    lines = ["(the listener's log could not be read)"];
  }
  emit("withheld", { metric: counts, log_lines: lines });
}

async function main(): Promise<number> {
  const options = parse(process.argv.slice(2));
  mkdirSync(dirname(options.out), { recursive: true });
  writeFileSync(options.out, "");
  outFile = options.out;
  const scratch = mkdtempSync(join(dirname(options.out), "scope-"));
  mkdirSync(join(scratch, "home"));
  mkdirSync(join(scratch, "tmp"));

  const sessions: Session[] = [];
  const answers = new Map<string, Introspection>();
  const groups: [string, readonly string[]][] = [["s1", options.projects]];
  if (options.control !== undefined) groups.push(["s2", options.control]);
  for (const [name, projects] of groups) {
    const key = await newDpopKey();
    const id = `ses_scope_${name}_${hex(4)}`;
    const session: Session = {
      name,
      id,
      projects,
      key,
      token: `scope-${hex(24)}`,
      probe: `scope.ts probe of ${id}`,
      probed: false,
      frames: 0,
      seen: new Set(),
    };
    answers.set(session.token, {
      active: true,
      session: id,
      person: "outside-person@example.test",
      project_scope: "person",
      projects,
      client_id: exchangeClientId,
      jkt: thumbprint(key),
      exp: Math.floor(Date.now() / 1000) + 3600,
    });
    sessions.push(session);
  }
  const served = [...new Set(sessions.flatMap((session) => session.projects))].sort();

  let broker: Server<undefined> | undefined;
  let listener: Subprocess | undefined;
  let nats: NatsConnection | undefined;
  let logFd: number | undefined;
  let stopping = false;
  const stop = async (): Promise<void> => {
    if (stopping) return;
    stopping = true;
    for (const session of sessions) {
      if (session.socket !== undefined && session.closed === undefined) {
        session.closing = true;
        session.socket.close(1000, "scope.ts done");
      }
    }
    await nats?.close().catch(() => {});
    if (listener !== undefined && listener.exitCode === null) {
      listener.kill("SIGTERM");
      const exited = await Promise.race([
        listener.exited.then(() => true),
        Bun.sleep(20_000).then(() => false),
      ]);
      if (!exited) {
        listener.kill("SIGKILL");
        await listener.exited;
      }
    }
    broker?.stop(true);
    if (logFd !== undefined) closeSync(logFd);
  };
  for (const signal of ["SIGINT", "SIGTERM"] as const) {
    process.on(signal, () => {
      void stop().then(() => process.exit(130));
    });
  }

  try {
    emit("start", {
      nats: options.nats,
      listener: options.listener,
      edge_projects: served,
      sessions: sessions.map(({ name, id, projects }) => ({
        session: name,
        session_id: id,
        projects,
      })),
      topics: options.topics,
      publish: options.publish,
      scratch,
    });

    const provisioned = Bun.spawnSync([options.fixturebuckets], {
      env: { PATH: "/usr/bin:/bin", FIXTUREBUCKETS_URL: options.nats },
    });
    const provisionedText =
      `${provisioned.stdout.toString()}${provisioned.stderr.toString()}`.trim();
    emit("fixturebuckets", { exit: provisioned.exitCode, output: provisionedText });
    if (provisioned.exitCode !== 0)
      throw new HarnessError(`fixturebuckets failed: ${provisionedText}`);

    broker = startBroker(answers);
    const accountToken = join(scratch, "account-token");
    writeFileSync(accountToken, `scope-account-${hex(16)}`, { mode: 0o600 });
    const port = freePort();
    const origin = `http://127.0.0.1:${port}`;
    const log = join(scratch, "listener.log");
    logFd = openSync(log, "a");
    listener = Bun.spawn([options.listener], {
      env: {
        HOME: join(scratch, "home"),
        TMPDIR: join(scratch, "tmp"),
        PORT: String(port),
        ENVOY_LISTEN_HOST: "127.0.0.1",
        ENVOY_MACHINE_ID: `scope-edge-${hex(4)}`,
        NATS_URLS: options.nats,
        ENVOY_EDGE_PROJECTS: served.join(","),
        ENVOY_AGENT_SECRETS_URL: `http://127.0.0.1:${broker.port}`,
        ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE: accountToken,
        ENVOY_PUBLIC_URL: origin,
      },
      stdin: "ignore",
      stdout: logFd,
      stderr: logFd,
    });
    emit("listener", {
      url: origin,
      pid: listener.pid,
      log,
      broker: `http://127.0.0.1:${broker.port}`,
    });
    await waitHealthy(origin, listener, log);

    for (const session of sessions) await register(origin, session, options.topics, scratch);
    for (const session of sessions) await openRelay(origin, session);
    emit("ready", {
      sessions: sessions.map(({ name, id }) => ({ session: name, session_id: id })),
    });
    if (options.ready !== undefined) writeFileSync(options.ready, `${new Date().toISOString()}\n`);

    for (const session of sessions) {
      const sent = await call(origin, session, "POST", "/v1/messages/send", {
        target_session: session.id,
        source_session: session.id,
        message: session.probe,
      });
      emit("probe-sent", { session: session.name, status: sent.status });
      if (sent.status < 200 || sent.status > 299) {
        throw new HarnessError(
          `${session.name}'s probe was answered ${sent.status}: ${JSON.stringify(sent.body)}`
        );
      }
    }

    if (options.publish.length > 0) {
      nats = await connect({ servers: options.nats, name: "scope.ts" });
      const js = jetstream(nats);
      const base = Date.now() % 1_000_000_000;
      for (const [index, subject] of options.publish.entries()) {
        const envelope = envelopeFor(subject, base + index);
        const ack = await js.publish(subject, JSON.stringify(envelope), {
          msgID: String(envelope.event_id),
        });
        emit("published", {
          subject,
          event_id: envelope.event_id,
          stream: ack.stream,
          seq: ack.seq,
          duplicate: ack.duplicate,
        });
      }
    }

    await Bun.sleep(options.seconds * 1000);
    const grace = Date.now() + 15_000;
    while (
      sessions.some((session) => !session.probed && session.closed === undefined) &&
      Date.now() < grace
    ) {
      await Bun.sleep(250);
    }
    await withheld(origin, log);

    const unknown = sessions.flatMap((session) => {
      if (session.closed !== undefined)
        return [
          `${session.name}'s relay socket closed ${session.closed.code} ${session.closed.reason}`,
        ];
      if (!session.probed)
        return [`${session.name}'s probe never came, so its relay path was not shown to deliver`];
      return [];
    });
    emit("end", {
      frames: Object.fromEntries(sessions.map((session) => [session.name, session.frames])),
      verdict: unknown.length === 0 ? "complete" : "unknown",
      unknown,
    });
    return unknown.length === 0 ? 0 : 3;
  } finally {
    await stop();
  }
}

if (import.meta.main) {
  main().then(
    (code) => process.exit(code),
    (error: unknown) => {
      const message = error instanceof Error ? error.message : String(error);
      emit("error", { error: message });
      process.stderr.write(`scope.ts: ${message}\n`);
      process.exit(2);
    }
  );
}
