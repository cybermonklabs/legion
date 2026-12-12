import { beforeAll, expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { readFile } from "node:fs/promises";
import path from "node:path";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { blockSchemaRead } from "./block-schema";
import { type DispatchBlocks, ENVOY_MODULE } from "./dispatch-blocks";
import { REPEATED_QUERY_GLUE, repeatedQueryGlue } from "./dispatch-blocks-glue";
import {
  capturedAnswer,
  dispatchIssue,
  repositoryParser,
  send,
  servedParser,
} from "./dispatch-fixtures";
import { dispatchReplayStandIn } from "./dispatch-replay";
import { ReplayWrites } from "./replay-writes";
import { PARSER_BUILD, rowWithLimit } from "./test-limit";

const fresh = temporaryDirectories("skill-scenarios-repeated-query");
const at = "2026-01-01T00:00:00Z";
const actor = { kind: "session", id: "ses-owner" };
const olderCommit = "36267ca7f326fe9dc622d65c27a76e24c028df27";
const listRoute =
  "/api/v1/reference-targets?ref=dispatch%3A%2F%2FDEMO-21&ref=dispatch%3A%2F%2FDEMO-30";
let repository: DispatchBlocks;
beforeAll(
  ...rowWithLimit(() => {
    repository = repositoryParser();
  }, PARSER_BUILD)
);

const repeated = { status: 400, body: { code: "INVALID_QUERY" } };

/** The real replay entry point with a captured issue and list read, plus a key for one filing. */
async function standIn(build: DispatchBlocks, answered = true) {
  const reads = [
    blockSchemaRead(build.embeddedSchema()),
    capturedAnswer("/api/v1/issues/DEMO-21", dispatchIssue("DEMO-21", null, { created_at: at })),
    capturedAnswer(listRoute, []),
  ];
  const writes = new ReplayWrites(reads, { at, filed: ["DEMO-30"] }, build);
  const directory = fresh();
  const server = await dispatchReplayStandIn(directory, {
    at,
    reads,
    withheld: [],
    session: "ses-owner",
    issueReadCounts: true,
    ...(answered ? { writes } : {}),
    onFault(fault) {
      throw new Error(fault.fault);
    },
  });
  const get = async (route: string) => {
    const answer = await fetch(new URL(route, server.url));
    return { status: answer.status, body: (await answer.json()) as unknown };
  };
  return { writes, directory, server, get };
}

// Calls the real selected Go adapter for both legacy shapes and decoded routes, then sends a
// declared-list repeat through the stand-in. Unknown keys must not become implicit lists.
test("[repeat-query] mounted legacy and decoded lists still repeat, and scalar or undeclared repeats are refused", async () => {
  const { writes, server, get } = await standIn(repository);
  try {
    const parser = writes.memory.parser();
    // The v2 row mounts with columns=true and no OfINFRA979; its referenceTargetsV2Query.Ref
    // is []string, so apiRoute.decoded() selects the real decoder's list declaration.
    for (const route of [listRoute, listRoute.replace("/v1/", "/v2/")]) {
      expect(parser.repeatedQuery("GET", route)).toBeUndefined();
      expect(parser.repeatedQuery("GET", `${route}&extra=a&extra=b`)).toMatchObject(repeated);
    }
    expect(await get(listRoute)).toEqual({ status: 200, body: [] });
    expect(await get(`${listRoute}&extra=a&extra=b`)).toMatchObject(repeated);
    const text = "/api/v1/artifacts/art-21/text?blocks=true&blocks=false";
    expect(parser.repeatedQuery("HEAD", text)).toMatchObject(repeated);
    expect(parser.repeatedQuery("POST", text)).toBeUndefined();
    expect(
      parser.repeatedQuery("GET", "/api/v1/issues/DEMO%2F21/asks?%73tate=open&state=answered")
    ).toMatchObject(repeated);
    // The mounted /asks/open route wins over /asks/{id}; both leave unknown repeats scalar.
    expect(parser.repeatedQuery("GET", "/api/v1/asks/open?z=1&z=2&a=1&a=2")).toMatchObject(
      repeated
    );
    const head = await fetch(new URL(text, server.url), { method: "HEAD" });
    expect(head.status).toBe(400);
    expect(await head.text()).toBe("");
  } finally {
    await server.stop(true);
  }
});

// An invalid first value would be refused by the field-specific helpers. The route layer must
// instead report the repeat before those helpers, including the replay's issue-count helper.
test("[repeat-query] the generic refusal precedes ask, event and referenced_by_count readers", async () => {
  const { writes, directory, server, get } = await standIn(repository);
  try {
    expect(
      (await send(writes, "POST", "/api/v1/issues", { project: "DEMO", title: "A child", actor }))
        .status
    ).toBe(201);
    const child = "/api/v1/issues/DEMO-30";
    expect(await get(`${child}/asks?state=open`)).toEqual({ status: 200, body: [] });
    expect(await get(`${child}/events?after=0&limit=10`)).toEqual({ status: 200, body: [] });
    expect(await get(`${child}/asks?state=invalid`)).toMatchObject({
      status: 400,
      body: { code: "INVALID_ASK_STATE" },
    });
    expect(await get(`${child}/asks?%73tate=invalid&state=open`)).toMatchObject(repeated);
    expect(await get(`${child}/events?after=-1&after=0`)).toMatchObject(repeated);
    expect(
      await get("/api/v1/issues/DEMO-21?referenced_by_count=invalid&referenced_by_count=none")
    ).toMatchObject(repeated);
    expect(await get("/api/v1/issues/DEMO-21?referenced_by_count=invalid")).toMatchObject({
      status: 400,
      body: { code: "INVALID_QUERY" },
    });
    const logged = (await readFile(path.join(directory, "dispatch-reads.jsonl"), "utf8"))
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line) as { path: string; status: number; captured: boolean });
    const repeats = logged.filter(
      (line) => line.path.includes("&state=") || line.path.includes("&after=")
    );
    expect(repeats.map(({ status, captured }) => ({ status, captured }))).toEqual([
      { status: 400, captured: true },
      { status: 400, captured: true },
    ]);
    // The policy's refusal reads no captured document, which `from: "parser"` counts
    // (owner-cases-score.ts capturedBlockReads), so its line carries no `from` at all.
    for (const line of repeats) expect(line).not.toHaveProperty("from");
  } finally {
    await server.stop(true);
  }
});

test("[repeat-query] path and cut rules still precede the policy and unmatched reads stay uncaptured", async () => {
  const { server, get } = await standIn(repository);
  try {
    const route = "/api/v1/artifacts/art-21/text?blocks=true&blocks=false";
    for (const cut of ["as_of=2025-01-01T00%3A00%3A00Z", "as_of=bad", "as_of=bad&as_of=bad"])
      expect(await get(`${route}&${cut}`)).toMatchObject({
        status: 404,
        body: { code: "REBUILD_NOT_CAPTURED" },
      });
    const atCut = await fetch(new URL(`${route}&as_of=${encodeURIComponent(at)}`, server.url));
    expect({ status: atCut.status, body: (await atCut.json()) as unknown }).toMatchObject(repeated);
    expect(atCut.headers.get(DISPATCH_AS_OF_HEADER)).toBeNull();
    const malformed = await fetch(new URL("/api/v1/issues/DEMO%xx?x=1&x=2", server.url));
    expect(malformed.status).toBe(400);
    expect(malformed.headers.get("content-type")).toBe("text/plain; charset=utf-8");
    expect(await get("/api/v1/not-a-mounted-route?x=1&x=2")).toMatchObject({
      status: 404,
      body: { code: "REBUILD_NOT_CAPTURED" },
    });
    expect(await get("/api/v1/issues/DEMO-99")).toMatchObject({
      status: 404,
      body: { code: "REBUILD_NOT_CAPTURED" },
    });
  } finally {
    await server.stop(true);
  }
  const capturedOnly = await standIn(repository, false);
  try {
    // A replay with no answered writes has no parser-backed query policy.
    expect(
      await capturedOnly.get("/api/v1/issues/DEMO-21?referenced_by_count=none&extra=1&extra=2")
    ).toMatchObject({ status: 404, body: { code: "REBUILD_NOT_CAPTURED" } });
  } finally {
    await capturedOnly.server.stop(true);
  }
});

test(
  "[repeat-query] an older undeclared policy retains ask and event first-value behavior",
  ...rowWithLimit(async () => {
    const build = servedParser(olderCommit, fresh());
    const { writes, server, get } = await standIn(build);
    try {
      expect(
        writes.memory
          .parser()
          .repeatedQuery("GET", "/api/v1/artifacts/art-21/text?blocks=true&blocks=false")
      ).toBeUndefined();
      expect(
        (await send(writes, "POST", "/api/v1/issues", { project: "DEMO", title: "A child", actor }))
          .status
      ).toBe(201);
      expect(await get("/api/v1/issues/DEMO-30/asks?state=open&state=invalid")).toEqual({
        status: 200,
        body: [],
      });
      expect(await get("/api/v1/issues/DEMO-30/events?after=0&after=-1")).toEqual({
        status: 200,
        body: [],
      });
    } finally {
      await server.stop(true);
    }
  }, PARSER_BUILD)
);

// Selection reads declarations, never comments, string literals or test-only Go files. A new
// signature or two declarations must fail loudly instead of selecting the historical no-op.
test("[repeat-query] glue selection refuses unsupported or ambiguous middleware signatures", () => {
  const { declared, undeclared } = REPEATED_QUERY_GLUE.forms;
  expect(repeatedQueryGlue(ENVOY_MODULE, repository.commit)).toBe(declared.source);
  const module = fresh();
  const api = path.join(module, "internal/dispatch/api");
  mkdirSync(api, { recursive: true });
  const signature =
    "func (s *server) refuseRepeatedQueryKeys(route apiRoute, decoder *v2Decoder, handler http.HandlerFunc) http.HandlerFunc";
  const source = path.join(api, "server.go");
  writeFileSync(path.join(api, "server_test.go"), `package api\n${signature} { return handler }\n`);
  writeFileSync(source, `package api\n// ${signature}\nvar example = \`${signature}\`\n`);
  expect(repeatedQueryGlue(module, olderCommit)).toBe(undeclared.source);
  const other =
    "func (s *server) refuseRepeatedQueryKeys(route apiRoute, handler http.HandlerFunc) http.HandlerFunc";
  writeFileSync(source, `package api\n${other} { return handler }\n`);
  expect(() => repeatedQueryGlue(module, olderCommit)).toThrow(other);
  const unnamed = signature.replace("(s *server)", "(*server)");
  writeFileSync(source, `package api\n${unnamed} { return handler }\n`);
  expect(() => repeatedQueryGlue(module, olderCommit)).toThrow(unnamed);
  writeFileSync(source, `package api\n${signature} { return handler }\n`);
  expect(repeatedQueryGlue(module, olderCommit)).toBe(declared.source);
  writeFileSync(path.join(api, "other.go"), `package api\n${signature} { return handler }\n`);
  expect(() => repeatedQueryGlue(module, olderCommit)).toThrow(signature);
});
