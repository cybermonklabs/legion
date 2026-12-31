import { expect, test } from "bun:test";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const parent = "00000000-0000-0000-0000-000000000001";
const worker = "00000000-0000-0000-0000-000000000002";

test.each([false, true])(
  "a malformed config stops across processes (first notice fails: %s)",
  (failNotice) => {
    const directory = mkdtempSync(join(tmpdir(), "proxy-lifecycle-"));
    const configPath = join(directory, "owner-proxy.yaml");
    const ledger = join(directory, "ledger.md");
    const config = JSON.stringify({
      owner: { email: "owner@example.com", github: "example-owner" },
      model: "example-model",
      ledger,
      report_to: "dispatch://ALERTS-91",
      kinds: { approvals: "off", questions: "off", code_owner_reviews: "off", deployments: "off" },
    });
    try {
      const dispatchLog = join(directory, "dispatch.log");
      writeFileSync(
        join(directory, "dispatch"),
        `#!${process.execPath}
import { appendFileSync, existsSync } from "node:fs";
const args = Bun.argv.slice(2);
const option = (name) => args.includes(name) ? args[args.indexOf(name) + 1] : undefined;
const path = option("--path");
const method = option("--method") ?? "GET";
if (args[0] !== "api" || path !== "/api/v1/issues/ALERTS-91/comments") throw new Error("Unexpected report request");
const log = process.env.PROXY_FIXTURE_dispatch;
const lost = process.env.PROXY_FAIL_FIRST_NOTICE === "1" && !existsSync(log);
const key = option("--idempotency-key");
const body = method === "POST" ? JSON.parse(await Bun.stdin.text()) : undefined;
appendFileSync(log, JSON.stringify({ method, path, key, body }) + "\\n");
if (method === "GET") {
  console.log("[]");
} else if (lost) {
  console.error("fixture lost the first response");
  process.exitCode = 1;
} else {
  console.log(JSON.stringify({
    status: "created",
    receipt: {
      id: "fixture-comment",
      issue_key: "ALERTS-91",
      artifact_id: null,
      body: body.body,
      author: { ...body.actor, proven: true },
    },
  }));
}
`,
        { mode: 0o700 }
      );
      writeFileSync(
        join(directory, "envoy"),
        '#!/bin/sh\nprintf called >> "$PROXY_FIXTURE_envoy"\n',
        {
          mode: 0o700,
        }
      );
      function call(action: string, session: string = parent) {
        const result = Bun.spawnSync([process.execPath, cli, action, "--config", configPath], {
          env: {
            ...process.env,
            OMP_SESSION_ID: session,
            PATH: `${directory}:${process.env.PATH}`,
            XDG_STATE_HOME: directory,
            ...attestDispatchFixture(directory, "http://127.0.0.1:32587"),
            PROXY_FIXTURE_dispatch: dispatchLog,
            PROXY_FIXTURE_envoy: join(directory, "envoy.log"),
            PROXY_FAIL_FIRST_NOTICE: failNotice ? "1" : "0",
          },
        });
        if (result.exitCode !== 0)
          throw new Error(result.stderr.toString() || result.stdout.toString());
        return JSON.parse(result.stdout.toString());
      }
      writeFileSync(configPath, config);
      expect(call("start")).toMatchObject({ role: "owner-proxy-example-owner", grants: [] });
      writeFileSync(configPath, "owner: [\n");
      expect(call("wake", worker)).toMatchObject({
        stopped: true,
        error: expect.stringContaining("invalid YAML"),
      });
      const saved = readFileSync(ledger, "utf8");
      if (failNotice) {
        expect(saved).toContain('"delivery_pending":["owner"]');
        expect(saved).toContain('"owner_delivered":false');
        expect(
          readFileSync(dispatchLog, "utf8")
            .trimEnd()
            .split("\n")
            .map((line) => JSON.parse(line).method)
        ).toEqual(["POST", "GET"]);
      }
      expect(call("wake", worker)).toMatchObject({ stopped: true });
      const delivered = readFileSync(dispatchLog, "utf8");
      expect(call("wake", worker)).toMatchObject({ stopped: true });
      expect(readFileSync(dispatchLog, "utf8")).toBe(delivered);
      const posts = delivered
        .trimEnd()
        .split("\n")
        .map((line) => JSON.parse(line))
        .filter(({ method }) => method === "POST");
      expect(posts).toHaveLength(failNotice ? 2 : 1);
      expect(posts[0]).toMatchObject({
        path: "/api/v1/issues/ALERTS-91/comments",
        key: expect.stringMatching(/^owner-proxy:[a-f0-9]{64}$/),
        body: {
          body: expect.stringContaining("invalid YAML"),
          actor: { kind: "session", id: worker },
        },
      });
      if (failNotice) expect(posts[1]).toEqual(posts[0]);
      expect(existsSync(join(directory, "envoy.log"))).toBe(false);
      const local = readFileSync(join(directory, "legion", "owner-proxy", "reports.jsonl"), "utf8");
      expect(
        local
          .trimEnd()
          .split("\n")
          .map((line) => JSON.parse(line))
      ).toMatchObject([
        { type: "report", failure: { type: "config_error" }, destination: "dispatch://ALERTS-91" },
      ]);
      writeFileSync(configPath, config);
      expect(call("status")).toMatchObject({ active: false, stopped: true, draining: false });
      expect(call("wake")).toMatchObject({ stopped: true, wake: null, work: [] });
      expect(readFileSync(dispatchLog, "utf8")).toBe(delivered);
      expect(call("start")).toMatchObject({ role: "owner-proxy-example-owner" });
      expect(call("status")).toMatchObject({ active: true, stopped: false });
    } finally {
      rmSync(directory, { recursive: true, force: true });
    }
  },
  90_000
);
