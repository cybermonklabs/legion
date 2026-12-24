import { beforeAll, describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { rootSessionOf, TrialPromptLineage } from "./arm-prompt-exposure";
import {
  assignArm,
  createVendorBaseTrial,
  parseTrialConfig,
  type TrialModel,
  type VendorBaseModule,
} from "./vendor-base-trial";

const dir = temporaryDirectory("vendor-base-trial");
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
beforeAll(() => {
  writeFileSync(configPath, JSON.stringify(declared));
  writeFileSync(join(dir, "vendor-base.ts"), "");
});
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
    assignees: new Map(),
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

  test("accepts one arm, which every key draws, and refuses none", () => {
    const one = parseTrialConfig(
      JSON.stringify({ ...declared, arms: [{ name: "vendor", weight: 1 }] }),
      configPath
    );
    for (let n = 0; n < 200; n++) expect(assignArm(one, `EXAMPLE-${n}`)).toBe("vendor");
    expect(() => parseTrialConfig(JSON.stringify({ ...declared, arms: [] }), configPath)).toThrow(
      "arms must list one or more arms"
    );
  });

  test("accepts a holdback end from startsAt to before endsAt and refuses one outside it", () => {
    const at = (holdbackEndsAt: unknown) =>
      parseTrialConfig(JSON.stringify({ ...declared, holdbackEndsAt }), configPath);
    expect(at("2026-01-15T00:00:00Z").holdbackEnd).toBe(Date.parse("2026-01-15T00:00:00Z"));
    expect(at(declared.startsAt).holdbackEnd).toBe(Date.parse(declared.startsAt));
    expect(trialConfig.holdbackEnd).toBeUndefined();
    // 2026 is a number: only the type check refuses it, because Date.parse reads "2026" as startsAt.
    for (const outside of ["2025-12-31T23:59:59Z", declared.endsAt, "next week", 2026])
      expect(() => at(outside)).toThrow("holdbackEndsAt");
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

  // The daemon's mode: hash test values (packages/daemon/internal/experiment/hash_test.go).
  test("draws the arms the daemon's GrowthBook v2 bucketing draws", () => {
    const declare = (arms: readonly { name: string; weight: number }[]) =>
      parseTrialConfig(
        JSON.stringify({ ...declared, experiment: "live-v1", arms, vendorArm: arms[0]?.name }),
        configPath
      );
    const weighted = declare([
      { name: "current", weight: 3 },
      { name: "rewrite", weight: 7 },
    ]);
    const letters = Array.from({ length: 1000 }, (_, i) =>
      assignArm(weighted, `DEMO-${i + 1}`) === "current" ? "A" : "B"
    ).join("");
    expect(createHash("sha256").update(letters).digest("hex")).toBe(
      "ab32d35c94e9850f0511b8e2de19e38eb0fcc7253dc19395e97610594f78ecb8"
    );
    const boundary = declare([
      { name: "a", weight: 1 },
      { name: "b", weight: 2 },
      { name: "c", weight: 7 },
    ]);
    expect(assignArm(boundary, "DEMO-659")).toBe("c");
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
      payload: { a: 1, replaced: true },
      exposure: result.exposure,
    });
  });

  test("a module whose request replacement throws leaves the request and reports a failed exposure", async () => {
    const issueKey = keyIn("vendor");
    const throwing = createVendorBaseTrial({
      assignees: new Map(),
      configPath,
      now: () => Date.parse("2026-01-15T00:00:00Z"),
      assigneeOf: async () => "person@example.com",
      importModule: async () => ({
        ...vendor,
        vendorBasePayload: () => {
          throw new Error("row matches twice");
        },
      }),
    });
    const result = await throwing.payload({ payload: { a: 1 }, model, subagent: false, issueKey });
    expect(result.payload).toBeUndefined();
    expect(result.exposure).toMatchObject({
      status: "failed",
      issueKey,
      detail: "request: Error: row matches twice",
    });
  });

  test("a failed assignee refresh keeps the last assignee read, so the arm does not move", async () => {
    const issueKey = keyIn("vendor");
    let now = Date.parse("2026-01-15T00:00:00Z");
    let reads = 0;
    const flaky = createVendorBaseTrial({
      assignees: new Map(),
      configPath,
      now: () => now,
      assigneeOf: async () => {
        reads += 1;
        if (reads > 1) throw new Error("dispatch is down");
        return "person@example.com";
      },
      importModule: async () => vendor,
    });
    const run = async () =>
      (await flaky.blocks({ blocks: ["base"], model, subagent: false, issueKey })).exposure.status;
    expect(await run()).toBe("applied");
    now += 11 * 60_000;
    expect(await run()).toBe("applied");
    expect(reads).toBe(2);
    // The failed refresh saved its time: the next read waits the full interval.
    now += 60_000;
    expect(await run()).toBe("applied");
    expect(reads).toBe(2);
    now += 10 * 60_000;
    expect(await run()).toBe("applied");
    expect(reads).toBe(3);
  });

  test("in the control arm nothing changes and the exposure says control", async () => {
    const issueKey = keyIn("current");
    const result = await trial().blocks({ blocks: ["base"], model, subagent: false, issueKey });
    expect(result.blocks).toBeUndefined();
    expect(result.exposure.status).toBe("control");
    expect(await trial().payload({ payload: { a: 1 }, model, subagent: false, issueKey })).toEqual({
      exposure: result.exposure,
    });
  });

  test("a one-arm trial gives every issue of the assignee the vendor prompt", async () => {
    const oneArmPath = join(dir, "one-arm.json");
    writeFileSync(
      oneArmPath,
      JSON.stringify({ ...declared, arms: [{ name: "vendor", weight: 1 }] })
    );
    const oneArm = createVendorBaseTrial({
      assignees: new Map(),
      configPath: oneArmPath,
      now: () => Date.parse("2026-01-15T00:00:00Z"),
      assigneeOf: async () => "person@example.com",
      importModule: async () => vendor,
    });
    for (const issueKey of [keyIn("vendor"), keyIn("current")]) {
      const result = await oneArm.blocks({ blocks: ["base"], model, subagent: false, issueKey });
      expect(result.exposure).toMatchObject({ arm: "vendor", status: "applied", issueKey });
      expect(result.blocks).toEqual(["VENDOR"]);
    }
  });

  test("from the holdback end, an issue that drew the control arm gets the vendor prompt", async () => {
    const holdbackPath = join(dir, "holdback.json");
    writeFileSync(
      holdbackPath,
      JSON.stringify({ ...declared, holdbackEndsAt: "2026-01-15T00:00:00Z" })
    );
    let now = Date.parse("2026-01-14T23:59:59Z");
    const holdback = createVendorBaseTrial({
      assignees: new Map(),
      configPath: holdbackPath,
      now: () => now,
      assigneeOf: async () => "person@example.com",
      importModule: async () => vendor,
    });
    const issueKey = keyIn("current");
    const before = await holdback.blocks({ blocks: ["base"], model, subagent: false, issueKey });
    expect(before.exposure).toMatchObject({ arm: "current", status: "control", issueKey });
    expect(before.blocks).toBeUndefined();
    now = Date.parse("2026-01-15T00:00:00Z");
    const after = await holdback.blocks({ blocks: ["base"], model, subagent: false, issueKey });
    expect(after.exposure).toMatchObject({ arm: "vendor", status: "applied", issueKey });
    expect(after.blocks).toEqual(["VENDOR"]);
    now = Date.parse("2026-01-14T23:59:59Z");
    const request: Record<string, unknown> = { a: 1 };
    expect(await holdback.payload({ payload: request, model, subagent: false, issueKey })).toEqual({
      exposure: before.exposure,
    });
    now = Date.parse("2026-01-15T00:00:30Z");
    expect(await holdback.payload({ payload: request, model, subagent: false, issueKey })).toEqual({
      payload: { a: 1, replaced: true },
      exposure: after.exposure,
    });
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
        assignees: new Map(),
        configPath: undefined,
        now: Date.now,
        assigneeOf: async () => undefined,
        importModule: async () => vendor,
      }).enabled
    ).toBe(false);
  });
});

test("instances that share a cache read an issue's assignee once", async () => {
  const issueKey = keyIn("vendor");
  const assignees = new Map();
  let reads = 0;
  const make = () =>
    createVendorBaseTrial({
      assignees,
      configPath,
      now: () => Date.parse("2026-01-15T00:00:00Z"),
      assigneeOf: async () => {
        reads += 1;
        return "person@example.com";
      },
      importModule: async () => vendor,
    });
  await make().blocks({ blocks: ["base"], model, subagent: false, issueKey });
  await make().blocks({ blocks: ["base"], model, subagent: true, issueKey });
  expect(reads).toBe(1);
});

describe("a subagent's issue", () => {
  const session = (id: string) => ({ sessionManager: { getSessionId: () => id } });
  const roster = [
    { id: "Main", kind: "main", session: session("root-session") },
    { id: "A", kind: "sub", parentId: "Main", session: session("child") },
    { id: "B", kind: "sub", parentId: "A", session: session("grandchild") },
    { id: "C", kind: "sub", parentId: "C", session: session("loop") },
  ];

  test("rootSessionOf walks a subagent's parents to the top-level session and stops on a loop", () => {
    expect(rootSessionOf("grandchild", roster)).toBe("root-session");
    expect(rootSessionOf("unknown", roster)).toBeUndefined();
    expect(rootSessionOf("loop", roster)).toBeUndefined();
  });

  test("the lineage gives a subagent the issue its claimed root registered", async () => {
    const lineage = new TrialPromptLineage({ list: () => roster });
    expect(await lineage.issueOf("grandchild")).toBeUndefined();
    lineage.registerIssue("root-session", "REPO-43");
    expect(await lineage.issueOf("grandchild")).toBe("REPO-43");
    expect(await lineage.issueOf("root-session")).toBe("REPO-43");
    lineage.forget("root-session");
    expect(await lineage.issueOf("grandchild")).toBeUndefined();
  });
});
