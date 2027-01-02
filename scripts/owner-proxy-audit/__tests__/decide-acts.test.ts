import { expect, test } from "bun:test";
import { dispatchApiAnswer } from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import { asObject } from "../../../skills/owner-proxy/scripts/lib/json.ts";
import { sha256Hex } from "../../owner-proxy/graph/frontmatter.ts";
import {
  ASK,
  ASK2,
  auditHarness,
  B0,
  DECIDE,
  DECIDE_ASK,
  DECIDE_CLOSE,
  E2,
  E3,
  entry,
  OWN_ASK,
  QUESTION,
  S2,
} from "./fixtures/graph-items-audit.ts";

const { run, decideArgs, recordArgs, allReads } = auditHarness();

const EARLIER_ASK = {
  ...OWN_ASK,
  id: "019a0000-0000-7000-8000-00000000a5c1",
  question: "Renew the contract?\n\nOwner proxy graph item: questions/b.md",
};
const OTHER_ASKS = Array.from({ length: 200 }, (_, index) => ({
  ...OWN_ASK,
  id: `019a0000-0000-7000-8000-${String(index).padStart(12, "0")}`,
  question: "An unrelated question.\n\nOwner proxy graph item: questions/other.md",
}));
const PRESENT = "2026-12-10T12:00:00Z";

function askQueries(calls: string[]) {
  const prefix = "GET /api/v2/asks?";
  return calls
    .filter((call) => call.startsWith(prefix))
    .map((call) => Object.fromEntries(new URLSearchParams(call.slice(prefix.length))));
}

test("check-decide fails on an ask with two marker lines", async () => {
  const twice = entry({
    ...DECIDE_ASK,
    act: { ...ASK, question: `${QUESTION}\nOwner proxy graph item: questions/b.md` },
  });
  const records = [...DECIDE.filter((e) => e !== DECIDE_ASK), twice];
  const r = await run(decideArgs(allReads()), { records });
  expect(r.output).toContain(
    `FAIL: ask entry ${E2} on questions/b.md: its question has 2 marker lines, not one`
  );
  expect(r.code).toBe(1);
});

test("check-decide fails on an ask made while another ask on the record was open", async () => {
  const r = await run(decideArgs(allReads()), { asks: [EARLIER_ASK, OWN_ASK], records: DECIDE });
  expect(r.output).toContain(
    `FAIL: ask entry ${E2} on questions/b.md: ask ${EARLIER_ASK.id} on the same record was open when it was made`
  );
  expect(askQueries(r.calls)).toContainEqual({
    project: "REC",
    state: "open",
    sort: "created_at",
    limit: "200",
    offset: "0",
    as_of: DECIDE_ASK.at,
  });
  expect(r.code).toBe(1);
});

test("check-decide is unknown when the asks open as of an ask entry lack its own ask", async () => {
  const r = await run(decideArgs(allReads()), { asks: [], records: DECIDE });
  const gap = r.output
    .split("\n")
    .find((line) => line.startsWith(`UNKNOWN: ask entry ${E2} on questions/b.md: `));
  expect(gap).toContain(`REC as of ${DECIDE_ASK.at}`);
  expect(gap).toContain(`its own ask ${ASK2}`);
  expect(r.code).toBe(2);
});

test("check-decide finds the entry's own ask on the second historical page", async () => {
  const r = await run(decideArgs(allReads()), {
    asks: [...OTHER_ASKS, OWN_ASK],
    records: DECIDE,
  });

  expect(r.output).toContain("check-decide: PASS");
  expect(r.code).toBe(0);
  expect(askQueries(r.calls).map((query) => [query.offset, Date.parse(query.as_of ?? "")])).toEqual(
    [
      ["0", Date.parse(DECIDE_ASK.at)],
      ["200", Date.parse(DECIDE_ASK.at)],
    ]
  );
}, 5_000);

for (const { field, notice } of [
  { field: "revision", notice: "the revision of each ask's parts" },
  { field: "recipient", notice: "the person an ask waits on by its project's default" },
]) {
  test(`check-decide can judge the historical ask when Dispatch leaves out its ${field}`, async () => {
    const { waiting_on_person: _, ...ask } = OWN_ASK;
    const r = await run(decideArgs(allReads()), {
      asks: [OWN_ASK],
      records: DECIDE,
      askPage: (page) =>
        dispatchApiAnswer(
          0,
          JSON.stringify({ ...page, items: [ask] }),
          `Left out at ${page.as_of}: ${notice}\n`
        ),
    });
    expect(r.output).toContain("check-decide: PASS");
    expect(r.code).toBe(0);
  }, 5_000);
}

test("check-decide is unknown when the historical CLI notice names the question", async () => {
  const { question: _, ...withheld } = OWN_ASK;
  const r = await run(decideArgs(allReads()), {
    asks: [OWN_ASK],
    records: DECIDE,
    askPage: (page) =>
      dispatchApiAnswer(
        0,
        JSON.stringify({ ...page, items: [withheld] }),
        `Left out at ${page.as_of}: the question of each ask whose wording a restore changed\n`
      ),
  });
  expect(r.output).toContain("check-decide: UNKNOWN");
  expect(r.output).toMatch(/UNKNOWN:.*left out.*question/);
  expect(r.code).toBe(2);
}, 5_000);

test("check-decide discards the first page when one later row's question was withheld", async () => {
  const r = await run(decideArgs(allReads()), {
    asks: [EARLIER_ASK, ...OTHER_ASKS, OWN_ASK],
    records: DECIDE,
    askPage: (page) => {
      if (page.offset === 0) return { status: 200, body: page };
      const [raw, ...otherRows] = page.items;
      const first = asObject(raw);
      if (first === null) throw new Error("expected an ask on the second page");
      const { question: _, ...withheld } = first;
      return dispatchApiAnswer(
        0,
        JSON.stringify({ ...page, items: [withheld, ...otherRows] }),
        `Left out at ${page.as_of}: /items/0/question\n`
      );
    },
  });
  expect(r.output).toContain("check-decide: UNKNOWN");
  expect(r.output).toMatch(/UNKNOWN:.*left out.*question/);
  expect(r.output).not.toContain(EARLIER_ASK.id);
  expect(r.code).toBe(2);
}, 5_000);

test("check-decide is unknown when HTTP 200 gives the current asks for a past as_of", async () => {
  const r = await run(decideArgs(allReads()), {
    asks: [EARLIER_ASK, OWN_ASK],
    records: DECIDE,
    askPage: (page) => ({ status: 200, body: { ...page, as_of: PRESENT } }),
  });

  expect(r.output).toContain("check-decide: UNKNOWN");
  expect(r.output).not.toContain(EARLIER_ASK.id);
  expect(r.code).toBe(2);
  expect(askQueries(r.calls).map((query) => Date.parse(query.as_of ?? ""))).toEqual([
    Date.parse(DECIDE_ASK.at),
  ]);
}, 5_000);

test("check-decide is unknown when v2 refuses the as_of parameter", async () => {
  const r = await run(decideArgs(allReads()), {
    asks: [EARLIER_ASK, OWN_ASK],
    records: DECIDE,
    askPage: () => ({
      status: 400,
      body: {
        type: "about:blank",
        title: "Bad Request",
        status: 400,
        code: "QUERY_KEY_UNKNOWN",
        error: "unknown query parameter as_of",
        detail: "unknown query parameter as_of",
        key: "as_of",
        declared: ["project", "state", "sort", "limit", "offset"],
      },
    }),
  });

  expect(r.output).toContain("check-decide: UNKNOWN");
  expect(r.output).toMatch(/UNKNOWN:.*(?:400|QUERY_KEY_UNKNOWN)/);
  expect(r.output).not.toContain(EARLIER_ASK.id);
  expect(r.code).toBe(2);
  expect(askQueries(r.calls).map((query) => Date.parse(query.as_of ?? ""))).toEqual([
    Date.parse(DECIDE_ASK.at),
  ]);
}, 5_000);

for (const { reason, status } of [
  { reason: "returns HTTP 503", status: 503 },
  { reason: "acknowledges a different as_of", status: 200 },
]) {
  test(`check-decide discards first-page findings when the second page ${reason}`, async () => {
    const r = await run(decideArgs(allReads()), {
      asks: [EARLIER_ASK, OWN_ASK, ...OTHER_ASKS],
      records: DECIDE,
      askPage: (page) => {
        if (page.offset === 0) return { status: 200, body: page };
        if (status === 503) return { status, body: { code: "REQUEST_TIMEOUT", status } };
        return { status, body: { ...page, as_of: PRESENT } };
      },
    });

    expect(r.output).toContain("check-decide: UNKNOWN");
    expect(r.output).not.toContain(EARLIER_ASK.id);
    expect(r.code).toBe(2);
    const reads = askQueries(r.calls).map((query) => [query.offset, Date.parse(query.as_of ?? "")]);
    expect(reads).toEqual([
      ["0", Date.parse(DECIDE_ASK.at)],
      ["200", Date.parse(DECIDE_ASK.at)],
    ]);
  }, 5_000);
}

test("check-decide fails on a write act with no commit, and passes one that changed nothing", async () => {
  const lost = entry({
    id: E3,
    at: "2026-12-10T05:00:00.000Z",
    item: "questions/b.md",
    revision: sha256Hex(B0),
    mode: "decide",
    session: S2,
    state: "final",
    verdict: "link",
    act: { type: "link", urls: ["https://dispatch.example/issues/ACME-7"] },
    sha_after: sha256Hex(`${B0}x`),
  });
  const same = entry({
    ...lost,
    id: "019a0000-0000-7000-8000-000000000e04",
    sha_after: sha256Hex(B0),
  });
  const r = await run(decideArgs(allReads()), { records: [...DECIDE, lost, same] });
  expect(r.output).toContain(
    `FAIL: entry ${E3} on questions/b.md (2026-12-10T05:00:00.000Z) records a link write and no commit names it`
  );
  expect(r.output.match(/^FAIL: /gm)).toHaveLength(1);
  expect(r.code).toBe(1);
});

test("check-record fails on a decide write of the day that no commit names", async () => {
  const lost = entry({
    ...DECIDE_CLOSE,
    id: E3,
    at: "2026-12-10T05:00:00.000Z",
    item: "questions/b.md",
    revision: sha256Hex(B0),
    sha_after: sha256Hex(`${B0}x`),
  });
  const r = await run(recordArgs(), { records: [...DECIDE, lost] });
  expect(r.output).toContain(
    `FAIL: entry ${E3} on questions/b.md (2026-12-10T05:00:00.000Z) records a close write and no commit names it`
  );
  expect(r.code).toBe(1);
});
