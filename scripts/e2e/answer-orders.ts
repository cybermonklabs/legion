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
 * kept, and the trace is written whatever step fails. */
async function route(): Promise<number> {
  const directory = join(evidence as string, "message", "engine-held");
  mkdirSync(directory, { recursive: true });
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
  // The message goes to one session, which no agent holds: its first delivery attempt names that
  // session, so the stand-in may answer it as that session (the legacy unkeyed path; MODE route runs
  // Dispatch with no answer-key overlay).
  const session = crypto.randomUUID();
  record.session = session;
  const message = key
    ? await step("message", () =>
        must(
          asPerson(sys, "POST", `/api/v1/issues/${key}/messages`, {
            body: "[answer-orders route] a question for the route check",
            target: `session:${session}`,
            delivery: "steer",
          }),
          "the message"
        )
      )
    : undefined;
  const origin = text(message, "id");
  record.issue = key || null;
  record.origin = origin || null;
  if (origin) {
    record.deliveries = await step("deliveries", async () =>
      JSON.parse(
        (await query(
          sys,
          `select coalesce(json_agg(json_build_object('attempt', attempt, 'session', session_id, 'state', state, 'delivery', delivery) order by attempt), '[]') from message_deliveries where message_id = '${origin.replace(/'/g, "''")}'`
        )) || "[]"
      )
    );
    const out = join(directory, "synthetic-writer.json");
    await step("stand-in post", async () => {
      const post = await run([
        "bun",
        join(here, "synthetic-writer.ts"),
        "--dispatch",
        sys.dispatch.url,
        "--token-file",
        sys.dispatch.token_file,
        "--origin",
        JSON.stringify({ recipient: `session:${session}`, delivery: `${origin}:steer`, route: "dispatch.message_reply", origin }),
        "--attempt",
        "1",
        "--session",
        session,
        "--body",
        "SYNTHETIC route reply",
        "--no-key",
        "--out",
        out,
      ]);
      if (post.code !== 0) throw new Error(`the stand-in exited ${post.code}: ${post.err.slice(0, 2000)}`);
      const posted = JSON.parse(readFileSync(out, "utf8")).posts?.[0];
      if (!posted || posted.status < 200 || posted.status > 299)
        throw new Error(`Dispatch answered the stand-in ${posted?.status}: ${String(posted?.response).slice(0, 2000)}`);
      return { status: posted.status };
    });
    record.replies = await step("stored replies", async () => {
      const count = Number(await query(sys, `select count(*) from messages where in_reply_to = '${origin.replace(/'/g, "''")}' and deleted_at is null`));
      if (count !== 1) throw new Error(`Dispatch stored ${count} replies to the origin, want 1`);
      return count;
    });
  }
  record.answer_tables = await step("answer tables", () =>
    query(sys, "select coalesce(string_agg(table_name, ',' order by table_name), '') from information_schema.tables where table_name like 'answer_%'")
  );
  record.daemon_config = sys.daemon?.config && existsSync(sys.daemon.config) ? readFileSync(sys.daemon.config, "utf8") : null;
  record.ended = now();
  install(join(directory, "trace.json"), json(record));
  const failed = steps.filter((each) => !each.ok).map((each) => each.step);
  say(`route: issue ${key || "none"}, origin ${origin || "none"}; steps failed: ${failed.join(", ") || "none"}`);
  say("route: evidence in", directory);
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
