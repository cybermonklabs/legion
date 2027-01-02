#!/usr/bin/env bun
// The order driver of the INFRA-204 held orders (scripts/e2e/docs/answer-orders.md). It runs as the
// COMMAND of scripts/e2e/agent-system.ts, which hands it AGENT_SYSTEM, and writes one evidence
// directory per case: trace.json, before.json, during.json, after.json and the raw records they
// come from. verify_orders.py and verify_controls.py read them.
import { existsSync, mkdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { parseArgs } from "node:util";
import { missingHolders } from "./answer-orders/holders";
import { asPerson, Gate, install, json, makeEvidenceRole, must, now, processes, query, run, system, text } from "./answer-orders/lib";
import { cellsOf, controlsOf, runCases, type Setting } from "./answer-orders/matrix";

const usage = `usage: bun scripts/e2e/answer-orders.ts --matrix MATRIX --evidence DIR --gate DIR --model-control DIR
    --heads FILE --manifest FILE [--successor FILE] [--cells all|KIND/ORDER,...] [--controls all|NAME,...] [--synthetic]

MATRIX is route (prove the Job route with the synthetic stand-in), release-qualification,
stock-interoperability or refusal-control. --synthetic marks every case it writes synthetic: such a
case is never a result.`;

const { values } = parseArgs({
  options: {
    matrix: { type: "string" },
    evidence: { type: "string" },
    gate: { type: "string" },
    "model-control": { type: "string" },
    heads: { type: "string" },
    manifest: { type: "string" },
    successor: { type: "string" },
    cells: { type: "string", default: "" },
    controls: { type: "string", default: "" },
    synthetic: { type: "boolean", default: false },
  },
});
const { matrix, evidence, heads, manifest } = values;
if (!matrix || !evidence || !values.gate || !values["model-control"] || !heads || !manifest) {
  console.error(usage);
  process.exit(2);
}
const here = join(import.meta.dir, "answer-orders");
const sys = system();
const say = (...words: unknown[]) => console.log(`answer-orders ${now()}:`, ...words);

/** What every trace names: the tested heads, the staged executables and what ran. */
function provenance() {
  const staged = JSON.parse(readFileSync(manifest as string, "utf8"));
  const measured = Object.fromEntries(
    ["legion", "legiond"].map((name) => [name, [...new Set(processes(name).map((each) => each.sha256))]])
  );
  return { heads: JSON.parse(readFileSync(heads as string, "utf8")), staged, measured };
}

/** MATRIX route: the Job can build the copy, start it, reach Dispatch and its database, post with
 * the synthetic stand-in and return the evidence. Nothing here is a result. Each step's outcome is
 * kept, and the trace is written whatever step fails.
 *
 * The duplicate control runs first. Dispatch keeps one reply for each delivery attempt (a repeat to
 * an attempt that holds a reply gets that reply back), so the control makes two real top-level
 * replies under one origin: one to attempt 1, then, after a second delivery attempt of the same
 * message to the same recipient, one to attempt 2, with the same route and no follow-up. The route's
 * count check must see 2 stored replies and refuse them. Only then does a clean leg's count of 1
 * mean that the check can see a duplicate. */
async function route(): Promise<number> {
  const record: Record<string, unknown> = { schema: "answer-orders/v1", synthetic: true, matrix: "route", began: now() };
  const steps: Record<string, unknown>[] = [];
  record.steps = steps;
  const step = async <T>(name: string, act: () => Promise<T>): Promise<T | undefined> => {
    try {
      const value = await act();
      steps.push({ step: name, ok: true, value, at: now() });
      return value;
    } catch (error) {
      steps.push({ step: name, ok: false, error: String(error), at: now() });
      return undefined;
    }
  };
  record.provenance = await step("provenance", async () => provenance());
  await step("evidence role", () => makeEvidenceRole(sys));
  const issue = await step("issue", () =>
    must(asPerson(sys, "POST", "/api/v1/issues", { project: sys.project, title: "answer-orders route", force: true }), "the issue")
  );
  const key = text(issue, "key");
  record.issue = key || null;

  /** The route's count check: exactly one stored reply to the origin. */
  const storedReplies = async (origin: string) =>
    Number(await query(sys, `select count(*) from messages where in_reply_to = '${origin.replace(/'/g, "''")}' and deleted_at is null`));
  const countCheck = (count: number) => {
    if (count !== 1) throw new Error(`Dispatch stored ${count} replies to the origin, want 1`);
    return count;
  };
  const deliveriesOf = async (origin: string) =>
    JSON.parse(
      (await query(
        sys,
        `select coalesce(json_agg(json_build_object('attempt', attempt, 'session', session_id, 'state', state, 'delivery', delivery) order by attempt), '[]') from message_deliveries where message_id = '${origin.replace(/'/g, "''")}'`
      )) || "[]"
    );

  /** Dispatch's answer to one post. The stand-in saves the answer as text; `answer` is that text parsed. */
  type Posted = { status: number; response: unknown; answer: Record<string, unknown> | null };
  /** One unkeyed top-level reply by the stand-in, as `session`, to one delivery attempt. */
  const post = async (directory: string, origin: string, session: string, attempt: number, body: string): Promise<Posted> => {
    const out = join(directory, `synthetic-writer-attempt-${attempt}.json`);
    const ran = await run([
      "bun",
      join(here, "synthetic-writer.ts"),
      "--dispatch",
      sys.dispatch.url,
      "--token-file",
      sys.dispatch.token_file,
      "--origin",
      JSON.stringify({ recipient: `session:${session}`, delivery: `${origin}:steer`, route: "dispatch.message_reply", origin }),
      "--attempt",
      `${attempt}`,
      "--session",
      session,
      "--body",
      body,
      "--no-key",
      "--out",
      out,
    ]);
    if (ran.code !== 0) throw new Error(`the stand-in exited ${ran.code}: ${ran.err.slice(0, 2000)}`);
    const saved: { status: number; response: unknown } | undefined = JSON.parse(readFileSync(out, "utf8")).posts?.[0];
    if (!saved || saved.status < 200 || saved.status > 299)
      throw new Error(`Dispatch answered the stand-in's post to attempt ${attempt} with ${saved?.status}: ${String(saved?.response).slice(0, 2000)}`);
    let answer: unknown = saved.response;
    const raw = saved.response;
    if (typeof raw === "string") {
      try {
        answer = JSON.parse(raw);
      } catch {
        throw new Error(`Dispatch answered the stand-in's post to attempt ${attempt} with no JSON: ${raw.slice(0, 2000)}`);
      }
    }
    if (typeof answer !== "object" || answer === null)
      throw new Error(`Dispatch answered the stand-in's post to attempt ${attempt} with no JSON object: ${String(saved.response).slice(0, 2000)}`);
    return { ...saved, answer: answer as Record<string, unknown> };
  };
  /** The stored reply's id; a reply with none is an error, never an id to compare. */
  const replyId = (posted: Posted, attempt: number) => {
    const id = text(posted.answer, "id");
    if (!id) throw new Error(`Dispatch's answer to the reply to attempt ${attempt} names no reply id: ${String(posted.response).slice(0, 2000)}`);
    return id;
  };

  /** One origin: a message to a session no agent holds, whose first delivery attempt names that
   * session, so the stand-in may answer it as that session (the legacy unkeyed path; MODE route runs
   * Dispatch with no answer-key overlay). With `attempts` 2, a second delivery attempt of the same
   * message to the same recipient gets a reply of its own. */
  const leg = async (name: string, attempts: 1 | 2) => {
    const directory = join(evidence as string, "message", name);
    mkdirSync(directory, { recursive: true });
    const session = crypto.randomUUID();
    const legRecord: Record<string, unknown> = { session, attempts };
    const message = key
      ? await step(`${name}: message`, () =>
          must(
            asPerson(sys, "POST", `/api/v1/issues/${key}/messages`, {
              body: `[answer-orders route] a question for the ${name} leg`,
              target: `session:${session}`,
              delivery: "steer",
            }),
            "the message"
          )
        )
      : undefined;
    const origin = text(message, "id");
    legRecord.origin = origin || null;
    if (!origin) return { directory, origin: "", legRecord, count: undefined as number | undefined };
    const first = await step(`${name}: reply to attempt 1`, () => post(directory, origin, session, 1, `SYNTHETIC route reply (${name}, attempt 1)`));
    legRecord.attempt_1 = first ?? null;
    if (attempts === 2 && first) {
      const retry = await step(`${name}: second delivery attempt`, async () => {
        const made = await must(asPerson(sys, "POST", `/api/v1/messages/${encodeURIComponent(origin)}/deliveries`, { delivery: "steer" }), "the second delivery attempt");
        const attempt = made.attempt;
        if (typeof attempt !== "number" || attempt < 2) throw new Error(`the retry made attempt ${JSON.stringify(attempt)}, want 2 or more: ${JSON.stringify(made).slice(0, 2000)}`);
        return { attempt, session: made.session_id ?? null, state: made.state ?? null };
      });
      legRecord.retry = retry ?? null;
      if (retry) {
        const second = await step(`${name}: reply to attempt ${retry.attempt}`, async () => {
          const posted = await post(directory, origin, session, retry.attempt, `SYNTHETIC route reply (${name}, attempt ${retry.attempt})`);
          const firstId = replyId(first, 1), secondId = replyId(posted, retry.attempt);
          if (posted.answer?.duplicate === true || secondId === firstId)
            throw new Error(`Dispatch answered the reply to attempt ${retry.attempt} with the first reply ${firstId}: not a second top-level reply`);
          return { ...posted, first_id: firstId, id: secondId };
        });
        legRecord.attempt_2 = second ?? null;
      }
    }
    legRecord.deliveries = await step(`${name}: deliveries`, () => deliveriesOf(origin));
    const count = await step(`${name}: stored replies read`, () => storedReplies(origin));
    legRecord.stored = count ?? null;
    return { directory, origin, legRecord, count };
  };

  // The duplicate control: two top-level replies under one origin, and the count check must refuse them.
  const duplicate = await leg("duplicate-control", 2);
  record.duplicate_control = duplicate.legRecord;
  await step("duplicate control: the count check refuses a duplicate", async () => {
    if (duplicate.count !== 2)
      throw new Error(`the control stored ${duplicate.count ?? "an unread number of"} replies, not 2, so it does not show that the count check can fail`);
    try {
      countCheck(duplicate.count);
    } catch (refusal) {
      return String(refusal);
    }
    throw new Error("the count check passed 2 stored replies");
  });
  install(join(duplicate.directory, "trace.json"), json({ ...record, leg: "duplicate-control", ...duplicate.legRecord }));

  // The clean leg: one post, one stored reply.
  const clean = await leg("engine-held", 1);
  record.route = clean.legRecord;
  record.origin = clean.origin || null;
  record.session = clean.legRecord.session;
  if (clean.count !== undefined) record.replies = await step("stored replies", async () => countCheck(clean.count as number));
  record.answer_tables = await step("answer tables", () =>
    query(sys, "select coalesce(string_agg(table_name, ',' order by table_name), '') from information_schema.tables where table_name like 'answer_%'")
  );
  record.daemon_config = sys.daemon?.config && existsSync(sys.daemon.config) ? readFileSync(sys.daemon.config, "utf8") : null;
  record.ended = now();
  install(join(clean.directory, "trace.json"), json(record));
  const failed = steps.filter((each) => !each.ok).map((each) => each.step);
  say(`route: issue ${key || "none"}, duplicate-control origin ${duplicate.origin || "none"}, origin ${clean.origin || "none"}; steps failed: ${failed.join(", ") || "none"}`);
  say("route: evidence in", clean.directory, "and", duplicate.directory);
  return failed.length === 0 ? 0 : 1;
}

/** The matrices: their engine release, transfer evidence adapter, and the pair staged for the engine. */
const MATRIX: Record<string, { engine: string; adapter: string; pair: string }> = {
  "release-qualification": { engine: "shipping-port", adapter: "production-transfer-evidence", pair: "legion/bin" },
  "stock-interoperability": { engine: "stock-60b21e0b", adapter: "test-fixture-adapter", pair: "stock" },
  "refusal-control": { engine: "stock-60b21e0b", adapter: "production-transfer-evidence", pair: "stock" },
};

async function matrixRun(): Promise<number> {
  const own = MATRIX[matrix as string];
  if (!own) {
    console.error(usage);
    return 2;
  }
  const staged = JSON.parse(readFileSync(manifest as string, "utf8"));
  const named = JSON.parse(readFileSync(heads as string, "utf8"));
  const sha = (name: string) => staged.sha256?.[name] ?? null;
  await makeEvidenceRole(sys);
  const issue = await must(asPerson(sys, "POST", "/api/v1/issues", { project: sys.project, title: `answer-orders ${matrix}`, force: true }), "the issue");
  const role = process.env.ANSWER_ORDERS_ROLE ?? "architect";
  const holders = missingHolders(role, process.env.ANSWER_ORDERS_MISSING ?? "the driver has no way yet to stop a holder of the role and start a live one");
  const setting: Setting = {
    sys,
    matrix: matrix as string,
    evidence: evidence as string,
    gate: new Gate(values.gate as string),
    model: values["model-control"] as string,
    sql: join(here, "dispatch-evidence.sql"),
    holders,
    provenance: {
      heads: { runner: named.runner, dispatch: named.dispatch, successor: named.successor, engine: named.engine, driver: named.acceptance, transfer_evidence: named.transfer_evidence },
      engine_release: own.engine,
      adapter: own.adapter,
      built: { legion: sha(`${own.pair}/legion`), legiond: sha(`${own.pair}/legiond`) },
      artifacts: named.artifacts ?? undefined,
    },
    issue: text(issue, "key"),
    fixture: matrix === "stock-interoperability" ? join(values.gate as string, "fixture.json") : undefined,
    say,
  };
  const cases = [...(values.controls ? controlsOf(values.controls) : []), ...(values.cells ? cellsOf(values.cells) : [])];
  const unknown = await runCases(setting, cases);
  say(`${matrix}: ${cases.length} cases, ${unknown} UNKNOWN`);
  return unknown === cases.length && cases.length > 0 ? 3 : 0;
}

process.exit(matrix === "route" ? await route() : await matrixRun());
