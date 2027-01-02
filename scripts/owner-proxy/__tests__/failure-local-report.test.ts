import { expect, test } from "bun:test";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const reporter = new URL(
  "../../../skills/owner-proxy/scripts/lib/failure-report.ts",
  import.meta.url
).pathname;
const failure = {
  type: "source_unreadable",
  message: "Dispatch source returned 503.",
  at: "2026-12-29T20:19:24.226Z",
  key: "source-unreadable-fixture",
};

async function runReport(destination?: string, existingFile = false) {
  const directory = mkdtempSync(join(tmpdir(), "owner-proxy-local-report-"));
  try {
    const script = join(directory, "report.ts");
    const ledgerPath = join(directory, "ledger.md");
    const callsPath = join(directory, "external-calls");
    const statePath = join(directory, "state");
    const localPath = join(statePath, "legion", "owner-proxy", "reports.jsonl");
    if (existingFile) {
      mkdirSync(dirname(localPath), { recursive: true, mode: 0o700 });
      writeFileSync(localPath, "");
      chmodSync(localPath, 0o644);
    }
    for (const tool of ["dispatch", "envoy"]) {
      writeFileSync(
        join(directory, tool),
        `#!/bin/sh\nprintf '%s\\n' '${tool}' >> "$EXTERNAL_CALLS"\nexit 97\n`,
        { mode: 0o700 }
      );
    }
    writeFileSync(
      script,
      `import { report } from ${JSON.stringify(reporter)};
await report({
  owner: { email: "owner@example.com", github: "example-owner" },
  ledger: ${JSON.stringify(ledgerPath)},
  report_to: ${JSON.stringify(destination ?? `file:${localPath}`)},
}, ${JSON.stringify(failure)});
`
    );
    const child = Bun.spawn([process.execPath, script], {
      cwd: directory,
      env: {
        PATH: `${directory}:${process.env.PATH}`,
        EXTERNAL_CALLS: callsPath,
        OMP_SESSION_ID: "00000000-0000-0000-0000-000000000001",
        DISPATCH_URL: "https://dispatch.example.invalid",
        XDG_STATE_HOME: statePath,
      },
      stdout: "pipe",
      stderr: "pipe",
    });
    const [code, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()]);
    expect(code, stderr).toBe(0);
    expect(existsSync(callsPath)).toBe(false);
    expect(statSync(localPath).mode & 0o777).toBe(0o600);
    const lines = readFileSync(localPath, "utf8").trimEnd().split("\n");
    const records = (await openLedger(ledgerPath).readDays()).filter(
      ({ type }) => type === "report"
    );
    expect(records).toMatchObject([
      {
        failure_key: failure.key,
        owner_delivered: false,
        delivery_route: "local",
        delivery_pending: [],
      },
    ]);
    return lines.map((line) => JSON.parse(line));
  } finally {
    rmSync(directory, { recursive: true });
  }
}

test("an explicit file destination receives the report without invoking a sender", async () => {
  const rows = await runReport();
  expect(rows).toMatchObject([{ type: "report", failure }]);
});

test("a live report destination is refused after the private report is written", async () => {
  const destination = "dispatch://SRCTEST-99";
  const rows = await runReport(destination);
  expect(rows).toMatchObject([
    { type: "report", failure, destination },
    { type: "destination_refused", failure_key: failure.key, destination },
  ]);
});

test("an existing report file becomes private before receiving another report", async () => {
  const rows = await runReport(undefined, true);
  expect(rows).toMatchObject([{ type: "report", failure }]);
});
