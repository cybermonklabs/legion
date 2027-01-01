import { expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

const skill = new URL("../../../skills/owner-proxy", import.meta.url);
const probe = new URL("./fixtures/cold-process-ledger.ts", import.meta.url);

test("a fresh judge accepts the mixed ledger and diagnoses each corrupted row", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-switch-receipt-"));
  try {
    const receipt = join(directory, "receipt.json");
    await Bun.write(
      receipt,
      JSON.stringify({
        id: "01MB595JTEV823AGNF89K4A1V7",
        at: "2026-12-31T05:29:07.662Z",
        from: "/example/old.md",
        to: "/example/new.md",
        start_id: "01MB595EYR1Q1JFES28GJNKWRV",
        graph_records: "dispatch://GRAPH",
        report_route: { owner: { email: "owner@example.org", github: "example-owner" } },
        session: "00000000-0000-0000-0000-000000000001",
        actor: "00000000-0000-0000-0000-000000000001",
        kind: "proxy",
        type: "ledger_switch",
      })
    );
    const result = Bun.spawnSync(
      [process.execPath, probe.pathname, skill.pathname, "--judge-only", receipt],
      { env: { ...process.env, TMPDIR: directory }, stderr: "pipe", stdout: "pipe", timeout: 4_500 }
    );
    expect(result.exitCode, `${result.stdout.toString()}\n${result.stderr.toString()}`).toBe(0);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});
