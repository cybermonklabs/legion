import { expect, test } from "bun:test";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const downtimeTransport = new URL("./fixtures/downtime-transport.ts", import.meta.url).pathname;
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
      for (const tool of ["dispatch", "envoy"]) {
        writeFileSync(
          join(directory, tool),
          `#!/bin/sh
if [ "\${1:-}" = comment ] && [ "\${2:-}" = --issue ] && [ "\${3:-}" = ALERTS-92 ]; then
  cat >/dev/null
  exit 0
fi
log="$PROXY_FIXTURE_${tool}"
if [ "${tool}" = dispatch ] && [ "$PROXY_FAIL_FIRST_NOTICE" = 1 ] && [ ! -e "$log" ]; then
  printf '%s\\n' "fixture refused first comment" > "$log"
  exit 1
fi
printf '%s\\n' "$@" >> "$log"
cat >> "$log"
`,
          { mode: 0o700 }
        );
      }
      writeFileSync(
        join(directory, "agent-secrets"),
        `#!/bin/sh
case "$1" in
  DATADOG_HOST_INTAKE=DD_API_KEY) cat >/dev/null ;;
  *) exit 1 ;;
esac
`,
        { mode: 0o700 }
      );
      function call(action: string, session: string = parent) {
        const result = Bun.spawnSync(
          [process.execPath, "--preload", downtimeTransport, cli, action, "--config", configPath],
          {
            env: {
              ...process.env,
              OMP_SESSION_ID: session,
              PATH: `${directory}:${process.env.PATH}`,
              XDG_STATE_HOME: directory,
              ...attestDispatchFixture(directory, "http://127.0.0.1:32587"),
              OWNER_PROXY_DOWNTIME_ISSUE: "ALERTS-92",
              PROXY_FIXTURE_dispatch: join(directory, "dispatch.log"),
              PROXY_FIXTURE_envoy: join(directory, "envoy.log"),
              PROXY_FAIL_FIRST_NOTICE: failNotice ? "1" : "0",
            },
          }
        );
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
        expect(readFileSync(join(directory, "dispatch.log"), "utf8")).toBe(
          "fixture refused first comment\n"
        );
      }
      expect(call("wake", worker)).toMatchObject({ stopped: true });
      const delivered = readFileSync(join(directory, "dispatch.log"), "utf8");
      expect(call("wake", worker)).toMatchObject({ stopped: true });
      expect(readFileSync(join(directory, "dispatch.log"), "utf8")).toBe(delivered);
      expect(delivered.match(/^comment$/gm)).toEqual(["comment"]);
      expect(delivered).toContain("dispatch://ALERTS-91");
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
      expect(readFileSync(join(directory, "dispatch.log"), "utf8")).toBe(delivered);
      expect(call("start")).toMatchObject({ role: "owner-proxy-example-owner" });
      expect(call("status")).toMatchObject({ active: true, stopped: false });
    } finally {
      rmSync(directory, { recursive: true, force: true });
    }
  },
  30_000
);
