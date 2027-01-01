import { expect, test } from "bun:test";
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
  const ref = project ? "dispatch://REC" : `dispatch://REC/artifact/${slug}`;
  const ledger = openLedger(ref, { dispatch: deps });
  return { docs, deps, ledger, slug, name, ref };
}

test.each(["project", "document"] as const)(
  "Dispatch %s ledger reads equal-time appends in write order despite their IDs",
  async (mode) => {
    const { ledger, deps, ref } = fixture(mode);
    const first = newEntry({
      type: "wake",
      kind: "proxy",
      id: "01ARZ3NDEKTSV4RRFFQ69G5FAZ",
      session: "parent-1",
      actor: "proxy-writer",
      at: `${day}T23:59:59.000Z`,
    });
    const second = newEntry({ ...first, id: "01ARZ3NDEKTSV4RRFFQ69G5FA0" });
    expect(second.at).toBe(first.at);
    expect(second.id.localeCompare(first.id)).toBeLessThan(0);
    await ledger.append(first);
    await ledger.append(second);
    expect(await openLedger(ref, { dispatch: deps }).readDays()).toEqual([first, second]);
  }
);

for (const mode of ["project", "document"] as const) {
  test(`${mode} retries an entire conditional batch after a competing revision and commits one version`, async () => {
    const { docs, deps, ref, slug } = fixture(mode);
    const observation = newEntry({
      type: "wake",
      kind: "proxy",
      at: `${day}T23:59:59Z`,
      session: "parent-1",
      actor: "proxy-writer",
    });
    const tokens: string[] = [];
    const edits: string[][] = [];
    let revisionWithoutBatch: string | undefined;
    deps.insertBatch = async (edit) => {
      tokens.push(edit.token);
      edits.push(edit.inserts.map(({ markdown }) => markdown));
      const before = docs.version("REC", slug);
      const result = await docs.docEditBatch(
        { ...edit, project: edit.key },
        tokens.length === 1
          ? () => docs.insert("REC", slug, "end", "The competing writer kept this.")
          : undefined
      );
      if (tokens.length === 1) {
        expect(result.text).toMatch(/^PRECONDITION_FAILED:/);
        expect(docs.version("REC", slug)).toBe((before ?? 0) + 1);
        revisionWithoutBatch = docs.markdown("REC", slug);
      }
      return result;
    };
    const ledger = openLedger(ref, { dispatch: deps });
    expect(await ledger.appendBatch([found, observation])).toEqual([found, observation]);
    expect(tokens).toHaveLength(2);
    expect(tokens[1]).not.toBe(tokens[0]);
    expect(edits).toHaveLength(2);
    for (const operations of edits) {
      expect(operations).toHaveLength(2);
      expect(operations.some((markdown) => markdown.includes(found.id))).toBe(true);
      expect(operations.some((markdown) => markdown.includes(observation.id))).toBe(true);
    }
    expect(revisionWithoutBatch).toContain("The competing writer kept this.");
    expect(revisionWithoutBatch).not.toContain(found.id);
    expect(revisionWithoutBatch).not.toContain(observation.id);
    expect(docs.version("REC", slug)).toBe(3);
    expect(await ledger.readDays()).toEqual([observation, found]);
    expect(await ledger.appendBatch([found, observation])).toEqual([found, observation]);
    expect(tokens).toHaveLength(2);
  });
}

test.each(["project", "document"] as const)(
  "%s keeps an atomic batch within one physical ledger document",
  async (mode) => {
    const { docs, deps, ref, slug } = fixture(mode);
    const observation = newEntry({
      type: "wake",
      kind: "proxy",
      at: `${next}T00:03:00Z`,
      session: "parent-1",
      actor: "proxy-writer",
    });
    let edits = 0;
    deps.insertBatch = (edit) => {
      edits++;
      return docs.docEditBatch({ ...edit, project: edit.key });
    };
    const ledger = openLedger(ref, { dispatch: deps });
    if (mode === "project") {
      await expect(ledger.appendBatch([found, observation])).rejects.toThrow("one daily document");
      expect(edits).toBe(0);
      expect(docs.version("REC", slug)).toBe(1);
      expect(docs.calls).toEqual([]);
      expect(await ledger.readDays()).toEqual([]);
    } else {
      expect(await ledger.appendBatch([found, observation])).toEqual([found, observation]);
      expect(edits).toBe(1);
      expect(docs.version("REC", slug)).toBe(2);
      expect(await ledger.readDays(day, day)).toEqual([found]);
      expect(await ledger.readDays(next, next)).toEqual([observation]);
    }
  }
);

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

test("serial native appends use the preceding read-back and retry a concurrent edit", async () => {
  const { ledger, deps, docs, slug } = fixture("document");
  const observation = newEntry({
    type: "report",
    kind: "proxy",
    state: "observed",
    failure_type: "missed_event",
    failure_item: found.item,
    at: `${day}T23:59:59Z`,
    actor: "proxy-writer",
    session: "parent-1",
  });
  const get = deps.get;
  let scopedReads = 0;
  deps.get = (path) => {
    if (path.endsWith(`/artifacts/${slug}`)) scopedReads++;
    return get(path);
  };
  expect(await ledger.append(found)).toEqual(found);
  const before = scopedReads;
  expect(await ledger.append(observation)).toEqual(observation);
  expect(scopedReads - before).toBe(1);

  docs.insert("REC", slug, "end", "Other writer's note.");
  const insert = deps.insert;
  const outcomes: boolean[] = [];
  deps.insert = async (edit) => {
    const result = await insert(edit);
    outcomes.push(result.ok);
    return result;
  };
  const fresh = newEntry({ ...observation, id: undefined, at: `${day}T23:59:59.500Z` });
  expect(await ledger.append(fresh)).toEqual(fresh);
  expect(outcomes).toEqual([false, true]);
  expect(await ledger.append(fresh)).toEqual(fresh);
  expect(outcomes).toEqual([false, true]);
  expect(await ledger.readDays()).toContainEqual(fresh);
  expect(docs.markdown("REC", slug)).toContain("Other writer's note.");
});

test("a claim with the original arrival reads only that day", async () => {
  const { ledger, deps } = fixture("project");
  await ledger.append(found);
  const calls: string[] = [];
  const get = deps.get;
  deps.get = (path) => {
    calls.push(path);
    return get(path);
  };
  expect(await ledger.append(claim, { ifLatest: found.id })).toEqual(claim);
  expect(calls).not.toContain("/api/v1/projects/REC/artifacts?unlinked=true");
  expect(calls.filter((path) => path.endsWith(`/artifacts/${daySlug}`))).toHaveLength(2);
});

test("a later arrival still checks a claim against its original day", async () => {
  const { ledger, docs } = fixture("project");
  await ledger.append(found);
  const later = { ...claim, arrived: `${next}T00:01:00.000Z` };
  const laterSlug = `owner-proxy-record-${next}-md`;
  docs.put("REC", `owner-proxy-record-${next}.md`, `# Owner proxy record ${next}\n`);
  await expect(ledger.append(later, { ifLatest: null })).rejects.toThrow("Ledger claim conflict");
  expect(await ledger.append(later, { ifLatest: found.id })).toEqual(later);
  expect(await ledger.readDays(day, day)).toEqual([found, later]);
  expect(docs.markdown("REC", laterSlug)).toBe(`# Owner proxy record ${next}\n`);
});

for (const mode of ["project", "document"] as const) {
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

test.each([
  {
    status: 401,
    stdout: "ARTIFACT_NOT_FOUND: document not found\n",
    stderr: "dispatch: status: 401\n",
  },
  {
    status: 500,
    stdout: "",
    stderr:
      "ARTIFACT_NOT_FOUND: document not found\ndispatch: status: 404\nwarning: transport stopped before response\n",
  },
])(
  "a project ledger read with status $status cannot create a day",
  async ({ status, stdout, stderr }) => {
    const { deps, ledger } = fixture("project");
    const get = deps.get;
    deps.get = async (path) =>
      path.endsWith(`/artifacts/${daySlug}`) ? dispatchApiAnswer(1, stdout, stderr) : get(path);
    let creates = 0;
    deps.create = async () => {
      creates += 1;
      throw new Error("The fixture did not authorize a create");
    };

    const wake = newEntry({
      type: "wake",
      kind: "proxy",
      actor: "proxy-writer",
      session: "parent-1",
      at: `${day}T00:01:00Z`,
    });
    await expect(ledger.append(wake)).rejects.toThrow(`answered ${status}`);
    expect(creates).toBe(0);
  }
);
