import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const reader = new URL(
  "../../../skills/owner-proxy/scripts/lib/judge-reader-tools.ts",
  import.meta.url
);
const ask = "00000000-0000-4000-8000-000000000001";
const current = "00000000-0000-4000-8000-000000000002";
const unavailable = "00000000-0000-4000-8000-000000000003";
const sibling = "00000000-0000-4000-8000-000000000004";
const malformed = "00000000-0000-4000-8000-000000000005";
const linked = "00000000-0000-4000-8000-000000000006";
const priorAsk = "00000000-0000-4000-8000-000000000007";
const cut = "2026-04-01T00:00:00.000Z";

const fakeDispatch = `#!${process.execPath}
const args = Bun.argv.slice(2);
const url = new URL(args[args.indexOf("--path") + 1], process.env.DISPATCH_URL);
if (args[0] !== "api" || url.searchParams.get("as_of") !== ${JSON.stringify(cut)}) process.exit(2);
const row = (id, snippet) => ({ kind: "comment", id, snippet });
if (url.pathname === "/api/v1/search") {
  console.log(JSON.stringify({ results: [
    row(${JSON.stringify(current)}, "current ask text"),
    row(${JSON.stringify(unavailable)}, "unverified snippet"),
    row(${JSON.stringify(sibling)}, "prior evidence"),
    row(${JSON.stringify(malformed)}, "unverified association"),
    row(${JSON.stringify(linked)}, "previous ask evidence"),
  ] }));
} else if (url.pathname === ${JSON.stringify(`/api/v1/comments/${current}`)}) {
  console.log(JSON.stringify({ comment: { id: ${JSON.stringify(current)}, ask_id: ${JSON.stringify(ask)} } }));
} else if (url.pathname === ${JSON.stringify(`/api/v1/comments/${sibling}`)}) {
  console.log(JSON.stringify({ comment: { id: ${JSON.stringify(sibling)}, ask_id: null } }));
} else if (url.pathname === ${JSON.stringify(`/api/v1/comments/${malformed}`)}) {
  console.log(JSON.stringify({ comment: { id: ${JSON.stringify(malformed)}, ask_id: "", body: "unverified detail" } }));
} else if (url.pathname === ${JSON.stringify(`/api/v1/comments/${linked}`)}) {
  console.log(JSON.stringify({ comment: { id: ${JSON.stringify(linked)}, ask_id: ${JSON.stringify(priorAsk)} } }));
} else {
  console.error("Dispatch unavailable");
  process.exitCode = 1;
}
`;

test("the decision reader reports unavailable comment provenance while redacting the current ask", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-reader-limit-"));
  try {
    await writeFile(join(directory, "dispatch"), fakeDispatch, { mode: 0o700 });
    const child = Bun.spawnSync(
      [
        process.execPath,
        "--eval",
        `
      import register from ${JSON.stringify(reader.href)};
      const tools = new Map();
      register({ on() {}, registerTool(tool) { tools.set(tool.name, tool); } });
      const tool = tools.get("decision_dispatch_read");
      const reply = await tool.execute("search", { path: "/api/v1/search?q=build" });
      const direct = await tool.execute("comment", { path: ${JSON.stringify(`/api/v1/comments/${malformed}`)} }).then(
        (result) => JSON.parse(result.content[0].text),
        (error) => ({ error: error.message })
      );
      console.log(JSON.stringify({ ...JSON.parse(reply.content[0].text), direct }));
    `,
      ],
      {
        env: {
          ...process.env,
          ...attestDispatchFixture(directory, "http://127.0.0.1:1"),
          PATH: `${directory}:${process.env.PATH}`,
          OWNER_PROXY_JUDGE_DIRECTORY: directory,
          OWNER_PROXY_READER_CHECKOUT: directory,
          OWNER_PROXY_READER_CUT: cut,
          OWNER_PROXY_READER_OWNER: "owner@example.com",
          OWNER_PROXY_READER_ASK: ask,
        },
      }
    );
    expect(child.exitCode, child.stderr.toString()).toBe(0);
    expect(JSON.parse(child.stdout.toString())).toEqual({
      results: [
        { withheld: true },
        { withheld: true, evidence_limit: expect.stringContaining("comment") },
        { kind: "comment", id: sibling, snippet: "prior evidence" },
        { withheld: true, evidence_limit: expect.stringContaining("comment") },
        { kind: "comment", id: linked, snippet: "previous ask evidence" },
      ],
      direct: { error: expect.stringContaining("Dispatch returned no matching comment") },
    });
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});
