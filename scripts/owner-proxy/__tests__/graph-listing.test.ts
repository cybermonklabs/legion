import { expect, test } from "bun:test";
import type { GraphConfig, Mode } from "../graph/config.ts";
import type { EntryState, GraphEntry } from "../graph/entry.ts";
import { type GraphWorkItem, listGraphWork } from "../graph/listing.ts";
import type { AskState, GraphOpenItem } from "../graph/source.ts";

const H1 = "1".repeat(64);
const H2 = "2".repeat(64);
const NOW = new Date("2026-12-10T12:00:00.000Z");

function minutesAgo(n: number): string {
  return new Date(NOW.getTime() - n * 60_000).toISOString();
}

function hoursAgo(n: number): string {
  return minutesAgo(n * 60);
}

function item(path: string, sha256: string, opened: string | null = "2026-11-01"): GraphOpenItem {
  return {
    path,
    kind: "question",
    status: "open",
    sha256,
    title: `About ${path}`,
    opened,
    tracked_by: [],
    roles: ["waiting_on"],
  };
}

function entryOf(
  path: string,
  revision: string,
  state: EntryState,
  over: Partial<GraphEntry> = {}
): GraphEntry {
  return {
    kind: "graph_items",
    id: `e-${path}`,
    at: hoursAgo(2),
    session: "s",
    item: path,
    revision,
    roles: ["waiting_on"],
    mode: "shadow",
    state,
    verdict: null,
    act: null,
    evidence: [],
    reason: "r",
    sha_after: null,
    sha_expected: state === "unknown" ? H2 : null,
    reverse: null,
    ...over,
  };
}

function final(path: string, revision: string, over: Partial<GraphEntry> = {}): GraphEntry {
  return entryOf(path, revision, "final", {
    verdict: "link",
    act: { type: "link", urls: ["https://dispatch.example/issues/ACME-7"] },
    ...over,
  });
}

function finalAsk(path: string, revision: string, askId: string): GraphEntry {
  return entryOf(path, revision, "final", {
    verdict: "ask",
    act: {
      type: "ask",
      ask_id: askId,
      project: "ACME",
      reused: false,
      tracked_by: null,
      question: `Q\n\nOwner proxy graph item: ${path}`,
      options: [],
      drafts: [],
    },
  });
}

function answered(id: string, selected: string[]): AskState {
  return { id, open: false, state: "answered", selected, text: null };
}

const CONFIG: GraphConfig = {
  mode: "shadow",
  declared: true,
  person: "Ada Lovelace",
  server: "http://ctx.example-tailnet.ts.net",
  repository: "acme/graph",
  recordsProject: "ACME",
  ownerEmail: "ada@example.org",
  ownerGithub: "ada",
  verdictDueMs: 86_400_000,
  metricsProject: "",
};

function list(input: {
  mode?: Mode;
  items?: GraphOpenItem[];
  entries?: GraphEntry[];
  asks?: Map<string, AskState>;
}): { work: GraphWorkItem[]; running: number; waiting: number } {
  let n = 0;
  const config: GraphConfig = { ...CONFIG, mode: input.mode ?? "shadow" };
  return listGraphWork({
    config,
    items: input.items ?? [],
    entries: input.entries ?? [],
    asks: input.asks ?? new Map(),
    now: NOW,
    newId: () => `id-${++n}`,
  });
}

test("an item with no entry is new", () =>
  expect(list({ items: [item("q/a.md", H1)] }).work).toEqual([
    expect.objectContaining({
      item: "q/a.md",
      reason: "new",
      entry_id: "id-1",
      previous: null,
      mode: "shadow",
      revision: H1,
    }),
  ]));

test("a final entry at the same hash lists nothing", () =>
  expect(list({ items: [item("q/a.md", H1)], entries: [final("q/a.md", H1)] }).work).toEqual([]));

test("the proxy's own write is not a change", () =>
  expect(
    list({ items: [item("q/a.md", H2)], entries: [final("q/a.md", H1, { sha_after: H2 })] }).work
  ).toEqual([]));

test("a new hash is a change", () =>
  expect(
    list({ items: [item("q/a.md", H2)], entries: [final("q/a.md", H1)] }).work[0]?.reason
  ).toBe("changed"));

test("an answered ask of the kind is listed with its answer", () => {
  const w = list({
    items: [item("q/a.md", H1)],
    entries: [finalAsk("q/a.md", H1, "ask-1")],
    asks: new Map([["ask-1", answered("ask-1", ["Done"])]]),
  }).work[0];
  expect(w).toMatchObject({ reason: "answered", answer: { id: "ask-1", selected: ["Done"] } });
});

test("an unknown write is not listed until it is settled", () =>
  expect(
    list({ items: [item("q/a.md", H2)], entries: [entryOf("q/a.md", H1, "unknown")] }).work
  ).toEqual([]));

test("an unknown write that a later retry entry requeued resumes", () => {
  const r = list({
    items: [item("q/a.md", H1)],
    entries: [
      entryOf("q/a.md", H1, "unknown", { id: "e1", at: hoursAgo(3) }),
      entryOf("q/a.md", H1, "retry", { id: "e1", at: hoursAgo(1) }),
    ],
  });
  expect(r.work[0]).toMatchObject({ reason: "resume", entry_id: "e1" });
});

test("a stale in_progress entry resumes under its own id", () => {
  const e = entryOf("q/a.md", H1, "in_progress", { id: "old", at: minutesAgo(21) });
  expect(list({ items: [item("q/a.md", H1)], entries: [e] }).work[0]).toMatchObject({
    reason: "resume",
    entry_id: "old",
  });
});

test("a young in_progress entry is running and not listed", () => {
  const r = list({
    items: [item("q/a.md", H1)],
    entries: [entryOf("q/a.md", H1, "in_progress", { at: minutesAgo(3) })],
  });
  expect(r).toMatchObject({ work: [], running: 1, waiting: 0 });
});

test("at most two run at once, oldest first", () => {
  const r = list({
    items: [
      item("q/c.md", H1, "2026-11-03"),
      item("q/a.md", H1, "2026-11-01"),
      item("q/b.md", H1, "2026-11-02"),
    ],
    entries: [entryOf("q/z.md", H1, "in_progress", { at: minutesAgo(3) })],
  });
  expect(r.work.map((w) => w.item)).toEqual(["q/a.md"]);
  expect(r).toMatchObject({ running: 1, waiting: 2 });
});

test("resume comes before answered, changed and new; an undated item comes last", () => {
  const r = list({
    items: [
      item("q/new.md", H1, null),
      item("q/old.md", H1, "2026-10-01"),
      item("q/re.md", H1, "2026-11-20"),
    ],
    entries: [entryOf("q/re.md", H1, "retry", { id: "re" })],
  });
  expect(r.work.map((w) => [w.item, w.reason])).toEqual([
    ["q/re.md", "resume"],
    ["q/old.md", "new"],
  ]);
  expect(r.waiting).toBe(1);
});

test("off lists nothing", () =>
  expect(list({ mode: "off", items: [item("q/a.md", H1)] }).work).toEqual([]));

test("a judgement that retried three times waits for its record to change or the back-off to pass", () => {
  const streak = (last: string) =>
    [1, 2, 3].map((n) =>
      entryOf("q/stuck.md", H1, "retry", { id: "stuck", at: n === 3 ? last : hoursAgo(10 - n) })
    );
  const items = (sha: string) => [
    item("q/stuck.md", sha, "2026-10-01"),
    item("q/new.md", H1, "2026-11-01"),
  ];

  // Inside the back-off, with the record unchanged, only the new item is listed.
  const held = list({ items: items(H1), entries: streak(hoursAgo(1)) });
  expect(held.work.map((w) => [w.item, w.reason])).toEqual([["q/new.md", "new"]]);

  // A changed record lists it again, after the new items, under the same judgement.
  const changed = list({ items: items(H2), entries: streak(hoursAgo(1)) });
  expect(changed.work.map((w) => [w.item, w.reason])).toEqual([
    ["q/new.md", "new"],
    ["q/stuck.md", "resume"],
  ]);

  // So does the back-off passing.
  const after = list({ items: items(H1), entries: streak(hoursAgo(7)) });
  expect(after.work.map((w) => [w.item, w.reason])).toEqual([
    ["q/new.md", "new"],
    ["q/stuck.md", "resume"],
  ]);

  // Control: two retries still come first and are never held back.
  const twice = list({ items: items(H1), entries: streak(hoursAgo(1)).slice(0, 2) });
  expect(twice.work[0]).toMatchObject({ item: "q/stuck.md", reason: "resume" });
});

test("two items that never settle are judged three times, then once a back-off, in a day of five-minute wakes", () => {
  // The day record holds one entry per judgement, so the listing is what bounds its size.
  const paths = ["q/one.md", "q/two.md"];
  const entries: GraphEntry[] = [];
  const start = Date.parse("2026-12-10T00:00:00.000Z");
  let judged = 0;
  let ids = 0;
  for (let wake = 0; wake < 288; wake += 1) {
    const at = new Date(start + wake * 5 * 60_000);
    const { work } = listGraphWork({
      config: CONFIG,
      items: paths.map((path) => item(path, H1, "2026-11-01")),
      entries,
      asks: new Map(),
      now: at,
      newId: () => `id-${++ids}`,
    });
    for (const w of work) {
      judged += 1;
      entries.push(
        entryOf(w.item, H1, "retry", { id: w.entry_id, at: at.toISOString(), revision: w.revision })
      );
    }
  }
  // Each item: 00:00, 00:05 and 00:10, then 06:10, 12:10 and 18:10 after each six-hour back-off.
  expect(judged).toBe(2 * 6);
});
