import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

const probe = join(import.meta.dir, "fixtures/t2-dispatch-claim.ts");

const kinds = ["approvals", "questions"] as const;
type Scenario = "bound" | "unreadable" | "transport" | "deadline";

async function runProbe(kind: (typeof kinds)[number], scenario: Scenario) {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-dispatch-claim-"));
  try {
    const model = join(directory, "model");
    await writeFile(model, '#!/bin/sh\n: > "$0.started"\nexit 1\n', { mode: 0o700 });
    const child = Bun.spawn([process.execPath, "--no-env-file", probe, kind, directory, scenario], {
      env: {
        PATH: process.env.PATH,
        LANG: "C.UTF-8",
        HOME: directory,
        TMPDIR: directory,
        XDG_STATE_HOME: directory,
        OWNER_PROXY_OMP: model,
      },
      stdout: "pipe",
      stderr: "pipe",
    });
    const [exit, out, err] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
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
  },
  60_000
);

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
  },
  60_000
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
  },
  60_000
);
