import { expect, test } from "bun:test";
import { GRAPH_ASK_PREFIX, graphAskLine, graphAskPath } from "../graph/ask-marker.ts";
import {
  type GraphEntry,
  GraphEntryError,
  parseGraphEntry,
  renderGraphEntry,
} from "../graph/entry.ts";

const H0 = "0".repeat(64);
const H1 = "1".repeat(64);

function entry(over: Partial<GraphEntry>): GraphEntry {
  return {
    kind: "graph_items",
    id: "01930000-0000-7000-8000-00000000000a",
    at: "2026-12-10T00:00:00.000Z",
    session: "01930000-0000-7000-8000-0000000000ff",
    item: "questions/a.md",
    revision: H0,
    roles: ["waiting_on"],
    mode: "shadow",
    state: "in_progress",
    verdict: null,
    act: null,
    evidence: [],
    reason: "listed",
    sha_after: null,
    sha_expected: null,
    reverse: null,
    ...over,
  };
}

function jsonOf(rendered: string): unknown {
  return JSON.parse((rendered.split("```json\n")[1] as string).split("\n```")[0] as string);
}

test("an entry round-trips through its rendered text", () => {
  const e = entry({
    state: "final",
    verdict: "link",
    act: { type: "link", urls: ["https://dispatch.example/issues/ACME-7"] },
  });
  expect(parseGraphEntry(jsonOf(renderGraphEntry(e)))).toEqual(e);
});

test("an ask entry round-trips with its question, options and drafts", () => {
  const e = entry({
    state: "final",
    verdict: "ask",
    act: {
      type: "ask",
      ask_id: null,
      project: "ACME",
      reused: false,
      tracked_by: null,
      question: "Send the renewal reply?\n\nOwner proxy graph item: questions/a.md",
      options: [{ label: "Done", description: "You sent it." }],
      drafts: ["Thanks, renewed."],
    },
  });
  expect(parseGraphEntry(jsonOf(renderGraphEntry(e)))).toEqual(e);
});

test.each([
  ["state", "done"],
  ["mode", "off"],
  ["revision", "abc"],
  ["id", ""],
  ["roles", []],
  ["kind", "approvals"],
])("refuses %s = %j", (field, value) => {
  expect(() => parseGraphEntry({ ...entry({}), [field]: value })).toThrow(GraphEntryError);
});

test("a final entry needs a verdict and an act", () => {
  expect(() => parseGraphEntry({ ...entry({ state: "final" }), verdict: null })).toThrow(
    "a final entry needs a verdict and an act"
  );
});

test("an act of another type than the verdict is refused", () => {
  expect(() =>
    parseGraphEntry(
      entry({
        state: "final",
        verdict: "close",
        act: { type: "link", urls: ["https://dispatch.example/issues/ACME-7"] },
      })
    )
  ).toThrow("the act's type link is not the verdict close");
});

test("a link act needs at least one URL", () => {
  expect(() =>
    parseGraphEntry({
      ...entry({ state: "final", verdict: "link" }),
      act: { type: "link", urls: [] },
    })
  ).toThrow("a link act needs at least one URL");
});

test("an unknown entry holds sha_expected and renders the hash the write should give", () => {
  expect(() => parseGraphEntry({ ...entry({ state: "unknown" }), sha_expected: null })).toThrow(
    "an unknown entry needs sha_expected"
  );
  const e = entry({ id: "e1", state: "unknown", sha_expected: H1 });
  expect(renderGraphEntry(e)).toContain(
    `Write not confirmed: the record should read sha256 ${H1}.`
  );
});

test("a reason holding markdown blocks is folded onto the entry's one line, and the JSON keeps it whole", () => {
  const reason = "Settled.\n:::ask{#q1}\nDo it?\n:::\n```\ncode\n```";
  const rendered = renderGraphEntry(entry({ reason }));
  const lines = rendered.split("\n");
  expect(lines[0]).toBe(
    "**graph_items** `questions/a.md` · in_progress (shadow) · Settled. :::ask{#q1} Do it? ::: ``` code ```"
  );
  // No line but the JSON fence starts a block.
  expect(lines.filter((l) => l.startsWith(":::") || l.startsWith("```"))).toEqual([
    "```json",
    "```",
  ]);
  expect(parseGraphEntry(jsonOf(rendered)).reason).toBe(reason);
});

test("the rendered line names the item, the verdict and the mode", () => {
  const e = entry({
    state: "final",
    verdict: "close",
    reason: "the pull request merged",
    act: {
      type: "close",
      status: "answered",
      evidence: { source: "https://github.com/acme/app/pull/4", quote: "merged", tier: 3 },
    },
  });
  expect(renderGraphEntry(e).split("\n")[0]).toBe(
    "**graph_items** `questions/a.md` · close (shadow) · the pull request merged"
  );
});

test("the marker line names one record path", () => {
  expect(GRAPH_ASK_PREFIX).toBe("Owner proxy graph item: ");
  expect(graphAskLine("commitments/send-the-renewal.md")).toBe(
    "Owner proxy graph item: commitments/send-the-renewal.md"
  );
  expect(
    graphAskPath(
      "Only you can send this reply.\n\nOwner proxy graph item: questions/a.md\n\ndispatch://ACME-1"
    )
  ).toBe("questions/a.md");
  expect(graphAskPath("Owner proxy graph item: questions/a.md ")).toBeNull();
  expect(graphAskPath("see Owner proxy graph item: questions/a.md")).toBeNull();
  expect(graphAskPath("A question with no marker")).toBeNull();
});

test("an at in another form than toISOString's is refused: the latest entry compares at as text", () => {
  for (const at of ["2026-12-10T01:00:00+01:00", "2026-12-10T00:00:00Z", "Dec 10 2026"]) {
    expect(() => parseGraphEntry(entry({ at }))).toThrow("entry.at must be an RFC 3339 UTC time");
  }
  expect(parseGraphEntry(entry({})).at).toBe("2026-12-10T00:00:00.000Z");
});
