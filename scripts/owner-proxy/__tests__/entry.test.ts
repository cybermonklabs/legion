import { expect, test } from "bun:test";
import {
  newEntry,
  parseEntry,
  registerEntryType,
  renderEntry,
} from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { readMarkedEntries } from "../../../skills/owner-proxy/scripts/lib/entry-format.ts";

const common = {
  id: "01ARZ3NDEKTSV4RRFFQ69G5FAV",
  at: "2026-12-11T00:01:00.000Z",
  actor: "proxy-writer",
  session: "judge-1",
};
const item = {
  kind: "questions",
  item: "dispatch://REC-1/ask/item",
  project: "REC",
  revision: { edited_at: "2026-12-10T23:59:00.000Z", answers: [1, 2] },
  mode: "shadow" as const,
  state: "in_progress",
};
const firstVerdict = { verdict: "hold", hold_reason: "setting", evidence: [] };
const basis = {
  verdict_before: firstVerdict,
  verdict_before_at: common.at,
  verdict_before_hash: new Bun.CryptoHasher("sha256")
    .update(JSON.stringify(firstVerdict))
    .digest("hex"),
};

for (const [type, details] of Object.entries({
  found: {
    arrived: "2026-12-10T23:59:00.000Z",
    source_observed_at: "2026-12-11T00:00:59.123456Z",
    free_at: null,
    found_by: "event",
    event_id: 19,
  },
  sample_draw: { rate: 0.25, sampled: false },
  judging: { judge_session: "judge-1", started: common.at, slot: 2, event_ids: [19] },
  verdict_before: basis,
  verdict: {
    ...basis,
    verdict: "act",
    act_text: "é\n```\n## proxy",
    evidence: ["dispatch://REC-1"],
    sample: false,
  },
  owner_wait: { reason: "proxy opened the pull request" },
  retry: { attempts: 2 },
  intent: { operation: "approve" },
  sending: { attempt: 2 },
  sent: { attempt: 2 },
  confirmed: { receipt: "read-it-back" },
  unknown: { reason: "transport timed out" },
  cancelled: { reason: "stopped" },
  stale_caught: { reason: "item changed" },
  next_due: { due_at: common.at },
  followed: { evidence: ["dispatch://REC-2"] },
  owner_answer: { classification: "owner" },
})) {
  test(`round trips ${type} with its item revision and type-specific fields`, () => {
    const raw = { ...common, ...item, type, ...details };
    const entry = parseEntry(raw);
    const rendered = renderEntry(entry);
    const result = readMarkedEntries(`## questions\n\n${rendered}`, "questions", parseEntry);
    expect(result).toEqual({ entries: [raw], bad: [] });
    expect(rendered.startsWith("**questions** `dispatch://REC-1/ask/item`")).toBe(true);
    expect(rendered.split("```json\n")[1]?.split("\n```\n")[0]?.split("\n")).toHaveLength(1);
  });
}

for (const [type, details] of Object.entries({
  start: { grants: [{ secret: "EXAMPLE", permission: "read" }] },
  stop: { reason: "requested" },
  cursor: { event_id: 19 },
  wake: { source: "envoy" },
  report: { reason: "source unreadable" },
  principle_line: { line: "Use a bounded read." },
  principle_retired: { line_id: common.id },
  mode_hold: { kind: "questions", project: "REC" },
  mode_hold_cleared: { kind: "questions" },
  round: { kind: "questions", state: "met", owner_answers: 20 },
  shadow_report: { kind: "questions", round_id: common.id, answered_at: common.at },
})) {
  test(`round trips ${type} with its proxy fields`, () => {
    const raw = { ...common, kind: "proxy", type, ...details };
    const rendered = renderEntry(newEntry(raw));
    expect(readMarkedEntries(`## proxy\n\n${rendered}`, "proxy", parseEntry)).toEqual({
      entries: [raw],
      bad: [],
    });
  });
}

test("assigns a ULID and UTC time without guessing the actor or session", () => {
  const before = Date.now();
  const first = newEntry({
    type: "wake",
    kind: "proxy",
    actor: "proxy-writer",
    session: "parent-1",
  });
  const second = newEntry({
    type: "wake",
    kind: "proxy",
    actor: "proxy-writer",
    session: "parent-1",
  });
  expect(first.id).toMatch(/^[0-7][0-9A-HJKMNP-TV-Z]{25}$/);
  expect(first.id).not.toBe(second.id);
  expect(Date.parse(first.at)).toBeGreaterThanOrEqual(before);
  expect(Date.parse(first.at)).toBeLessThanOrEqual(Date.now());
  expect(() => parseEntry({ ...first, actor: "" })).toThrow(/actor/);
  expect(() => parseEntry({ ...first, session: "" })).toThrow(/session/);
});

test("a Dispatch arrival keeps the source's microsecond precision in the ledger", () => {
  const arrived = "2026-11-29T10:55:37.379575Z";
  const entry = parseEntry({ ...common, ...item, type: "found", arrived });
  const result = readMarkedEntries(
    `## questions\n\n${renderEntry(entry)}`,
    "questions",
    parseEntry
  );
  expect(result.entries[0]?.arrived).toBe(arrived);
  expect(result.entries[0]).not.toHaveProperty("source_observed_at");
});

test("rejects an invalid optional source observation time on a found entry", () => {
  const found = { ...common, ...item, type: "found" };
  expect(() => parseEntry({ ...found, source_observed_at: "2026-02-30T00:01:00Z" })).toThrow(
    /source_observed_at/
  );
});

test("sample_draw requires a finite rate from zero to one and a boolean outcome", () => {
  const draw = { ...common, ...item, type: "sample_draw", rate: 0.25, sampled: false };
  for (const rate of [0, 1]) expect(parseEntry({ ...draw, rate }).rate).toBe(rate);
  for (const rate of [-0.01, 1.01, "0.25", null]) {
    expect(() => parseEntry({ ...draw, rate })).toThrow(/rate/);
  }
  for (const rate of [Number.NaN, Number.POSITIVE_INFINITY]) {
    expect(() => parseEntry({ ...draw, rate })).toThrow(/JSON/);
  }
  const { rate, sampled, ...withoutDraw } = draw;
  expect(() => parseEntry({ ...withoutDraw, sampled })).toThrow(/rate/);
  expect(() => parseEntry({ ...withoutDraw, rate })).toThrow(/sampled/);
  expect(() => parseEntry({ ...draw, sampled: "false" })).toThrow(/sampled/);
});

test("rejects non-JSON data, invalid dates and verdict receipts missing their hash", () => {
  const raw = { ...common, ...item, type: "verdict_before", ...basis };
  expect(() => parseEntry({ ...raw, revision: [1] })).toThrow(/revision/);
  expect(() => parseEntry({ ...raw, at: "2026-02-30T00:01:00.000Z" })).toThrow(/at/);
  expect(() => parseEntry({ ...raw, verdict_before_hash: "missing" })).toThrow(/hash/);
  expect(() => parseEntry({ ...raw, data: { score: Number.NaN } })).toThrow(/JSON/);
});

test("manual cover cutoffs require valid provenance and a single scope", () => {
  const cutoff = {
    ...common,
    type: "cover_cutoff",
    kind: "deployments",
    actor: "manual_cover",
  };
  expect(() => parseEntry({ ...cutoff, kind: "graph_items" })).toThrow(/kind/);
  expect(() => parseEntry({ ...cutoff, actor: "proxy-writer" })).toThrow(/actor/);
  expect(() => parseEntry({ ...cutoff, at: "2026-12-11T00:01:00+00:00" })).toThrow(/UTC/);
  expect(() => parseEntry({ ...cutoff, project: "REC-1" })).toThrow(/project/);
  expect(() => parseEntry({ ...cutoff, retained_projects: ["REC-1"] })).toThrow(
    /retained_projects/
  );
  expect(() => parseEntry({ ...cutoff, project: "REC", retained_projects: ["OTHER"] })).toThrow(
    /retained_projects/
  );
});

test("a registered type validates its own fields without dropping the common identity", () => {
  registerEntryType("fixture_extension", (entry) => {
    if (entry.score !== 3) throw new Error("fixture_extension needs score 3");
    return { score: entry.score, verified: true };
  });
  const raw = { ...common, kind: "proxy", type: "fixture_extension", score: 3, labels: ["a"] };
  expect(parseEntry(raw)).toEqual({ ...raw, verified: true });
  expect(() => parseEntry({ ...raw, score: 2 })).toThrow(/score 3/);
  expect(() => parseEntry({ ...raw, type: "unknown_fixture_extension" })).toThrow(
    /unknown_fixture_extension/
  );
});

test("a fenced heading cannot move an entry to another section and a partial record is reported", () => {
  const rendered = renderEntry(newEntry({ ...common, type: "wake", kind: "proxy" }));
  const text = `## questions\n\n\`\`\`text\n## proxy\n${rendered.replaceAll("```", "~~~")}\n\`\`\`\n\n## proxy\n\n${rendered.slice(0, rendered.lastIndexOf("```"))}`;
  const result = readMarkedEntries(text, "proxy", parseEntry);
  expect(result.entries).toEqual([]);
  expect(result.bad).toHaveLength(1);
});
