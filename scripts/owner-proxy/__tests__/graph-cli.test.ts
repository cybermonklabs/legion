import { expect, test } from "bun:test";
import { sha256Hex } from "../graph/frontmatter.ts";
import { reversalFault } from "../graph/judging.ts";
import { AFTER, ASK, cli, fakeCtx, front, OTHER, RECORD } from "./fixtures/graph-cli.ts";
import { entry } from "./fixtures/graph-kind.ts";

const H = sha256Hex(RECORD);
const writeArgs = [
  "write",
  "--path",
  "q/a.md",
  "--expect-sha256",
  H,
  "--entry",
  "e1",
  "--status",
  "answered",
  "--note",
  "n",
];
const unknownEntry = (over: Record<string, unknown> = {}) =>
  entry({ id: "e1", item: "q/a.md", state: "unknown", sha_expected: sha256Hex(AFTER), ...over });

test("read answers the record's hash, its facts and the ask marker", async () => {
  const r = await cli(["read", "--path", "q/a.md"], fakeCtx({ "q/a.md": RECORD }));
  expect(r).toMatchObject({
    code: 0,
    json: { sha256: H, ask_line: "Owner proxy graph item: q/a.md" },
  });
  expect(r.json.github).toEqual(["acme/app#4"]);
});

test("write binds to the judged hash and reads it back", async () => {
  const ctx = fakeCtx({ "q/a.md": RECORD });
  const r = await cli(writeArgs, ctx);
  expect(r).toMatchObject({ code: 0, json: { result: "written", sha_before: H } });
  expect(r.json.sha_after).toBe(r.json.sha_expected);
  expect(ctx.puts[0]).toMatchObject({
    args: ["--json", "record", "put", "q/a.md", "-", "--expect-sha256", H],
    session: "owner-proxy.graph_items.e1",
  });
  expect(r.json.reverse).toBe(
    `graph.ts reverse --path q/a.md --expect-sha256 ${r.json.sha_after} --entry e1 --status open`
  );
});

test("write puts a covering ask's dispatch reference in tracked_by, and a second write of it changes nothing", async () => {
  const ctx = fakeCtx({ "q/a.md": RECORD });
  const first = await cli(
    [
      "write",
      "--path",
      "q/a.md",
      "--expect-sha256",
      H,
      "--entry",
      "e1",
      "--tracked-by",
      ASK,
      "--tracked-by",
      "https://github.com/acme/app/pull/1",
      "--note",
      "n",
    ],
    ctx
  );
  expect(first).toMatchObject({ code: 0, json: { result: "written" } });
  expect(front(ctx.text("q/a.md")).tracked_by).toEqual([
    ...(front(RECORD).tracked_by as string[]),
    ASK,
    "https://github.com/acme/app/pull/1",
  ]);
  expect(first.json.reverse).toBe(
    `graph.ts reverse --path q/a.md --expect-sha256 ${first.json.sha_after} --entry e1 --remove-tracked-by ${ASK} --remove-tracked-by https://github.com/acme/app/pull/1`
  );
  const second = await cli(
    [
      "write",
      "--path",
      "q/a.md",
      "--expect-sha256",
      first.json.sha_after as string,
      "--entry",
      "e2",
      "--tracked-by",
      ASK,
    ],
    ctx
  );
  expect(second).toMatchObject({
    code: 0,
    json: { result: "unchanged", sha_after: first.json.sha_after },
  });
  expect(ctx.puts).toHaveLength(1);
});

test("write reports stale and writes nothing", async () => {
  const ctx = fakeCtx({ "q/a.md": RECORD });
  const r = await cli(
    [
      "write",
      "--path",
      "q/a.md",
      "--expect-sha256",
      "0".repeat(64),
      "--entry",
      "e1",
      "--status",
      "answered",
      "--note",
      "n",
    ],
    ctx
  );
  expect(r).toMatchObject({ code: 3, json: { result: "stale" } });
  expect(ctx.puts).toEqual([]);
});

test("a server stale_record answer is stale", async () => {
  const r = await cli(
    writeArgs,
    fakeCtx(
      { "q/a.md": RECORD },
      {
        put: {
          code: 1,
          stdout:
            '{"version":1,"command":"record put","error":{"message":"stale_record: q/a.md changed since the writer read it"}}',
        },
      }
    )
  );
  expect(r).toMatchObject({ code: 3, json: { result: "stale" } });
});

test("a refused put answers its findings", async () => {
  const r = await cli(
    writeArgs,
    fakeCtx(
      { "q/a.md": RECORD },
      {
        put: { code: 1, stdout: '{"error":{"message":"invalid","findings":["tier is required"]}}' },
      }
    )
  );
  expect(r).toMatchObject({ code: 4, json: { result: "refused" } });
  expect(r.json.findings).toEqual(["tier is required"]);
});

test("a lost put whose read-back shows a third text is unknown, with the hash it should have", async () => {
  const r = await cli(
    writeArgs,
    fakeCtx({ "q/a.md": RECORD }, { put: { timedOut: true }, showAfter: OTHER })
  );
  expect(r).toMatchObject({ code: 6, json: { result: "unknown" } });
  expect(r.json.sha_expected).toMatch(/^[0-9a-f]{64}$/);
});

test("a lost put whose read-back shows the judged text is not written", async () => {
  const r = await cli(
    writeArgs,
    fakeCtx({ "q/a.md": RECORD }, { put: { timedOut: true }, showAfter: RECORD })
  );
  expect(r).toMatchObject({ code: 5, json: { result: "not_written" } });
});

test("reverse undoes the status and notes the owner's word", async () => {
  const ctx = fakeCtx({ "q/a.md": AFTER });
  const r = await cli(
    [
      "reverse",
      "--path",
      "q/a.md",
      "--expect-sha256",
      sha256Hex(AFTER),
      "--entry",
      "e1",
      "--status",
      "open",
    ],
    ctx
  );
  expect(r).toMatchObject({ code: 0, json: { result: "written" } });
  expect(front(ctx.text("q/a.md")).status).toBe("open");
  expect(reversalFault(entry({ id: "e1" }), ctx.text("q/a.md"))).toBeNull();
});

test("settle-unknown confirms a write that landed and requeues one that did not", async () => {
  const landed = await cli(
    ["settle-unknown", "--entry", "e1"],
    fakeCtx({ "q/a.md": AFTER }, {}, { entries: [unknownEntry()] })
  );
  expect(landed).toMatchObject({ code: 0, json: { result: "confirmed" } });
  expect(landed.appended[0]).toMatchObject({
    id: "e1",
    state: "final",
    sha_after: sha256Hex(AFTER),
  });
  const lost = await cli(
    ["settle-unknown", "--entry", "e1"],
    fakeCtx({ "q/a.md": RECORD }, {}, { entries: [unknownEntry()] })
  );
  expect(lost).toMatchObject({ code: 0, json: { result: "requeued" } });
  expect(lost.appended[0]).toMatchObject({ id: "e1", state: "retry" });
  expect(lost.puts).toEqual([]);
});

test("settle-unknown refuses an entry that is not unknown", async () => {
  const ctx = fakeCtx(
    { "q/a.md": RECORD },
    {},
    {
      entries: [
        entry({
          id: "e1",
          item: "q/a.md",
          state: "final",
          sha_after: H,
          verdict: "link",
          act: { type: "link", urls: ["https://dispatch.example/issues/ACME-3"] },
          reason: "ACME-3 tracks it.",
        }),
      ],
    }
  );
  expect(await cli(["settle-unknown", "--entry", "e1"], ctx)).toMatchObject({ code: 2 });
  expect(ctx.appended).toEqual([]);
});
