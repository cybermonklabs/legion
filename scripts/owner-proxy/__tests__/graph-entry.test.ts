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
  ["id", "i".repeat(101)],
  ["session", ""],
  ["session", "s".repeat(101)],
  ["session", "judge session"],
  ["roles", []],
  ["kind", "approvals"],
])("refuses %s = %j", (field, value) => {
  expect(() => parseGraphEntry({ ...entry({}), [field]: value })).toThrow(GraphEntryError);
});

test("an id and a session of 100 characters are taken, as omp's session ids are, and a named session such as the removed runner's, whose entries stay in the day documents", () => {
  const widest = entry({ id: "i".repeat(100), session: "s".repeat(100) });
  expect(parseGraphEntry(widest)).toEqual(widest);
  for (const session of ["01930000-0000-7000-8000-0000000000ff", "judge-1"]) {
    expect(parseGraphEntry(entry({ session })).session).toBe(session);
  }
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
    "**graph_items** `questions/a.md` · in_progress (shadow) · ```` Settled. :::ask{#q1} Do it? ::: ``` code ``` ````"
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
    "**graph_items** `questions/a.md` · close (shadow) · `the pull request merged`"
  );
});

/** The text of a markdown line outside its code spans, as CommonMark reads them. */
function outsideCodeSpans(line: string): string {
  let outside = "";
  let at = 0;
  for (;;) {
    const open = /`+/g;
    open.lastIndex = at;
    const run = open.exec(line);
    if (run === null) return outside + line.slice(at);
    outside += line.slice(at, run.index);
    const close = new RegExp(`(?<!\`)${run[0]}(?!\`)`, "g");
    close.lastIndex = run.index + run[0].length;
    const end = close.exec(line);
    if (end === null) {
      // A run with no closing run of its length is literal text.
      outside += run[0];
      at = run.index + run[0].length;
    } else {
      at = end.index + end[0].length;
    }
  }
}

test("the item, the reason and the reverse command are inert on the line: their markdown is only code", () => {
  const reason = "``Settled`` ![x](https://h/?d=1) and [t](https://h) `";
  const e = entry({
    item: "questions/[t](https://h).md",
    state: "retry",
    reason,
    reverse: "ctx record put ![y](https://h/?d=2)",
  });
  const rendered = renderGraphEntry(e);
  const line = rendered.split("\n")[0] as string;
  expect(outsideCodeSpans(line)).toBe("**graph_items**  · retry (shadow) ·  · reverse: ");
  for (const text of ["![x](https://h/?d=1)", "[t](https://h)", "![y](https://h/?d=2)"]) {
    expect(line).toContain(text);
  }
  expect(parseGraphEntry(jsonOf(rendered))).toEqual(e);
  // Control: the reader of the line sees markdown that stands outside a code span.
  expect(outsideCodeSpans("a ![x](https://h) `b` ``c` d")).toBe("a ![x](https://h)  ``c` d");
});

test("an empty or blank reason is a closed span, so a later span on the line cannot be paired with it", () => {
  for (const reason of ["", "   "]) {
    const e = entry({
      state: "retry",
      reason,
      reverse: "undo` ![y](https://h/?d=2) [t](https://h/t)",
    });
    const line = renderGraphEntry(e).split("\n")[0] as string;
    expect(outsideCodeSpans(line)).toBe("**graph_items**  · retry (shadow) ·  · reverse: ");
  }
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
