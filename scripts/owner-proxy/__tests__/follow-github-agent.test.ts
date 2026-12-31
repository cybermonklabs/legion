import { expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const origin = "http://127.0.0.1:32111";
const endpoint = "repos/example/deploy/actions/jobs/55/rerun";
const agentSource = new URL(
  "../../../skills/owner-proxy/scripts/kinds/follow/github-agent.ts",
  import.meta.url
).pathname;

test.each([
  ["current", origin, "127.0.0.1:32111", true],
  ["mismatched", "http://127.0.0.1:32112", "github.com", false],
] as const)(
  "GitHub follow writer uses the same host as its %s attestation permits",
  async (_case, dispatchUrl, host, admitted) => {
    const scratch = mkdtempSync(join(tmpdir(), "follow-github-agent-"));
    try {
      const trace = join(scratch, "trace");
      writeFileSync(
        join(scratch, "gh"),
        `#!${process.execPath}
import { appendFileSync } from "node:fs";
const args = Bun.argv.slice(2);
const host = args[args.indexOf("--hostname") + 1];
if (args[0] !== "api" || process.env.GH_REPO !== "example/deploy") process.exit(91);
if (args.includes("graphql") && args.includes("owner=example") && args.includes("name=deploy")) {
  appendFileSync(${JSON.stringify(trace)}, JSON.stringify({ operation: "probe", host }) + "\\n");
  console.log(JSON.stringify({ data: { viewer: { login: "fixture-app[bot]" }, repository: { nameWithOwner: "example/deploy", viewerPermission: "WRITE" } } }));
} else if (args.includes("POST") && args.includes(${JSON.stringify(endpoint)})) {
  appendFileSync(${JSON.stringify(trace)}, JSON.stringify({ operation: "rerun", host }) + "\\n");
} else {
  process.exit(92);
}
`,
        { mode: 0o700 }
      );
      const child = Bun.spawn(
        [
          process.execPath,
          "-e",
          `
import { AgentGitHub } from ${JSON.stringify(agentSource)};
const agent = new AgentGitHub("example/deploy", "fixture-owner");
const writer = await agent.writer("actions");
const sent = writer && await agent.post("/actions/jobs/55/rerun").then(() => true, () => false);
console.log(JSON.stringify({ writer, sent }));
`,
        ],
        {
          env: {
            ...attestDispatchFixture(scratch, origin),
            DISPATCH_URL: dispatchUrl,
            XDG_STATE_HOME: scratch,
            PATH: `${scratch}:${process.env.PATH}`,
          },
          stdout: "pipe",
          stderr: "pipe",
        }
      );
      const [stdout, stderr, code] = await Promise.all([
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
        child.exited,
      ]);
      expect(code, stderr).toBe(0);
      expect(JSON.parse(stdout)).toEqual({ writer: "fixture-app[bot]", sent: admitted });
      expect(
        readFileSync(trace, "utf8")
          .trim()
          .split("\n")
          .map((line) => JSON.parse(line))
      ).toEqual([
        { operation: "probe", host },
        ...(admitted ? [{ operation: "rerun", host }] : []),
      ]);
    } finally {
      rmSync(scratch, { recursive: true });
    }
  }
);
