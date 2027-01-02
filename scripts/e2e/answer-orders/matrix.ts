// The cases of one matrix of the INFRA-204 held orders (scripts/e2e/docs/answer-orders.md). Each
// case takes a fresh origin, holds the writers in its order with the gate observer and the model
// front, and writes before.json, during.json, after.json and trace.json for verify_orders.py. The
// driver is the one collector of ordinals: every gate event and every action of its own takes the
// next one, in the order the driver saw it.
import { type ChildProcess, spawn } from "node:child_process";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { engineBody } from "./model-front";
import { type Holders, Unknown } from "./holders";
import {
  asPerson,
  type Gate,
  type GateEvent,
  install,
  json,
  must,
  now,
  Ordinals,
  processes,
  query,
  snapshot,
  type System,
  terminalReads,
  text,
  until,
} from "./lib";

export type Kind = "message" | "comment";
export type Order = "engine-held" | "harness-held" | "simultaneous";
export type Case = { kind: Kind; order: Order; control: string | null };
export type AnswerOrigin = { recipient: string; delivery: string; route: string; origin: string };

export const ORDERS: Order[] = ["engine-held", "harness-held", "simultaneous"];
export const KINDS: Kind[] = ["message", "comment"];
export const ROUTES: Record<Kind, string> = { message: "dispatch.message_reply", comment: "dispatch.comment_reply" };
export const STOCK_LABEL = "stock writer interoperability, fixture inventories; not release qualification";

/** Which cases each control runs (verify_controls.py CONTROLS), bypass-answer-key first. */
export const CONTROLS: Record<string, { kinds: Kind[]; orders: Order[] }> = {
  "bypass-answer-key": { kinds: KINDS, orders: ORDERS },
  "drop-held-post": { kinds: KINDS, orders: ["engine-held", "harness-held"] },
  "drain-keyed-post": { kinds: KINDS, orders: ["engine-held"] },
  "post-without-key": { kinds: KINDS, orders: ["engine-held", "harness-held"] },
  "wrong-original-recipient": { kinds: KINDS, orders: ["engine-held"] },
  "stock-release-gate": { kinds: ["message"], orders: ["engine-held"] },
  "target-gate": { kinds: KINDS, orders: ["engine-held"] },
};
/** The controls whose move must be refused: the driver waits for no transfer and starts no successor. */
const REFUSING: Record<string, true> = { "stock-release-gate": true, "target-gate": true };

export type Setting = {
  sys: System;
  matrix: string;
  evidence: string;
  gate: Gate;
  model: string;
  sql: string;
  holders: Holders;
  provenance: { heads: Record<string, string>; engine_release: string; adapter: string; built: Record<string, string>; artifacts?: Record<string, string> };
  issue: string;
  /** The stock matrix's fixture inventory (answer_fixture_acceptance.go): the driver lists each session in it. */
  fixture?: string;
  say: (...words: unknown[]) => void;
};

/** Lists a session in the fixture inventory, so that the test adapter passes its release check. */
function listInFixture(file: string | undefined, list: "engine_sessions" | "harness_sessions", session: string) {
  if (!file) return;
  const inventory: Record<string, string[]> = existsSync(file) ? JSON.parse(readFileSync(file, "utf8")) : {};
  inventory[list] = [...new Set([...(inventory[list] ?? []), session])];
  install(file, json(inventory));
}

type Call = Record<string, unknown> & { writer: string; n: number };

const asRecord = (value: unknown): Record<string, unknown> =>
  typeof value === "object" && value !== null ? (value as Record<string, unknown>) : {};
const rows = (snap: Record<string, unknown>, key: string): Record<string, unknown>[] =>
  Array.isArray(snap[key]) ? (snap[key] as Record<string, unknown>[]) : [];

/** The SHA-256 of the engine pair that runs: legiond's process, and the legion beside it in its own mount. */
function enginePair(): Record<string, string | null> {
  const daemons = processes("legiond");
  const hashes = [...new Set(daemons.map((each) => each.sha256))];
  let legion: string | null = null;
  if (daemons.length > 0) {
    try {
      const bytes = readFileSync(`/proc/${daemons[0].pid}/root/opt/legion/bin/legion`);
      legion = new Bun.CryptoHasher("sha256").update(bytes).digest("hex");
    } catch {}
  }
  return { legiond: hashes.length === 1 ? hashes[0] : null, legion };
}

/** Runs one case. Throws Unknown when a step of the system that the case needs did not happen. */
export async function runCase(s: Setting, c: Case, directory: string): Promise<void> {
  const { sys, gate, say } = s;
  mkdirSync(directory, { recursive: true });
  const id = `${c.kind}-${c.order}-${c.control ?? "clean"}-${Date.now().toString(36)}`;
  const ordinals = new Ordinals();
  const calls = new Map<string, Call>();
  const events: GateEvent[] = [];
  const role = s.holders.role;
  const recipient = `role:${role}`;
  const trace: Record<string, unknown> = {
    schema: "answer-orders/v1",
    synthetic: false,
    matrix: s.matrix,
    label: s.matrix === "stock-interoperability" ? STOCK_LABEL : null,
    kind: c.kind,
    order: c.order,
    control: c.control,
    case: id,
    route: ROUTES[c.kind],
    recipient,
    heads: s.provenance.heads,
    adapter: s.provenance.adapter,
    artifacts: s.provenance.artifacts ?? null,
    began: now(),
  };
  const save = () => install(join(directory, "trace.json"), json({ ...trace, calls: [...calls.values()], gate_events: events, ordinals: ordinals.log }));

  /** Takes the gate's new events, each with the next ordinal, into the calls. */
  const drain = () => {
    for (const event of gate.events()) {
      if (event.case !== id) continue;
      events.push(event);
      const key = `${event.writer}/${event.n}`;
      const call: Call = calls.get(key) ?? { writer: String(event.writer), n: Number(event.n) };
      calls.set(key, call);
      const at = ordinals.take(`${event.event} ${key}`);
      if (event.event === "arrive") {
        const credential = asRecord(event.credential);
        Object.assign(call, {
          begin: at,
          gate: at,
          method: event.method,
          path: event.path,
          attempt: event.attempt,
          target: event.target ?? null,
          authenticated: event.authenticated,
          session: event.session || null,
          principal: event.principal || null,
          actor: event.actor,
          credential,
          key: event.key ?? null,
          recipient: event.recipient || null,
          delivery: event.delivery || null,
          request_body: event.request_body ?? null,
          held: event.held === true,
          gate_mono_ns: event.mono_ns,
        });
      } else if (event.event === "release") {
        Object.assign(call, { release: at, barrier: event.barrier, hold_ms: event.hold_ms, client_gone: event.client_gone, timed_out: event.timed_out });
      } else if (event.event === "finish") {
        Object.assign(call, {
          finish: at,
          dropped: event.dropped === true,
          status: event.dropped ? null : event.status,
          post: event.post ?? null,
          response_body: event.body ?? null,
          response_raw: event.response_body ?? null,
          code: event.code ?? null,
          replay_header: event.replay_header || null,
          client_gone: call.held ? (call.client_gone === true || event.client_gone === true) : event.client_gone === true,
          finish_mono_ns: event.mono_ns,
        });
      }
    }
  };
  const mark = (what: string) => {
    drain();
    return ordinals.take(what);
  };
  const call = (writer: string, test: (each: Call) => boolean = () => true) =>
    [...calls.values()].filter((each) => each.writer === writer).sort((a, b) => a.n - b.n).find(test);
  const waitFor = async (what: string, within: number, test: () => unknown) =>
    until(what, within, async () => {
      drain();
      return test() || undefined;
    });

  // 1. A stopped holder of R: the engine writer answers for it.
  const engine = await s.holders.stopped();
  listInFixture(s.fixture, "engine_sessions", engine.session);
  trace.engine = { session: engine.session, release: s.provenance.engine_release, built_sha256: s.provenance.built };
  // 2. A fresh origin to R, with the model holding the engine's answer.
  install(join(s.model, `hold-${id}`), "");
  const body = `[answer-orders case ${id}] A question for the role ${role}. Answer it in one line.`;
  const created =
    c.kind === "message"
      ? await must(asPerson(sys, "POST", `/api/v1/issues/${s.issue}/messages`, { body, target: recipient, delivery: "steer" }), "the message")
      : await must(asPerson(sys, "POST", `/api/v1/issues/${s.issue}/comments`, { body, mentions: [{ target: recipient }] }), "the comment");
  const origin = text(created, "id");
  if (!origin) throw new Unknown(`Dispatch named no id for the ${c.kind}: ${JSON.stringify(created).slice(0, 400)}`);
  trace.origin = origin;
  trace.created = created;
  const hold = c.order === "engine-held" ? ["engine"] : c.order === "harness-held" ? ["harness"] : ["engine", "harness"];
  gate.arm({ case: id, origin, recipient, hold, control: c.control });
  trace.database = await query(sys, "select current_database()");
  let target: ChildProcess | null = null;
  try {
    const before = await snapshot(sys, s.sql, origin, recipient, c.kind);
    install(join(directory, "before.json"), json(before));
    mark("before snapshot");
    // 3. The engine's turn reaches the model: attempt 1 went to the stopped session with its grant.
    const modelLog = join(s.model, "requests.jsonl");
    await until("the engine's turn at the model", 240_000, () =>
      existsSync(modelLog) && readFileSync(modelLog, "utf8").includes(`"case":"${id}"`) ? true : undefined
    ).catch(() => {
      throw new Unknown(`the engine writer's turn for ${id} never reached the model (no answer to the stopped holder ${engine.session})`);
    });
    mark("engine turn at the model");
    const grantRow = await until("the answer grant", 30_000, async () => {
      const snap = await snapshot(sys, s.sql, origin, recipient, c.kind);
      return rows(snap, "grants")[0];
    }).catch(() => undefined);
    const grant: AnswerOrigin | null = grantRow
      ? { recipient: String(grantRow.recipient), delivery: String(grantRow.delivery), route: String(grantRow.route), origin: String(grantRow.origin) }
      : null;
    trace.delivery = grant?.delivery ?? null;
    // 4. A new live holder of R: the retry reaches it, and the answer moves.
    const successor = await s.holders.live();
    listInFixture(s.fixture, "harness_sessions", successor.session);
    trace.harness = { session: successor.session, principal: null, role_holder: await s.holders.roleHolder(), exit: null };
    if (c.control === "target-gate") {
      // A Dispatch-role database session with no process identity: DispatchTargets cannot name every target.
      target = spawn("psql", ["-X", "-q", sys.postgres.databases.dispatch], { stdio: ["pipe", "ignore", "ignore"], env: { ...process.env, PGAPPNAME: "psql" } });
      await Bun.sleep(1500);
      mark("a Dispatch-role session without identity opened");
    }
    const releaseModel = () => {
      install(join(s.model, `release-${id}`), "");
      return mark("model released");
    };
    if (c.order !== "harness-held") {
      releaseModel();
      await waitFor("the engine's keyed post at the gate", 120_000, () => call("engine"));
    }
    // The retry, with the delivery mode of the grant: the same answer identity.
    const mode = (grant?.delivery ?? "steer").split(":").at(-1) ?? "steer";
    const retried = await asPerson(
      sys,
      "POST",
      c.kind === "message" ? `/api/v1/messages/${origin}/deliveries` : `/api/v1/comments/${origin}/deliveries`,
      c.kind === "message" ? { delivery: mode } : { delivery: mode, target: recipient }
    );
    trace.retry = { status: retried.status, at: mark("retry sent"), body: retried.body };
    const transferred = await until("the transfer record", REFUSING[c.control ?? ""] ? 45_000 : 90_000, async () => {
      const snap = await snapshot(sys, s.sql, origin, recipient, c.kind);
      const bound = rows(snap, "runtime_bindings").find((row) => row.session === successor.session && row.revoked_at === null);
      const attempt = rows(snap, "authorized_attempts").find((row) => Number(row.attempt) >= 2 && row.target === recipient);
      return bound && attempt ? { bound, attempt } : undefined;
    }).catch(() => undefined);
    if (transferred) {
      trace.transfer_committed = mark("transfer record seen");
      asRecord(trace.harness).principal = transferred.bound.principal;
      // 5. The successor, with the attempt-2 frame, under its own session's credential.
      if (grant) {
        trace.successor_submitted = mark("successor submitted");
        const ran = await s.holders.runSuccessor(successor, { origin: grant, attempt: Number(transferred.attempt.attempt) }, c.kind);
        Object.assign(asRecord(trace.harness), { exit: ran.exit, token_session: ran.token_session, token_principal: ran.token_principal, log: ran.log });
        if (c.order === "harness-held" || c.order === "simultaneous")
          await waitFor("the successor's keyed post at the gate", 60_000, () => call("harness"));
      }
    } else {
      const snap = await snapshot(sys, s.sql, origin, recipient, c.kind);
      const failed = rows(snap, "attempts").filter((row) => Number(row.attempt) >= 2).map((row) => row.error).filter(Boolean);
      trace.transfer_refusal = failed.join("; ") || "no transfer record and no recorded refusal";
      mark("no transfer");
    }
    if (c.order === "harness-held") {
      releaseModel();
      await waitFor("the engine's reply", 120_000, () => call("engine", (each) => each.finish !== undefined));
    } else if (c.order === "engine-held") {
      await waitFor("the successor's reply", 60_000, () => call("harness", (each) => each.finish !== undefined)).catch(() => undefined);
    }
    // 6. During: the other reply committed while the selected writer is held.
    const during = await snapshot(sys, s.sql, origin, recipient, c.kind);
    trace.during_read = mark("during snapshot");
    install(join(directory, "during.json"), json(during));
    const barrier = `${id}-barrier`;
    if (c.order === "simultaneous") gate.release(id, "both", barrier);
    else gate.release(id, c.order === "engine-held" ? "engine" : "harness", barrier);
    mark("gate released");
    const heldWriter = c.order === "harness-held" ? "harness" : "engine";
    await waitFor("the held reply", 60_000, () => call(heldWriter, (each) => each.finish !== undefined)).catch(() => undefined);
    if (c.order === "simultaneous")
      await waitFor("both held replies", 60_000, () => call("harness", (each) => each.finish !== undefined)).catch(() => undefined);
    await Bun.sleep(1000);
    drain();
    const after = await snapshot(sys, s.sql, origin, recipient, c.kind);
    mark("after snapshot");
    install(join(directory, "after.json"), json(after));
    // The engine's identity as Dispatch bound it, and the frame it got.
    const original = rows(after, "original_bindings")[0];
    Object.assign(asRecord(trace.engine), {
      principal: original?.principal ?? null,
      exe_sha256: enginePair(),
      frame_answer_origin: frameOf(s, origin),
    });
    trace.drained_by_transfer = gateLines(s, origin).some((line) => line.event === "drain");
    const reads = terminalReads(sys.dispatch.log, origin);
    trace.terminal_reads = { source: `Dispatch log ${sys.dispatch.log}: "answer terminal evidence read" lines naming the origin`, count: reads };
    trace.engine_body = engineBody(id);
  } finally {
    target?.kill();
    gate.disarm();
    trace.ended = now();
    save();
  }
}

/** The gate's lines for an origin that no case filter kept: frames and drains of the move. */
function gateLines(s: Setting, origin: string): Record<string, unknown>[] {
  const file = join(s.gate.dir, "gate.jsonl");
  if (!existsSync(file)) return [];
  return readFileSync(file, "utf8")
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line) as Record<string, unknown>)
    .filter((line) => line.origin === origin && !line.case);
}

/** The answer origin the stopped worker's frame carried, as the gate saw it sent (null: none). */
function frameOf(s: Setting, origin: string): unknown {
  const frames = gateLines(s, origin).filter((line) => line.event === "frame");
  return frames.length ? (frames[0].answer_origin ?? null) : null;
}

/** Runs the cases of a matrix in order, one directory each, and notes what could not run. */
export async function runCases(s: Setting, cases: { name: string; c: Case }[]): Promise<number> {
  let unknown = 0;
  for (const { name, c } of cases) {
    const directory = join(s.evidence, name);
    s.say(`case ${name}`);
    try {
      await runCase(s, c, directory);
    } catch (error) {
      unknown++;
      const reason = error instanceof Unknown ? error.message : `the driver failed: ${String(error)}`;
      writeFileSync(join(directory, "unknown.txt"), `${reason}\n`);
      s.say(`case ${name}: UNKNOWN: ${reason}`);
    }
  }
  return unknown;
}

export function cellsOf(spec: string): { name: string; c: Case }[] {
  const all = KINDS.flatMap((kind) => ORDERS.map((order) => ({ name: `${kind}/${order}`, c: { kind, order, control: null } })));
  if (spec === "all") return all;
  const wanted = new Set(spec.split(","));
  return all.filter(({ name }) => wanted.has(name));
}

export function controlsOf(spec: string): { name: string; c: Case }[] {
  const names = spec === "all" ? Object.keys(CONTROLS) : spec.split(",");
  return names.flatMap((control) => {
    const own = CONTROLS[control];
    if (!own) throw new Error(`no control ${control}`);
    return own.kinds.flatMap((kind) => own.orders.map((order) => ({ name: `${control}/${kind}/${order}`, c: { kind, order, control } })));
  });
}
