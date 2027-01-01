import { beforeEach, expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { markRow } from "@legion/test-fixtures/deadline";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { settled } from "@legion/test-fixtures/wait";

const probe = join(import.meta.dir, "fixtures/t2-dispatch-claim.ts");

beforeEach(markRow);

const kinds = ["approvals", "questions"] as const;
type Scenario =
  | "bound"
  | "unreadable"
  | "transport"
  | "deadline"
  | "owner-wait"
  | "resume-owner-wait"
  | "stale-owner-wait";

async function runProbe(kind: (typeof kinds)[number], scenario: Scenario) {
  const directory = await mkdtemp(join(memoryRoot(), "owner-proxy-dispatch-claim-"));
  try {
    const model = join(directory, "model");
    await writeFile(model, '#!/bin/sh\n: > "$0.started"\nexit 1\n', { mode: 0o700 });
    const child = Bun.spawn([process.execPath, "--no-env-file", probe, kind, directory, scenario], {
      cwd: directory,
      env: {
        PATH: "/usr/bin:/bin",
        LANG: "C.UTF-8",
        HOME: directory,
        TMPDIR: directory,
        XDG_STATE_HOME: directory,
        OWNER_PROXY_OMP: model,
      },
      stdout: "pipe",
      stderr: "pipe",
    });
    const [exit, out, err] = await settled(
      `the ${kind} ${scenario} claim probe to exit`,
      Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ])
    ).finally(async () => {
      if (child.exitCode === null) child.kill("SIGKILL");
      await child.exited;
    });
    expect(exit, err || out).toBe(0);
    expect(await Bun.file(`${model}.started`).exists()).toBe(false);
    const row = JSON.parse(out);
    expect(row).toMatchObject({ kind });
    console.log(out.trimEnd());
    return row;
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}

test.each([...kinds])(
  "a renewed %s request reaches the strict judge with both packets bound",
  async (kind) => {
    const row = await runProbe(kind, "bound");
    expect(row).toMatchObject({
      found: expect.any(String),
      claim: expect.any(String),
      judge: expect.any(String),
      refusedWithout: kind === "approvals" ? "request_seq" : "revision_arrived",
    });
    expect(row.claim).not.toBe(row.found);
  }
);

test.each(["owner-wait", "resume-owner-wait"] as const)(
  "the %s prelaunch hook records only the bound owner hold",
  async (scenario) => {
    expect(await runProbe("approvals", scenario)).toMatchObject({ ownerWait: expect.any(String) });
  }
);

test("a newer approval claim prevents a prelaunch owner hold", async () => {
  expect(await runProbe("approvals", "stale-owner-wait")).toMatchObject({ stale: true });
});

test.each([...kinds])(
  "a renewed %s request with unreadable dated wording reaches a final cannot_judge",
  async (kind) => {
    const row = await runProbe(kind, "unreadable");
    expect(row).toMatchObject({
      found: expect.any(String),
      claim: expect.any(String),
      judge: expect.any(String),
      verdict: expect.any(String),
    });
  }
);

test.each(["transport", "deadline"] as const)(
  "pre-claim %s evidence failures keep the first free time and reach a final cannot_judge",
  async (scenario) => {
    const row = await runProbe("questions", scenario);
    expect(row).toMatchObject({
      slotNotice: expect.any(String),
      verdict: expect.any(String),
      verdictNotice: expect.any(String),
    });
  }
);
