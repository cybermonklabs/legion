import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { recoverDispatchCheckpoint } from "../../../skills/owner-proxy/scripts/lib/act-dispatch-write.ts";
import { finishAct } from "../../../skills/owner-proxy/scripts/lib/act-finish.ts";
import { sendIntent } from "../../../skills/owner-proxy/scripts/lib/act-send.ts";
import { transitionAct } from "../../../skills/owner-proxy/scripts/lib/act-state.ts";
import { dispatchCreateKey } from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import {
  entrySection,
  newEntry,
  renderEntry,
} from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { insertInDay } from "../../../skills/owner-proxy/scripts/lib/entry-format.ts";
import { readJudgeInstructions } from "../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { appendDecideMeasurements } from "./fixtures/decide-measurements.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const session = "fixture-recovery";
const ask = "3adeca22-e1b7-4de6-aab5-55d3e1a47111";
const item = `dispatch://FIX-1/ask/${ask}`;
const readPath = `/api/v1/asks/${ask}`;
const owner = "owner@example.com";
const tokenId = "fixture-personal-token";
const hour = 60 * 60 * 1000;

async function queuedUnknownNotices(directory: string) {
  const journal = Bun.file(join(directory, "legion", "owner-proxy", "reports.jsonl"));
  if (!(await journal.exists())) return [];
  return (await journal.text())
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line))
    .filter((row) => row.failure?.type === "unknown_write");
}

test.each([
  [25, "in_flight", "missing", "unknown"],
  [1, "in_flight", "missing", "pending"],
  [1, "in_flight", "unknown", "unknown"],
  [1, "receipt", "missing", "unknown"],
  [25, "committed_no_receipt", "missing", "unknown"],
] as const)(
  "Dispatch recovery after %d hours with %s and read-back %s is %s",
  async (age, outcome, readBack, status) => {
    const directory = await mkdtemp(join(tmpdir(), "act-recovery-window-"));
    const env = { OMP_SESSION_ID: session, XDG_STATE_HOME: directory, DISPATCH_URL: "" };
    const previous = Object.keys(env).map((key) => [key, process.env[key]] as const);
    Object.assign(process.env, env);
    try {
      const path = join(directory, "proxy.json");
      await Bun.write(
        path,
        JSON.stringify({
          owner: { email: "owner@example.com", github: "fixture-owner" },
          ledger: join(directory, "ledger.md"),
          report_to: `file:${join(directory, "notice.jsonl")}`,
          model: "fixture",
          kinds: {
            approvals: "off",
            questions: "off",
            code_owner_reviews: "off",
            deployments: "off",
          },
        })
      );
      const config = loadConfig(path);
      const ledger = openLedger(config.ledger);
      const fields = {
        item,
        kind: "questions",
        mode: "decide",
        project: "FIX",
        revision: "edit",
        session,
        actor: session,
      };
      const intent = newEntry({
        ...fields,
        type: "intent",
        at: new Date(Date.now() - age * hour).toISOString(),
      });
      const entry = newEntry({
        ...fields,
        type: "sent",
        intent_id: intent.id,
        judge_session: session,
        token_id: "fixture-personal-token",
        dispatch_write: {
          key: `fixture:${intent.id}`,
          path: `/api/v1/asks/${ask}/answer`,
          body: "{}",
        },
        dispatch_key_outcome: outcome,
      });
      const day = intent.at.slice(0, 10);
      const markdown = insertInDay("", day, entrySection(intent), renderEntry(intent));
      await Bun.write(
        config.ledger,
        insertInDay(markdown, day, entrySection(entry), renderEntry(entry))
      );
      const result = await finishAct({
        config,
        ledger,
        entry,
        session,
        verification: { status: readBack, reason: "The isolated source has no matching receipt" },
      });
      const rows = await ledger.readDays();
      expect(result.status).toBe(status);
      expect(rows.filter(({ type }) => type === "unknown")).toHaveLength(
        status === "unknown" ? 1 : 0
      );
      expect(await queuedUnknownNotices(directory)).toEqual(
        status === "unknown"
          ? [
              expect.objectContaining({
                delivery_key: expect.any(String),
                failure: expect.objectContaining({ key: `unknown_write:${result.entry}`, item }),
              }),
            ]
          : []
      );
      expect(
        rows.filter(({ failure_type }) => failure_type === "dispatch_committed_unattributed")
      ).toHaveLength(outcome === "committed_no_receipt" ? 1 : 0);
    } finally {
      for (const [key, value] of previous) {
        if (value === undefined) delete process.env[key];
        else process.env[key] = value;
      }
      await rm(directory, { recursive: true, force: true });
    }
  }
);

const missing = {
  ask: { id: ask, issue_key: "FIX-1", state: "open", kind: "question", answer: null },
  answers: [],
};

test.each([
  ["complete read", 200, JSON.stringify(missing), true],
  ["missing history", 200, JSON.stringify({ ask: missing.ask }), false],
  [
    "mismatched ask",
    200,
    JSON.stringify({ ...missing, ask: { ...missing.ask, id: "other" } }),
    false,
  ],
  ["truncated JSON", 200, '{"ask":', false],
  ["partial content", 206, JSON.stringify(missing), false],
  ["not found", 404, JSON.stringify({ code: "NOT_FOUND", error: "ask not found" }), false],
  ["service failure", 503, JSON.stringify(missing), false],
  ["unattested origin", 200, JSON.stringify(missing), false],
  ["parent refuses an unattested Dispatch catalogue", 200, JSON.stringify(missing), false],
] as const)(
  "Dispatch recovery replays only after a complete read: %s",
  async (scenario, status, body, replay) => {
    const directory = await mkdtemp(join(tmpdir(), "act-recovery-read-"));
    const calls: { path: string; method: string; key: string | null; body: string }[] = [];
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const path = new URL(request.url).pathname;
        const key = request.headers.get("idempotency-key");
        calls.push({ path, method: request.method, key, body: await request.text() });
        if (path === "/auth/whoami")
          return Response.json({ login: owner, token_id: tokenId, session });
        if (path === readPath) {
          return new Response(body, { status, headers: { "content-type": "application/json" } });
        }
        return Response.json(
          { code: "ASK_CLOSED", error: "the ask is not open" },
          { status: 409, headers: { "Idempotency-Key": key ?? "" } }
        );
      },
    });
    const restore = captureEnvironment([
      "DISPATCH_URL",
      "OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION",
      "PATH",
      "XDG_STATE_HOME",
    ]);
    const parent = scenario === "parent refuses an unattested Dispatch catalogue";
    const unattested = parent || scenario === "unattested origin";
    const readGrant = join(directory, "read-grant");
    Object.assign(process.env, {
      PATH: `${directory}:${process.env.PATH}`,
      XDG_STATE_HOME: directory,
      DISPATCH_URL: server.url.origin,
    });
    try {
      if (unattested) {
        delete process.env.OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION;
        await writeFile(
          join(directory, "agent-secrets"),
          `#!/bin/sh\nprintf requested > '${readGrant}'\nexit 60\n`,
          { mode: 0o700 }
        );
      } else {
        Object.assign(process.env, attestDispatchFixture(directory, server.url.origin));
      }
      const path = join(directory, "proxy.json");
      await Bun.write(
        path,
        JSON.stringify({
          owner: { email: owner, github: "fixture-owner" },
          ledger: join(directory, "ledger.md"),
          report_to: `file:${join(directory, "notice.jsonl")}`,
          model: "fixture",
          kinds: {
            approvals: "off",
            questions: "decide",
            code_owner_reviews: "off",
            deployments: "off",
          },
          credentials: { dispatch: { read: "FIXTURE_READ", write: "FIXTURE_WRITE" } },
          sample: 0,
        })
      );
      const config = loadConfig(path);
      const ledger = openLedger(config.ledger);
      const append = (fields: Record<string, unknown>) =>
        ledger.append(newEntry({ session, actor: session, ...fields }));
      const fields = {
        item,
        kind: "questions",
        mode: "decide",
        project: "FIX",
        revision: null,
      };
      await appendDecideMeasurements(ledger, config, "questions", session);
      const start = await append({ type: "start", kind: "proxy", state: "active" });
      const grant = { name: "FIXTURE_WRITE", id: "fixture-grant" };
      await append({
        type: "grant_status",
        kind: "proxy",
        start_id: start.id,
        config_at: config.changed_at,
        write_holds: {},
        write_grants: { [grant.name]: grant.id },
        write_grant_expiries: { [grant.name]: null },
      });
      await append({ ...fields, type: "sample_draw", rate: 0, sampled: false });
      const { revision } = await readJudgeInstructions(config, "FIX", await ledger.readDays());
      const intent = await append({
        ...fields,
        type: "intent",
        judge_session: session,
        instructions_revision: revision,
        action: "answer",
        act_text: "Proceed",
        sample: false,
      });
      if (parent) {
        const result = await sendIntent(config, intent, session);
        expect(await Bun.file(readGrant).exists()).toBe(false);
        expect(calls).toEqual([]);
        expect(result.status).toBe("cancelled");
        expect((await ledger.readDays()).find(({ id }) => id === result.entry)).toMatchObject({
          reason: "Acts require an attested Dispatch origin",
          state: "retry",
        });
        return;
      }
      const saved = {
        path: `${readPath}/answer`,
        key: dispatchCreateKey("act", intent.id),
        body: `{"text":"Proceed", "actor":{"kind":"session","id":"${session}"},"expected_edited_at":null,"expected_waiting_on_person":"${owner}","selected":[]}`,
      };
      const entry = await transitionAct(ledger, intent, session, "sent", {
        intent_id: intent.id,
        token_id: tokenId,
        grant_id: grant.id,
        mode_scope: "owner",
        dispatch_write: saved,
        dispatch_key_outcome: "in_flight",
      });
      const result = await recoverDispatchCheckpoint(
        { config, ledger, session, entry },
        await ledger.readDays(),
        grant,
        "fixture-bearer"
      );
      const rows = await ledger.readDays();
      expect(calls).toEqual(
        unattested
          ? []
          : [
              { path: "/auth/whoami", method: "GET", key: null, body: "" },
              { path: readPath, method: "GET", key: null, body: "" },
              ...(replay ? [{ ...saved, method: "POST" }] : []),
            ]
      );
      if (unattested) expect(await Bun.file(readGrant).exists()).toBe(false);
      expect(result.status).toBe(replay ? "cancelled" : "unknown");
      if (replay)
        expect(rows.find(({ id }) => id === result.entry)).toMatchObject({
          reason: "ASK_CLOSED",
          state: "final",
        });
      expect(rows.filter(({ type }) => type === "unknown")).toHaveLength(replay ? 0 : 1);
      expect(await queuedUnknownNotices(directory)).toEqual(
        replay
          ? []
          : [
              expect.objectContaining({
                delivery_key: expect.any(String),
                failure: expect.objectContaining({ key: `unknown_write:${result.entry}`, item }),
              }),
            ]
      );
    } finally {
      restore();
      server.stop(true);
      await rm(directory, { recursive: true, force: true });
    }
  }
);
