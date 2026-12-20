import { beforeEach, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { main as audit } from "../../owner-proxy-audit/graph-items.ts";
import { type GraphEntry, parseGraphEntry } from "../graph/entry.ts";
import { sha256Hex } from "../graph/frontmatter.ts";
import { readRecordEntries } from "../graph/record-doc.ts";
import { main } from "../graph/shadow.ts";
import {
  A,
  ASK,
  B,
  CLOSE,
  fenced,
  type Harness,
  harness,
  openItem,
  RECORD,
  RECORD_NAME,
  REFUSED,
  readEntries,
  recordText,
} from "./fixtures/shadow-harness.ts";

const scratch = temporaryDirectories("graph-shadow-record");
let state: string;
beforeEach(() => {
  state = scratch();
});

function entries(): GraphEntry[] {
  return readEntries(state);
}

test("the wake writes only its entries to the day's record document: every other call is a read", async () => {
  const h = harness({
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(ASK) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  for (const call of h.calls) {
    expect(call).toMatch(
      /^(ctx --json (open|record show|resolve) |GET \/api\/v1\/|dispatch (read|search) |dispatch whoami$|gh repos\/)/
    );
  }
  expect(h.docs.calls.length).toBeGreaterThan(0);
  for (const call of h.docs.calls) {
    expect(call).toMatch(
      new RegExp(
        `^dispatch (artifact --project REC --name ${RECORD_NAME.replaceAll(".", "\\.")}|doc-edit --project REC --artifact ${RECORD} insert after block:)`
      )
    );
  }
});

const HEADING_ONLY = "# Owner proxy record 2026-12-10\n\n## graph_items\n";

function recorded(h: Harness): GraphEntry[] {
  return readRecordEntries(h.docs.markdown("REC", RECORD) ?? "").entries;
}

/** The entries of the log a record document holds: an `in_progress` entry is the log's alone. */
function settled(list: GraphEntry[]): GraphEntry[] {
  return list.filter((e) => e.state !== "in_progress");
}

test("the runner appends one entry per judgement under its own section", async () => {
  const theirs =
    "## code_owner_reviews\n\n**code_owner_reviews** `acme/app#4` · approve (shadow) · The change touches only tests.\n";
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: { [A]: [() => ({ text: fenced(CLOSE) })] },
  });
  h.docs.put("REC", RECORD_NAME, `${HEADING_ONLY}\n${theirs}`);
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
  expect(entries().map((e) => e.state)).toEqual(["in_progress", "final"]);
  expect(recorded(h)).toEqual(settled(entries()));
  // Each entry is its own document version, and the other writer's section is as it was.
  expect(h.docs.version("REC", RECORD)).toBe(2);
  const markdown = h.docs.markdown("REC", RECORD) ?? "";
  expect(markdown.slice(markdown.indexOf("## code_owner_reviews"))).toBe(theirs);
  expect(markdown.indexOf("**graph_items**")).toBeLessThan(
    markdown.indexOf("## code_owner_reviews")
  );
});

test("an entry its day document lacks, after three failed sends or a racing create, is appended by the next wake", async () => {
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [openItem(B, "2026-11-02")],
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(CLOSE) })] },
  });
  const edit = h.deps.dispatchDocEdit;
  let refused = 0;
  h.deps.dispatchDocEdit = async (request) => {
    if (!request.markdown.includes(`\`${B}\` · close`)) return edit(request);
    refused += 1;
    return REFUSED;
  };
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
  expect(refused).toBe(3);
  const logged = entries();
  const closedB = logged.find((e) => e.item === B && e.state === "final") as GraphEntry;
  expect(h.output.join("\n")).toContain(
    `graph_items: entry ${closedB.id} (final) is not yet in ${RECORD_NAME} of project REC: 3 sends were refused, the last: ${REFUSED.text}`
  );
  expect(recorded(h)).toEqual(settled(logged).filter((e) => e !== closedB));

  // A second create of the day's document, racing this writer's, dropped every entry in it.
  h.docs.put("REC", RECORD_NAME, HEADING_ONLY);
  h.deps.dispatchDocEdit = edit;
  h.output.length = 0;
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
  expect(h.judged.sort()).toEqual([A, B]);
  expect(recorded(h)).toEqual(settled(entries()));
  expect(h.output).toContain(`graph_items record 2026-12-10: added 2 entries it lacked`);
});

const C12_SINCE = "2026-12-10T11:00:00.000Z";
const C12_UNTIL = "2026-12-10T13:00:00.000Z";

/** check-shadow over the harness's day documents and judge runs, beside a log and commits of no write. */
async function checkShadow(h: Harness): Promise<{ code: number; output: string }> {
  const snapshot = join(scratch(), "snapshot.json");
  writeFileSync(
    snapshot,
    JSON.stringify({
      at: C12_SINCE,
      items: { [A]: sha256Hex(recordText(A)), [B]: sha256Hex(recordText(B)) },
    })
  );
  const event = {
    id: 1,
    type: "comment.created",
    issue_key: "ACME-3",
    actor: { kind: "user", id: "ada@example.org" },
    payload: { body: "Thanks." },
    created_at: "2026-12-10T11:30:00.000000Z",
  };
  // The log reaches past --until by more than its skew, so the window's events are all readable.
  const later = { ...event, id: 2, created_at: "2026-12-10T13:06:00.000000Z" };
  const commit = {
    sha: "1".repeat(40),
    commit: {
      message: "record put questions/c.md\n\nSession: ctx-ingest.thread.1\n",
      committer: { date: "2026-12-10T11:45:00Z" },
    },
  };
  const output: string[] = [];
  const code = await audit(
    [
      "check-shadow",
      "--snapshot",
      snapshot,
      "--records-project",
      "REC",
      "--state",
      state,
      "--since",
      C12_SINCE,
      "--until",
      C12_UNTIL,
      "--repository",
      "acme/graph",
    ],
    {
      ctx: () => {
        throw new Error("check-shadow reads no graph");
      },
      dispatchGet: async (path) => {
        const document = h.docs.answer(path);
        if (document !== undefined) return document;
        const url = new URL(path, "https://dispatch.example");
        if (url.pathname !== "/api/v1/events/log") return { status: 404, body: {} };
        const after = Number(url.searchParams.get("after"));
        return { status: 200, body: [event, later].filter((e) => e.id > after) };
      },
      gh: async (path) => {
        const url = new URL(path, "https://api.github.example/");
        return { status: 200, body: url.searchParams.get("page") === "1" ? [commit] : [] };
      },
      git: async () => {
        throw new Error("check-shadow reads the repository from GitHub here");
      },
      now: () => new Date(C12_UNTIL),
      out: (line) => output.push(line),
    }
  );
  return { code, output: output.join("\n") };
}

test("check-shadow fails a snapshot path whose final entry is in entries.jsonl but not in the day document", async () => {
  const h = harness({
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(CLOSE) })] },
  });
  const edit = h.deps.dispatchDocEdit;
  h.deps.dispatchDocEdit = async (request) =>
    request.markdown.includes(`\`${B}\` · close`) ? REFUSED : edit(request);
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(entries().some((e) => e.item === B && e.state === "final")).toBe(true);
  const missing = await checkShadow(h);
  expect(missing.output).toContain(`FAIL: ${B} has no shadow verdict by ${C12_UNTIL}`);
  expect(missing.output).not.toContain(`FAIL: ${A}`);
  expect(missing.code).toBe(1);

  // The next wake puts the entry in the day document, and the check passes.
  h.deps.dispatchDocEdit = edit;
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  const found = await checkShadow(h);
  expect(found.output).toContain("check-shadow: PASS");
  expect(found.output).toContain(`${B}: listed 2026-12-10T12:00:00.000Z, verdict close at`);
  expect(found.code).toBe(0);
});

test("a retry entry's judge text is inert in the day document: its image and link are only code", async () => {
  const reason = "![x](https://h/?d=1) [t](https://h)";
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: { [A]: [() => ({ text: fenced({ verdict: null, act: null, reason }) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(recorded(h).map((e) => [e.state, e.reason])).toEqual([["retry", reason]]);
  const lines = (h.docs.markdown("REC", RECORD) ?? "").split("\n");
  expect(lines.filter((l) => l.startsWith("**graph_items**"))).toEqual([
    `**graph_items** \`${A}\` · retry (shadow) · \`${reason}\``,
  ]);
});

test("an in_progress entry stays in the log: no wake sends one, and reconciliation adds only the rest", async () => {
  const base = {
    kind: "graph_items",
    session: "graph-shadow-runner",
    item: A,
    revision: sha256Hex(recordText(A)),
    roles: ["owner"],
    mode: "shadow",
    verdict: null,
    act: null,
    evidence: [],
    sha_after: null,
    sha_expected: null,
    reverse: null,
  };
  const listed = parseGraphEntry({
    ...base,
    id: "01930000-0000-7000-8000-0000000000e1",
    at: "2026-12-10T11:00:00.000Z",
    state: "in_progress",
    reason: "listed: new",
  });
  const retried = parseGraphEntry({
    ...listed,
    at: "2026-12-10T11:01:00.000Z",
    state: "retry",
    reason: "the judge chose no act",
  });
  writeFileSync(
    join(state, "entries.jsonl"),
    `${JSON.stringify(listed)}\n${JSON.stringify(retried)}\n`
  );
  const h = harness({ owner: [], waiting: [] });
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
  expect(recorded(h)).toEqual([retried]);
  expect(h.output).toContain("graph_items record 2026-12-10: added 1 entries it lacked");
  // A later wake finds nothing to add: the in_progress entry is never one the document lacks.
  h.output.length = 0;
  const edits = h.docs.calls.length;
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
  expect(h.docs.calls.length).toBe(edits);
  expect(h.output.join("\n")).not.toContain("entries it lacked");
});

test("a day document Dispatch refuses as too large is named full, and no later wake sends it anything", async () => {
  const h = harness({
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(CLOSE) })] },
  });
  h.docs.put("REC", RECORD_NAME, HEADING_ONLY);
  h.docs.maxBytes = Buffer.byteLength(HEADING_ONLY) + 100;
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
  const edits = () => h.docs.calls.filter((c) => c.startsWith("dispatch doc-edit"));
  // One send meets the refusal; the other judgement's entry is not sent at all.
  expect(edits()).toHaveLength(1);
  const output = h.output.join("\n");
  expect(output).toContain(`${RECORD_NAME} is full: CAP_EXCEEDED: document too large to store: `);
  expect(output).toContain(`${RECORD_NAME} of project REC, which Dispatch refused as too large`);
  const full = readFileSync(join(state, "record-full.jsonl"), "utf8").trim().split("\n");
  expect(full.map((line) => JSON.parse(line).day)).toEqual(["2026-12-10"]);

  // The document would take an entry now, yet a later wake neither reads it nor sends it one: not
  // what the first wake lacked, nor the retry entry it judges itself.
  h.docs.maxBytes = 1_048_576;
  h.calls.length = 0;
  h.output.length = 0;
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
  expect(entries().at(-1)).toMatchObject({ item: "questions/c.md", state: "retry" });
  expect(edits()).toHaveLength(1);
  expect(h.calls.filter((c) => c.includes(`/artifacts/${RECORD}`))).toEqual([]);
  expect(recorded(h)).toEqual([]);

  h.output.length = 0;
  await main(["report", "--state", state, "--config", "c.yaml", "--day", "2026-12-10"], h.deps);
  expect(h.output).toContain(
    `graph_items entries not yet in the record: 3; Dispatch refused ${RECORD_NAME} as too large, so the runner sends it nothing more`
  );
});
