import { expect, test } from "bun:test";
import { setImmediate } from "node:timers/promises";
import { transitionAct } from "../../../skills/owner-proxy/scripts/lib/act-state.ts";
import { dispatchApiAnswer } from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import { newEntry, registerEntryType } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  type DispatchLedgerDeps,
  openLedger,
} from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { DispatchDocuments } from "./fixtures/dispatch-documents.ts";

const day = "2026-12-10";
const next = "2026-12-11";
const dayName = `owner-proxy-record-${day}.md`;
const daySlug = `owner-proxy-record-${day}-md`;
const graph = `## graph_items\n\n**graph_items** \`notes/é.md\` · in_progress (shadow)\n\n\`\`\`json\n{"kind":"graph_items","id":"old-graph","item":"notes/é.md"}\n\`\`\`\n`;
const found = newEntry({
  type: "found",
  kind: "questions",
  mode: "shadow",
  item: "dispatch://REC-1/ask/item",
  revision: { edited_at: "2026-12-10T23:58:00.000Z", sequence: 1 },
  id: "01ARZ3NDEKTSV4RRFFQ69G5FAV",
  actor: "proxy-writer",
  session: "parent-1",
  arrived: `${day}T23:59:00.000Z`,
  at: `${next}T00:01:00.000Z`,
  found_by: "event",
  event_id: 19,
});
const claim = newEntry({
  ...found,
  type: "judging",
  id: "01ARZ3NDEKTSV4RRFFQ69G5FAW",
  at: `${next}T00:02:00.000Z`,
  judge_session: "judge-3",
  started: `${next}T00:02:00.000Z`,
});

registerEntryType("graph_fixture", (entry) => ({ graph_ref: entry.graph_ref }));

function fixture(mode: "project" | "document") {
  const project = mode === "project";
  const slug = project ? daySlug : "owner-ledger-md";
  const name = project ? dayName : "owner-ledger.md";
  const title = project ? `# Owner proxy record ${day}\n\n` : `# ${day}\n\n`;
  const docs = new DispatchDocuments();
  docs.put("REC", name, `${title}## questions\n\n${graph}`);
  const deps: DispatchLedgerDeps = {
    get: async (path) => {
      if (path === "/api/v1/projects/REC/artifacts?unlinked=true") {
        return { status: 200, body: [{ name, slug, kind: "doc" }] };
      }
      return docs.answer(path) ?? { status: 404, body: { error: "NOT_FOUND: test route missing" } };
    },
    create: docs.artifact,
    insert: (edit) => {
      if (edit.scope !== "project") throw new Error("test holds a project document");
      return docs.docEdit({ ...edit, project: edit.key });
    },
  };
  const ledger = openLedger(project ? "dispatch://REC" : `dispatch://REC/artifact/${slug}`, {
    dispatch: deps,
  });
  return { docs, deps, ledger, slug, name };
}

test("a known arrival selects the document without listing the ledger's other days", async () => {
  const { ledger, deps } = fixture("project");
  const calls: string[] = [];
  const get = deps.get;
  deps.get = (path) => {
    calls.push(path);
    return get(path);
  };
  expect(await ledger.append(found)).toEqual(found);
  expect(calls).not.toContain("/api/v1/projects/REC/artifacts?unlinked=true");
  expect(calls.filter((call) => call.endsWith(`/artifacts/${daySlug}`))).toHaveLength(2);

  const { arrived, ...unknownArrival } = claim;
  expect(arrived).toBe(`${day}T23:59:00.000Z`);
  expect(await ledger.append(unknownArrival)).toEqual(unknownArrival);
  expect(calls).toContain("/api/v1/projects/REC/artifacts?unlinked=true");
  expect(await ledger.readDays(day, day)).toEqual([found, unknownArrival]);
});

for (const mode of ["project", "document"] as const) {
  test(`${mode} preserves the exact Dispatch answer event on a fresh ledger read`, async () => {
    const { deps, ledger, slug } = fixture(mode);
    const sent = await ledger.append(
      newEntry({
        ...found,
        type: "sent",
        state: "sent",
        mode: "decide",
        mode_scope: "project",
        intent_id: "question-act-1",
        judge_session: "judge-3",
        token_id: "personal-token-7",
      })
    );
    const confirmed = await transitionAct(ledger, sent, "recovery-session", "confirmed", {
      source_id: "2712",
      source_id_kind: "event",
      source_event_id: 2712,
    });
    const ref = mode === "project" ? "dispatch://REC" : `dispatch://REC/artifact/${slug}`;
    const rows = await openLedger(ref, { dispatch: deps }).readDays(day, day);
    expect(rows.find((row) => row.id === sent.id)?.source_event_id).toBeUndefined();
    expect(rows.find((row) => row.id === confirmed.id)).toMatchObject({
      source_event_id: 2712,
      mode_scope: "project",
      judge_session: "judge-3",
      token_id: "personal-token-7",
      session: "recovery-session",
    });
  });

  test(`${mode} round-trips graph_items while preserving the separate graph_records section`, async () => {
    const { docs, ledger, slug } = fixture(mode);
    const external = graph
      .replace("## graph_items", "## graph_records")
      .replace("**graph_items**", "**graph_records**");
    docs.insert("REC", slug, "end", external.trim());
    const entry = newEntry({
      ...found,
      type: "graph_fixture",
      kind: "graph_items",
      graph_ref: "notes/new.md",
    });
    expect(await ledger.append(entry)).toEqual(entry);
    expect(await ledger.readDays(day, day)).toEqual([entry]);
    expect(docs.markdown("REC", slug)).toContain(graph.trim());
    expect(docs.markdown("REC", slug)).toContain(external.trim());
  });

  test(`${mode} retries a proven stale token and preserves the other writer and graph section`, async () => {
    const { docs, deps, ledger, slug } = fixture(mode);
    const send = deps.insert;
    let first = true;
    deps.insert = async (edit) => {
      if (first) {
        first = false;
        docs.insert("REC", slug, "end", "Other writer's note.");
      }
      return send(edit);
    };
    expect(await ledger.append(found)).toEqual(found);
    expect(await ledger.readDays(day, day)).toEqual([found]);
    expect(await ledger.readDays(next, next)).toEqual([]);
    const text = docs.markdown("REC", slug) ?? "";
    expect(text).toContain(graph.trim());
    expect(text).toContain("Other writer's note.");
    expect(text.indexOf("**questions**")).toBeLessThan(text.indexOf("## graph_items"));
    expect(docs.calls.filter((line) => line.startsWith("dispatch doc-edit"))).toHaveLength(2);
  });

  test(`${mode} refuses a different record with the same ID and compares the claim against the live record`, async () => {
    const { docs, ledger, slug } = fixture(mode);
    await ledger.append(found);
    await ledger.append({
      ...found,
      revision: { sequence: 1, edited_at: "2026-12-10T23:58:00.000Z" },
    });
    await expect(ledger.append({ ...found, event_id: 20 })).rejects.toThrow(/conflict/i);
    const peer = { ...claim, id: "01ARZ3NDEKTSV4RRFFQ69G5FAX", judge_session: "judge-4" };
    const claims = await Promise.allSettled([
      ledger.append(claim, { ifLatest: found.id }),
      ledger.append(peer, { ifLatest: found.id }),
    ]);
    expect(claims.filter((result) => result.status === "fulfilled")).toHaveLength(1);
    expect(claims.filter((result) => result.status === "rejected")).toEqual([
      { status: "rejected", reason: expect.objectContaining({ name: "LedgerConflictError" }) },
    ]);
    expect(await ledger.openEntries()).toHaveLength(1);
    expect(docs.version("REC", slug)).toBe(3);
  });

  test(`${mode} reports an unconfirmed write and never resends it on a blind retry`, async () => {
    const { docs, deps, ledger, slug } = fixture(mode);
    const send = deps.insert;
    let attempts = 0;
    deps.insert = async () => {
      attempts += 1;
      docs.insert("REC", slug, "end", "Concurrent edit with an unrelated change.");
      return { ok: false, text: "dispatch doc-edit timed out" };
    };
    await expect(ledger.append(found)).rejects.toThrow(/ambiguous/i);
    expect(attempts).toBe(1);
    expect(await ledger.readDays()).toEqual([]);
    deps.insert = async (edit) => {
      await send(edit);
      throw new Error("the client lost its response");
    };
    expect(await ledger.append(found)).toEqual(found);
    expect(await ledger.readDays()).toEqual([found]);
  });
}

test("a missing project day is created without overwriting a day opened by the graph writer", async () => {
  const { docs, deps, ledger, slug, name } = fixture("project");
  const tomorrowName = `owner-proxy-record-${next}.md`;
  const tomorrowSlug = `owner-proxy-record-${next}-md`;
  const get = deps.get;
  const create = deps.create;
  deps.get = async (path) => {
    if (path.endsWith("?unlinked=true")) {
      return {
        status: 200,
        body: [
          { name, slug, kind: "doc" },
          ...(docs.version("REC", tomorrowSlug)
            ? [{ name: tomorrowName, slug: tomorrowSlug, kind: "doc" }]
            : []),
        ],
      };
    }
    if (path.endsWith(`/artifacts/${tomorrowSlug}`) && !docs.version("REC", tomorrowSlug)) {
      return dispatchApiAnswer(
        1,
        "ARTIFACT_NOT_FOUND: document not found\n",
        "dispatch: status: 404\n"
      );
    }
    return get(path);
  };
  deps.create = async (project, name, content) => {
    docs.put(project, name, `# Owner proxy record ${next}\n\n${graph}`);
    return create(project, name, content);
  };
  const wake = newEntry({
    type: "wake",
    kind: "proxy",
    session: "parent-1",
    actor: "proxy-writer",
    at: `${next}T00:00:00.000Z`,
  });
  expect(await ledger.append(wake)).toEqual(wake);
  expect(await ledger.readDays(next, next)).toEqual([wake]);
  expect(docs.markdown("REC", tomorrowSlug)).toContain(graph.trim());
  expect(docs.version("REC", tomorrowSlug)).toBe(2);
});

test("a stop and a reversal sending claim cannot cross between Dispatch day documents", async () => {
  const { docs, deps, ledger } = fixture("project");
  const stopName = `owner-proxy-record-${next}.md`;
  docs.put("REC", stopName, `# Owner proxy record ${next}\n\n`);
  const read = deps.get;
  deps.get = async (path) => {
    const answer = await read(path);
    if (!path.endsWith("?unlinked=true") || !Array.isArray(answer.body)) return answer;
    return {
      ...answer,
      body: [...answer.body, { name: stopName, kind: "doc" }],
    };
  };
  const stopLedger = openLedger("dispatch://REC", { dispatch: deps });
  const stale = await ledger.append(
    newEntry({
      type: "stale_caught",
      kind: "code_owner_reviews",
      mode: "decide",
      state: "undo_pending",
      undo_state: "pending",
      intent_id: "review-act-to-reverse",
      item: "https://github.com/example/service/pull/19",
      revision: "judged HEAD",
      actor: "judge-3",
      session: "judge-3",
      at: `${day}T23:59:00.000Z`,
    })
  );
  const sending = newEntry({
    ...stale,
    id: "01ARZ3NDEKTSV4RRFFQ69G5FAY",
    undo_state: "sending",
    at: `${next}T00:00:01.000Z`,
  });
  const stop = newEntry({
    type: "stop",
    kind: "proxy",
    actor: "parent-1",
    session: "parent-1",
    at: `${next}T00:00:02.000Z`,
  });
  const writeReached = Promise.withResolvers<void>();
  const releaseWrite = Promise.withResolvers<void>();
  const commits: string[] = [];
  const insert = deps.insert;
  deps.insert = async (edit) => {
    if (edit.slug === daySlug) {
      writeReached.resolve();
      await releaseWrite.promise;
    }
    const written = await insert(edit);
    if (written.ok) commits.push(edit.slug);
    return written;
  };

  const reversal = ledger.append(sending, { ifLatestAct: stale.id, ifRunning: true });
  await writeReached.promise;
  const stopping = stopLedger.append(stop);
  // Let the competing stop's in-memory document operations run to completion.
  await setImmediate();
  releaseWrite.resolve();
  await Promise.all([reversal, stopping]);

  const stopSlug = `owner-proxy-record-${next}-md`;
  expect(await stopLedger.readDays(next, next)).toEqual([stop]);
  expect((await ledger.readDays(day, day)).map(({ id }) => id)).toEqual([stale.id, sending.id]);
  expect(commits).toEqual([daySlug, stopSlug]);
  await expect(
    ledger.append(
      { ...sending, id: "01ARZ3NDEKTSV4RRFFQ69G5FAZ" },
      {
        ifLatestAct: sending.id,
        ifRunning: true,
      }
    )
  ).rejects.toHaveProperty("name", "LedgerConflictError");
});
