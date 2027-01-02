import assert from "node:assert/strict";
import { appendFileSync } from "node:fs";
import { installCommandFixture } from "./cli-transport.ts";

export function installSourceReportTransport() {
  const comments: {
    id: string;
    body: string;
    issue_key: string;
    artifact_id: null;
    author: unknown;
  }[] = [];
  installCommandFixture(([command, ...args], env, input) => {
    const [subcommand, option, path] = args;
    if (command === "agent-secrets") {
      if (subcommand === "self") return { stdout: '{"grants":[],"pending_requests":[]}' };
      if (subcommand === "EXAMPLE_DISPATCH=DISPATCH_TOKEN") {
        const target = args.at(-1);
        if (target === "/auth/whoami") return { stdout: '{"event_head":"0"}' };
        if (target?.startsWith("/api/v1/events/log?")) return { stdout: "[]" };
        if (target?.startsWith("/api/v1/inbox?")) {
          return env.FIXTURE_SOURCE === "healthy"
            ? { stdout: "[]" }
            : { code: 1, stderr: env.FIXTURE_SOURCE };
        }
      }
    }
    if (command === "envoy") return { stdout: env.OMP_SESSION_ID };
    if (
      command === "dispatch" &&
      subcommand === "api" &&
      option === "--path" &&
      path === "/api/v1/issues/FIXTURE-9/comments"
    ) {
      if (args[3] !== "--method") return { stdout: JSON.stringify(comments) };
      assert.equal(args[4], "POST");
      assert.equal(args[5], "--idempotency-key");
      assert.ok(args[6]);
      const posts = env.FIXTURE_POSTS;
      assert.ok(posts, "Missing source-report fixture posts file");
      const { body, actor } = JSON.parse(input);
      assert.deepEqual(actor, { kind: "session", id: env.OMP_SESSION_ID });
      appendFileSync(posts, `${body}\0`);
      const receipt = {
        id: `report-${comments.length + 1}`,
        body,
        issue_key: "FIXTURE-9",
        artifact_id: null,
        author: { ...actor, proven: true },
      };
      comments.push(receipt);
      return { stdout: JSON.stringify({ status: "created", receipt }) };
    }
    return {
      code: 2,
      stderr: `Unexpected source-report fixture command ${command} ${args.join(" ")}`,
    };
  });
}
