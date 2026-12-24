import { describe, expect, test } from "bun:test";
import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  assignArm,
  createVendorBaseTrial,
  parseTrialConfig,
  rootSessionOf,
  type TrialModel,
  type VendorBaseModule,
} from "./vendor-base-trial";

const dir = mkdtempSync(join(tmpdir(), "vendor-base-trial-"));
const configPath = join(dir, "trial.json");
const declared = {
  experiment: "vendor-base-test",
  startsAt: "2026-01-01T00:00:00Z",
  endsAt: "2026-02-01T00:00:00Z",
  arms: [
    { name: "current", weight: 1 },
    { name: "vendor", weight: 1 },
  ],
  vendorArm: "vendor",
  assignee: "person@example.com",
  module: "vendor-base.ts",
};
writeFileSync(configPath, JSON.stringify(declared));
writeFileSync(join(dir, "vendor-base.ts"), "");
const trialConfig = parseTrialConfig(JSON.stringify(declared), configPath);
const keyIn = (arm: string) => {
  for (let n = 1; n < 100; n++)
    if (assignArm(trialConfig, `EXAMPLE-${n}`) === arm) return `EXAMPLE-${n}`;
  throw new Error(`no key in ${arm}`);
};
const model: TrialModel = { provider: "anthropic", id: "claude-example" };
const vendor: VendorBaseModule = {
  VERSION: "v-test",
  vendorBase: (blocks) => ["VENDOR", ...blocks.slice(1)],
  vendorBasePayload: <T>(payload: T) => ({ ...(payload as object), replaced: true }) as T,
};
const trial = (assignee = "person@example.com", now = Date.parse("2026-01-15T00:00:00Z")) =>
  createVendorBaseTrial({
    configPath,
    now: () => now,
    assigneeOf: async () => assignee,
    importModule: async () => vendor,
  });

describe("parseTrialConfig", () => {
  test("resolves the module beside the trial file and refuses a vendor arm it does not declare", () => {
    expect(trialConfig.module).toBe(join(dir, "vendor-base.ts"));
    expect(() =>
      parseTrialConfig(JSON.stringify({ ...declared, vendorArm: "other" }), configPath)
    ).toThrow("vendorArm");
    expect(() =>
      parseTrialConfig(JSON.stringify({ ...declared, assignee: "" }), configPath)
    ).toThrow("assignee");
  });
});

describe("assignArm", () => {
  test("gives a key one arm every time and splits keys between the arms by weight", () => {
    expect(assignArm(trialConfig, "EXAMPLE-7")).toBe(assignArm(trialConfig, "EXAMPLE-7"));
    const vendorShare = Array.from({ length: 1000 }, (_, n) =>
      assignArm(trialConfig, `EXAMPLE-${n}`)
    ).filter((arm) => arm === "vendor").length;
    expect(vendorShare).toBeGreaterThan(420);
    expect(vendorShare).toBeLessThan(580);
  });
});

describe("createVendorBaseTrial", () => {
  test("in the vendor arm the module replaces the blocks and the payload, and its version is recorded", async () => {
    const issueKey = keyIn("vendor");
    const result = await trial().blocks({
      blocks: ["base", "context"],
      model,
      subagent: false,
      issueKey,
    });
    expect(result.blocks).toEqual(["VENDOR", "context"]);
    expect(result.exposure).toEqual({
      experiment: "vendor-base-test",
      arm: "vendor",
      issueKey,
      status: "applied",
      version: "v-test",
    });
    const payload: Record<string, unknown> = { a: 1 };
    expect(await trial().payload({ payload, model, subagent: true, issueKey })).toEqual({
      a: 1,
      replaced: true,
    });
  });

  test("in the control arm nothing changes and the exposure says control", async () => {
    const issueKey = keyIn("current");
    const result = await trial().blocks({ blocks: ["base"], model, subagent: false, issueKey });
    expect(result.blocks).toBeUndefined();
    expect(result.exposure.status).toBe("control");
    expect(
      await trial().payload({ payload: { a: 1 }, model, subagent: false, issueKey })
    ).toBeUndefined();
  });

  test("another person's issue, an issue-less session and a time outside the window are left out", async () => {
    const issueKey = keyIn("vendor");
    expect(
      (
        await trial("other@example.com").blocks({
          blocks: ["base"],
          model,
          subagent: false,
          issueKey,
        })
      ).exposure.status
    ).toBe("excluded");
    expect(
      (await trial().blocks({ blocks: ["base"], model, subagent: false })).exposure.status
    ).toBe("excluded");
    const late = trial("person@example.com", Date.parse("2026-03-01T00:00:00Z"));
    expect(
      (await late.blocks({ blocks: ["base"], model, subagent: false, issueKey })).exposure.status
    ).toBe("inactive");
  });

  test("without a trial file the trial is off", () => {
    expect(
      createVendorBaseTrial({
        configPath: undefined,
        now: Date.now,
        assigneeOf: async () => undefined,
        importModule: async () => vendor,
      }).enabled
    ).toBe(false);
  });
});

describe("rootSessionOf", () => {
  test("walks a subagent's parents to the top-level session", () => {
    const session = (id: string) => ({ sessionManager: { getSessionId: () => id } });
    const roster = [
      { id: "Main", kind: "main", session: session("root-session") },
      { id: "A", kind: "sub", parentId: "Main", session: session("child") },
      { id: "B", kind: "sub", parentId: "A", session: session("grandchild") },
    ];
    expect(rootSessionOf("grandchild", roster)).toBe("root-session");
    expect(rootSessionOf("unknown", roster)).toBeUndefined();
  });
});
