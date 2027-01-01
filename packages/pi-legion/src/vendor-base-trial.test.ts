import { beforeAll, describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { rootSessionOf, TrialPromptLineage, tookPartInVendorBase } from "./arm-prompt-exposure";
import {
  assignArm,
  createVendorBaseTrial,
  parseTrialConfig,
  type TrialDependencies,
  type TrialExposure,
  type TrialModel,
  type TrialStatus,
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
const trial = () =>
  createVendorBaseTrial({
    assignees: new Map(),
    configPath,
    now: () => Date.parse("2026-01-15T00:00:00Z"),
    assigneeOf: async () => "person@example.com",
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

  test("draws the arms the daemon's GrowthBook v2 bucketing draws for its hash_test.go values", () => {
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
    const exposure: TrialExposure = {
      experiment: "vendor-base-test",
      arm: "vendor",
      issueKey,
      status: "applied",
      version: "v-test",
    };
    expect(result.exposure).toEqual(exposure);
    const payload: Record<string, unknown> = { a: 1 };
    expect(await trial().payload({ payload, model, subagent: true, issueKey })).toEqual({
      payload: { a: 1, replaced: true },
      exposure,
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

  test("a failed assignee refresh keeps the last assignee read and waits the full interval before reading again", async () => {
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
    now += 60_000;
    expect(await run()).toBe("applied");
    expect(reads).toBe(2);
    now += 10 * 60_000;
    expect(await run()).toBe("applied");
    expect(reads).toBe(3);
  });

  test("in the control arm a request goes out as it is", async () => {
    const issueKey = keyIn("current");
    expect(await trial().payload({ payload: { a: 1 }, model, subagent: false, issueKey })).toEqual(
      {}
    );
  });

  const failing = () => Promise.reject(new Error("not readable now"));
  const broken = join(dir, "broken.json");
  const issue = keyIn("vendor");
  const seat = { experiment: declared.experiment, arm: "vendor", issueKey: issue };
  const row = (live: object) => ({
    type: "custom",
    customType: "experiments",
    data: { v: 1, live: { transform: "vendor-base", ...live } },
  });
  const movedAway = row({ ...seat, arm: null, status: "excluded", detail: "another assignee" });
  const undecidedRows = [
    row({ ...seat, arm: null, status: "excluded", detail: "assignee unknown: Error: down" }),
    row({ experiment: null, arm: null, issueKey: issue, status: "failed", detail: "unreadable" }),
    row({ ...seat, issueKey: null, arm: null, status: "excluded", detail: "no issue key" }),
  ];

  test("in an outage the record of one session decides for every run of its issue, without a read at each", async () => {
    let now = Date.parse("2026-01-15T00:00:00Z");
    let reads = 0;
    const told: (string | undefined)[] = [];
    const outage = createVendorBaseTrial({
      assignees: new Map(),
      configPath,
      now: () => now,
      assigneeOf: () => {
        reads += 1;
        return failing();
      },
      onAssigned: (_key, assignee) => told.push(assignee),
      importModule: async () => vendor,
    });
    const run = { blocks: ["base"], model, issueKey: issue };
    const entries = [row({ ...seat, status: "applied" })];
    const root = { ...run, subagent: false, tookPart: () => tookPartInVendorBase(entries, seat) };
    expect((await outage.blocks(root)).blocks).toEqual(["VENDOR"]);
    expect((await outage.blocks({ ...run, subagent: true })).blocks).toEqual(["VENDOR"]);
    for (let request = 0; request < 5; request += 1)
      await outage.payload({ payload: {}, model, subagent: true, issueKey: issue });
    expect({ reads, told: told.splice(0).at(-1) }).toEqual({ reads: 1, told: declared.assignee });
    now += 11 * 60_000;
    expect((await outage.blocks({ ...run, subagent: true })).blocks).toEqual(["VENDOR"]);
    expect({ reads, told }).toEqual({ reads: 2, told: [declared.assignee] });
  });

  test("in an outage the root's newer record of another assignee wins over a subagent's older record of the trial", async () => {
    const told: (string | undefined)[] = [];
    const outage = createVendorBaseTrial({
      assignees: new Map(),
      configPath,
      now: () => Date.parse("2026-01-15T00:00:00Z"),
      assigneeOf: failing,
      onAssigned: (_key, assignee) => told.push(assignee),
      importModule: async () => vendor,
    });
    const applied = row({ ...seat, status: "applied" });
    const run = { blocks: ["base"], model, issueKey: issue };
    const root = {
      ...run,
      subagent: false,
      tookPart: () => tookPartInVendorBase([applied, movedAway], seat),
    };
    const child = { ...run, subagent: true, tookPart: () => tookPartInVendorBase([applied], seat) };
    for (const input of [root, child, root])
      expect(await outage.blocks(input)).toMatchObject({
        undecided: false,
        exposure: { arm: null, detail: "another assignee" },
      });
    expect(new Set(told)).toEqual(new Set([undefined]));
  });

  test("the assignee that Dispatch names wins over the record", async () => {
    const told: (string | undefined)[] = [];
    const moved = createVendorBaseTrial({
      assignees: new Map(),
      configPath,
      now: () => Date.parse("2026-01-15T00:00:00Z"),
      assigneeOf: async () => "other@example.com",
      onAssigned: (_key, assignee) => told.push(assignee),
      importModule: async () => vendor,
    });
    const input = { blocks: ["base"], model, subagent: false, issueKey: issue };
    const result = await moved.blocks({ ...input, tookPart: () => true });
    const exposure = {
      experiment: declared.experiment,
      issueKey: issue,
      arm: null,
      status: "excluded",
      detail: "another assignee",
    } as const;
    expect(result).toEqual({ undecided: false, exposure });
    expect(told.at(-1)).toBe("other@example.com");
    expect(await moved.payload({ ...input, payload: {} })).toEqual({ exposure });
  });

  test.each([
    ["no record", [], undefined],
    ["an applied turn", [row({ ...seat, status: "applied" })], true],
    ["a module that failed", [row({ ...seat, status: "failed" })], true],
    ["runs that could not tell, after it", [row(seat), ...undecidedRows], true],
    ["another assignee, after it", [row(seat), movedAway, ...undecidedRows], false],
    ["the trial again, after another assignee", [movedAway, row(seat)], true],
    ["the other arm", [row({ ...seat, arm: "current" })], undefined],
    ["another trial", [row({ ...seat, experiment: "another-trial" })], undefined],
    ["another issue", [row({ ...seat, issueKey: "EXAMPLE-0" })], undefined],
    ["an instruction trial", [row({ ...seat, transform: "instructions" })], undefined],
  ] as const)("a session with %s took part: %p", (_name, entries, tookPart) => {
    expect(tookPartInVendorBase(entries, seat)).toBe(tookPart);
  });

  const at = (time: string) => ({ now: () => Date.parse(time) });
  const ownedBy = (assignee: string | undefined) => ({ assigneeOf: async () => assignee });
  const noBase = { importModule: async () => ({ ...vendor, vendorBase: () => undefined }) };
  test.each<[string, TrialStatus, boolean, Partial<TrialDependencies>, string | undefined]>([
    ["an assignee it cannot read", "excluded", true, { assigneeOf: failing }, issue],
    ["a trial file that is gone", "inactive", false, { configPath: join(dir, "gone.json") }, issue],
    ["a trial file it cannot read", "failed", true, { configPath: dir }, issue],
    ["a trial file half written", "failed", true, { configPath: broken }, issue],
    ["a module that does not load", "failed", true, { importModule: failing }, issue],
    ["a session whose issue is not known", "excluded", true, {}, undefined],
    ["another person's issue", "excluded", false, ownedBy("other@example.com"), issue],
    ["an issue with no assignee", "excluded", false, ownedBy(undefined), issue],
    ["the control arm", "control", false, {}, keyIn("current")],
    [
      "the control arm with an assignee it cannot read",
      "excluded",
      false,
      { assigneeOf: failing },
      keyIn("current"),
    ],
    ["an ended trial", "inactive", false, at("2026-03-01T00:00:00Z"), issue],
    ["a model without a vendor base", "not_applicable", false, noBase, issue],
  ])(
    "gives no blocks for %s: %s, undecided %p",
    async (_name, status, undecided, deps, issueKey) => {
      writeFileSync(broken, "{");
      const result = await createVendorBaseTrial({
        assignees: new Map(),
        configPath,
        now: () => Date.parse("2026-01-15T00:00:00Z"),
        assigneeOf: async () => "person@example.com",
        importModule: async () => vendor,
        ...deps,
      }).blocks({ blocks: ["base"], model, subagent: false, issueKey });
      expect({
        blocks: result.blocks,
        status: result.exposure.status,
        undecided: result.undecided,
      }).toEqual({ blocks: undefined, status, undecided });
    }
  );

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

describe("tools and maxTokens passthrough", () => {
  const issueKey = keyIn("vendor");

  test("both hooks pass tools to the vendor module when present", async () => {
    const seen: { model: unknown; options: unknown }[] = [];
    const recording: VendorBaseModule = {
      VERSION: "v-tools",
      vendorBase: (blocks, model, options) => {
        seen.push({ model, options });
        return ["VENDOR", ...blocks.slice(1)];
      },
      vendorBasePayload: <T>(payload: T, model: unknown, options: unknown) => {
        seen.push({ model, options });
        return { ...(payload as object), replaced: true } as T;
      },
    };
    const t = createVendorBaseTrial({
      assignees: new Map(),
      configPath,
      now: () => Date.parse("2026-01-15T00:00:00Z"),
      assigneeOf: async () => "person@example.com",
      importModule: async () => recording,
    });
    const tools = ["read", "eval", "bash", "task"];
    await t.blocks({ blocks: ["base", "ctx"], model, subagent: false, issueKey, tools });
    await t.payload({ payload: { system: "base" }, model, subagent: true, issueKey, tools });
    expect(seen).toHaveLength(2);
    expect(seen[0].options).toEqual({ subagent: false, tools: ["read", "eval", "bash", "task"] });
    expect(seen[1].options).toEqual({ subagent: true, tools: ["read", "eval", "bash", "task"] });
  });

  test("both hooks omit tools from the vendor options when tools are absent", async () => {
    const seen: { options: unknown }[] = [];
    const recording: VendorBaseModule = {
      VERSION: "v-no-tools",
      vendorBase: (blocks, _model, options) => {
        seen.push({ options });
        return ["VENDOR", ...blocks.slice(1)];
      },
      vendorBasePayload: <T>(payload: T, _model: unknown, options: unknown) => {
        seen.push({ options });
        return { ...(payload as object), replaced: true } as T;
      },
    };
    const t = createVendorBaseTrial({
      assignees: new Map(),
      configPath,
      now: () => Date.parse("2026-01-15T00:00:00Z"),
      assigneeOf: async () => "person@example.com",
      importModule: async () => recording,
    });
    await t.blocks({ blocks: ["base"], model, subagent: false, issueKey });
    await t.payload({ payload: { a: 1 }, model, subagent: false, issueKey });
    expect(seen).toHaveLength(2);
    for (const call of seen) {
      expect(call.options).toEqual({ subagent: false });
      expect(call.options).not.toHaveProperty("tools");
    }
  });

  test("both hooks pass maxTokens on the model when present", async () => {
    const seen: { model: unknown }[] = [];
    const recording: VendorBaseModule = {
      VERSION: "v-limit",
      vendorBase: (blocks, model) => {
        seen.push({ model });
        return ["VENDOR", ...blocks.slice(1)];
      },
      vendorBasePayload: <T>(payload: T, model: unknown) => {
        seen.push({ model });
        return { ...(payload as object), replaced: true } as T;
      },
    };
    const t = createVendorBaseTrial({
      assignees: new Map(),
      configPath,
      now: () => Date.parse("2026-01-15T00:00:00Z"),
      assigneeOf: async () => "person@example.com",
      importModule: async () => recording,
    });
    const modelWithLimit: TrialModel = { ...model, maxTokens: 8192 };
    await t.blocks({ blocks: ["base"], model: modelWithLimit, subagent: false, issueKey });
    await t.payload({ payload: { a: 1 }, model: modelWithLimit, subagent: false, issueKey });
    expect(seen).toHaveLength(2);
    for (const call of seen) {
      expect(call.model).toEqual({ provider: "anthropic", id: "claude-example", maxTokens: 8192 });
    }
  });

  test("both hooks omit maxTokens from the model when absent", async () => {
    const seen: { model: unknown }[] = [];
    const recording: VendorBaseModule = {
      VERSION: "v-no-limit",
      vendorBase: (blocks, model) => {
        seen.push({ model });
        return ["VENDOR", ...blocks.slice(1)];
      },
      vendorBasePayload: <T>(payload: T, model: unknown) => {
        seen.push({ model });
        return { ...(payload as object), replaced: true } as T;
      },
    };
    const t = createVendorBaseTrial({
      assignees: new Map(),
      configPath,
      now: () => Date.parse("2026-01-15T00:00:00Z"),
      assigneeOf: async () => "person@example.com",
      importModule: async () => recording,
    });
    await t.blocks({ blocks: ["base"], model, subagent: false, issueKey });
    await t.payload({ payload: { a: 1 }, model, subagent: false, issueKey });
    expect(seen).toHaveLength(2);
    for (const call of seen) {
      expect(call.model).toEqual({ provider: "anthropic", id: "claude-example" });
      expect(call.model).not.toHaveProperty("maxTokens");
    }
  });

  test("tools and maxTokens together at both hooks with current-vs-switched input", async () => {
    const seen: { model: unknown; options: unknown }[] = [];
    const recording: VendorBaseModule = {
      VERSION: "v-both",
      vendorBase: (blocks, model, options) => {
        seen.push({ model, options });
        return ["VENDOR", ...blocks.slice(1)];
      },
      vendorBasePayload: <T>(payload: T, model: unknown, options: unknown) => {
        seen.push({ model, options });
        return { ...(payload as object), replaced: true } as T;
      },
    };
    const t = createVendorBaseTrial({
      assignees: new Map(),
      configPath,
      now: () => Date.parse("2026-01-15T00:00:00Z"),
      assigneeOf: async () => "person@example.com",
      importModule: async () => recording,
    });
    const withAll: TrialModel = { ...model, api: "anthropic-messages", maxTokens: 64000 };
    const tools = ["read", "write"];
    await t.blocks({ blocks: ["base"], model: withAll, subagent: true, issueKey, tools });
    await t.payload({ payload: { a: 1 }, model, subagent: false, issueKey });
    expect(seen).toHaveLength(2);
    expect(seen[0].model).toEqual({
      provider: "anthropic",
      id: "claude-example",
      api: "anthropic-messages",
      maxTokens: 64000,
    });
    expect(seen[0].options).toEqual({ subagent: true, tools: ["read", "write"] });
    expect(seen[1].model).toEqual({ provider: "anthropic", id: "claude-example" });
    expect(seen[1].options).toEqual({ subagent: false });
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
