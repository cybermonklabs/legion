import { beforeAll, describe, expect, test } from "bun:test";
import { mkdirSync, renameSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { createVendorBaseDefault, vendorBaseForSession } from "./vendor-base-default";
import {
  assignArm,
  createVendorBaseTrial,
  parseTrialConfig,
  type TrialModel,
  type VendorBaseModule,
} from "./vendor-base-trial";

const dir = temporaryDirectory("vendor-base-default", { root: bunModuleRoot() });
const defaultPath = join(dir, "default-base.ts");
const trialPath = join(dir, "trial.json");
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
  module: "trial-base.ts",
};
beforeAll(() => {
  writeFileSync(defaultPath, "");
  writeFileSync(join(dir, "trial-base.ts"), "");
  writeFileSync(trialPath, JSON.stringify(declared));
});
const keyIn = (arm: string) => {
  const config = parseTrialConfig(JSON.stringify(declared), trialPath);
  for (let n = 1; n < 100; n++)
    if (assignArm(config, `EXAMPLE-${n}`) === arm) return `EXAMPLE-${n}`;
  throw new Error(`no key in ${arm}`);
};
const model: TrialModel = { provider: "anthropic", id: "claude-example" };
const request: Record<string, unknown> = { a: 1 };
const marked = (mark: string, version: string): VendorBaseModule => ({
  VERSION: version,
  vendorBase: (blocks, _model, options) => [
    `${mark}${options.subagent ? " subagent" : ""}`,
    ...blocks.slice(1),
  ],
  vendorBasePayload: <T>(payload: T) => ({ ...(payload as object), by: mark }) as T,
});
const defaultModule = marked("DEFAULT", "v-default");
const fallback = (module: VendorBaseModule = defaultModule, modulePath = defaultPath) =>
  createVendorBaseDefault({ modulePath, importModule: async () => module });
const unassigned = { experiment: null, arm: null };

describe("createVendorBaseDefault", () => {
  test("replaces a root's blocks and a subagent's, with or without an issue key, and records the module's VERSION", async () => {
    expect(
      await fallback().blocks({ blocks: ["base", "context"], model, subagent: false })
    ).toEqual({
      blocks: ["DEFAULT", "context"],
      exposure: { ...unassigned, issueKey: null, status: "applied", version: "v-default" },
    });
    expect(
      await fallback().blocks({
        blocks: ["base", "context"],
        model,
        subagent: true,
        issueKey: "EXAMPLE-1",
      })
    ).toEqual({
      blocks: ["DEFAULT subagent", "context"],
      exposure: { ...unassigned, issueKey: "EXAMPLE-1", status: "applied", version: "v-default" },
    });
  });

  test("a request the module changes is replaced and answers the applied exposure; one it leaves alone answers nothing", async () => {
    expect(
      await fallback().payload({ payload: request, model, subagent: false, issueKey: "EXAMPLE-1" })
    ).toEqual({
      payload: { a: 1, by: "DEFAULT" },
      exposure: { ...unassigned, issueKey: "EXAMPLE-1", status: "applied", version: "v-default" },
    });
    const untouched = fallback({ ...defaultModule, vendorBasePayload: () => undefined });
    expect(await untouched.payload({ payload: { a: 1 }, model, subagent: false })).toEqual({});
  });

  test("blocks the module does not cover are kept, and the exposure says not_applicable with the VERSION", async () => {
    const declining = fallback({ ...defaultModule, vendorBase: () => undefined });
    expect(await declining.blocks({ blocks: ["base"], model, subagent: false })).toEqual({
      exposure: { ...unassigned, issueKey: null, status: "not_applicable", version: "v-default" },
    });
  });

  test("the module gets the session's model and subagent flag at both hooks", async () => {
    const calls: unknown[] = [];
    const recording = fallback({
      ...defaultModule,
      vendorBase: (blocks, given, options) => {
        calls.push(["blocks", given, options]);
        return defaultModule.vendorBase(blocks, given, options);
      },
      vendorBasePayload: (payload, given, options) => {
        calls.push(["payload", given, options]);
        return defaultModule.vendorBasePayload(payload, given, options);
      },
    });
    const openai: TrialModel = { provider: "openai", id: "gpt-example", api: "openai-responses" };
    await recording.blocks({ blocks: ["base"], model: openai, subagent: true });
    await recording.payload({ payload: request, model: openai, subagent: true });
    await recording.payload({ payload: request, model, subagent: false });
    expect(calls).toEqual([
      ["blocks", openai, { subagent: true }],
      ["payload", openai, { subagent: true }],
      ["payload", model, { subagent: false }],
    ]);
  });

  test("a module that throws leaves the blocks and the request, and each answers a failed exposure", async () => {
    const throwing = fallback({
      ...defaultModule,
      vendorBase: () => {
        throw new Error("no block 0");
      },
      vendorBasePayload: () => {
        throw new Error("row matches twice");
      },
    });
    expect(await throwing.blocks({ blocks: ["base"], model, subagent: false })).toEqual({
      exposure: { ...unassigned, issueKey: null, status: "failed", detail: "Error: no block 0" },
    });
    expect(await throwing.payload({ payload: { a: 1 }, model, subagent: false })).toEqual({
      exposure: {
        ...unassigned,
        issueKey: null,
        status: "failed",
        detail: "request: Error: row matches twice",
      },
    });
  });

  test("a module that cannot be imported fails both hooks and changes nothing", async () => {
    const broken = [
      createVendorBaseDefault({
        modulePath: join(dir, "missing-base.ts"),
        importModule: async () => defaultModule,
      }),
      createVendorBaseDefault({
        modulePath: defaultPath,
        importModule: async () => {
          throw new SyntaxError("Unexpected token");
        },
      }),
    ];
    for (const base of broken) {
      const run = await base.blocks({ blocks: ["base"], model, subagent: false });
      expect(run.blocks).toBeUndefined();
      expect(run.exposure).toMatchObject({ ...unassigned, issueKey: null, status: "failed" });
      const sent = await base.payload({ payload: request, model, subagent: false });
      expect(sent.payload).toBeUndefined();
      expect(sent.exposure).toMatchObject({ ...unassigned, issueKey: null, status: "failed" });
      expect(sent.exposure?.detail).toStartWith("request: ");
    }
  });

  test("a relative path fails each run and imports nothing, and no path turns the default off", async () => {
    let imports = 0;
    const relative = createVendorBaseDefault({
      modulePath: "default-base.ts",
      importModule: async () => {
        imports += 1;
        return defaultModule;
      },
    });
    expect(relative.enabled).toBe(true);
    const { exposure } = await relative.blocks({ blocks: ["base"], model, subagent: false });
    expect(exposure.status).toBe("failed");
    expect(exposure.detail).toContain("LEGION_VENDOR_BASE must name an absolute path");
    const sent = await relative.payload({ payload: request, model, subagent: false });
    expect(sent.payload).toBeUndefined();
    expect(sent.exposure?.status).toBe("failed");
    expect(sent.exposure?.detail).toContain("LEGION_VENDOR_BASE must name an absolute path");
    expect(imports).toBe(0);
    expect(fallback(defaultModule, "").enabled).toBe(false);
  });

  test("imports the module again once its file changes, and not before", async () => {
    const imported: string[] = [];
    const watched = createVendorBaseDefault({
      modulePath: defaultPath,
      importModule: async (path) => {
        imported.push(path);
        return defaultModule;
      },
    });
    await watched.blocks({ blocks: ["base"], model, subagent: false });
    await watched.payload({ payload: {}, model, subagent: false });
    expect(imported).toHaveLength(1);
    writeFileSync(defaultPath, "export const VERSION = 'changed';\n");
    await watched.blocks({ blocks: ["base"], model, subagent: false });
    expect(imported).toHaveLength(2);
    expect(imported.every((path) => path.startsWith(`${defaultPath}?v=`))).toBe(true);
    expect(imported[0]).not.toBe(imported[1]);
  });

  test("a mounted volume's update, which swaps its ..data link, gives the next request the new module", async () => {
    const mount = join(dir, "mount");
    const writeVersion = (version: string) => {
      mkdirSync(join(mount, `..${version}`), { recursive: true });
      writeFileSync(
        join(mount, `..${version}`, "vendor-base.ts"),
        `export const VERSION = "${version}";\n` +
          `export function vendorBase(blocks) { return ["${version}", ...blocks.slice(1)]; }\n` +
          `export function vendorBasePayload(payload) { return { ...payload, system: "${version}" }; }\n`
      );
    };
    writeVersion("v1");
    symlinkSync("..v1", join(mount, "..data"));
    symlinkSync("..data/vendor-base.ts", join(mount, "vendor-base.ts"));
    const mounted = createVendorBaseDefault({
      modulePath: join(mount, "vendor-base.ts"),
      importModule: async (path) => await import(path),
    });
    expect(await mounted.blocks({ blocks: ["base"], model, subagent: false })).toEqual({
      blocks: ["v1"],
      exposure: { ...unassigned, issueKey: null, status: "applied", version: "v1" },
    });
    writeVersion("v2");
    symlinkSync("..v2", join(mount, "..data_tmp"));
    renameSync(join(mount, "..data_tmp"), join(mount, "..data"));
    rmSync(join(mount, "..v1"), { recursive: true });
    expect(await mounted.payload({ payload: { system: "base" }, model, subagent: false })).toEqual({
      payload: { system: "v2" },
      exposure: { ...unassigned, issueKey: null, status: "applied", version: "v2" },
    });
  });

  test("a module whose real path holds a ? or a \\ fails both hooks by name and imports nothing", async () => {
    for (const name of ["q?x", "back\\slash"]) {
      mkdirSync(join(dir, name));
      writeFileSync(join(dir, name, "vendor-base.ts"), "");
      let imports = 0;
      const refused = createVendorBaseDefault({
        modulePath: join(dir, name, "vendor-base.ts"),
        importModule: async () => {
          imports += 1;
          return defaultModule;
        },
      });
      const run = await refused.blocks({ blocks: ["base"], model, subagent: false });
      expect(run.blocks).toBeUndefined();
      expect(run.exposure.detail).toContain("must resolve to a path Bun can import");
      const sent = await refused.payload({ payload: request, model, subagent: false });
      expect(sent.payload).toBeUndefined();
      expect(sent.exposure?.detail).toContain("must resolve to a path Bun can import");
      expect(imports).toBe(0);
    }
  });
});

describe("vendorBaseForSession", () => {
  const trialModule = marked("TRIAL", "v-trial");
  const trial = (
    options: {
      assignee?: string;
      assigneeOf?: (issueKey: string) => Promise<string | undefined>;
      now?: number;
      configPath?: string;
      module?: VendorBaseModule;
    } = {}
  ) =>
    createVendorBaseTrial({
      assignees: new Map(),
      configPath: "configPath" in options ? options.configPath : trialPath,
      now: () => options.now ?? Date.parse("2026-01-15T00:00:00Z"),
      assigneeOf: options.assigneeOf ?? (async () => options.assignee ?? "person@example.com"),
      importModule: async () => options.module ?? trialModule,
    });
  let defaultCalls = 0;
  const counted = createVendorBaseDefault({
    modulePath: defaultPath,
    importModule: async () => ({
      ...defaultModule,
      vendorBase: (...args) => {
        defaultCalls += 1;
        return defaultModule.vendorBase(...args);
      },
      vendorBasePayload: (...args) => {
        defaultCalls += 1;
        return defaultModule.vendorBasePayload(...args);
      },
    }),
  });

  test("a session the trial puts in its control arm keeps the current prompt and request, and the default is not asked", async () => {
    defaultCalls = 0;
    const issueKey = keyIn("current");
    const session = vendorBaseForSession(trial(), counted);
    const run = await session.blocks({ blocks: ["base"], model, subagent: false, issueKey });
    expect(run.blocks).toBeUndefined();
    expect(run.exposure).toEqual({
      experiment: "vendor-base-test",
      arm: "current",
      issueKey,
      status: "control",
    });
    expect(await session.payload({ payload: { a: 1 }, model, subagent: false, issueKey })).toEqual(
      {}
    );
    expect(defaultCalls).toBe(0);
  });

  test("a session in the trial's vendor arm gets the trial's module, and a request it fails on keeps the trial's failure", async () => {
    const issueKey = keyIn("vendor");
    const run = await vendorBaseForSession(trial(), counted).blocks({
      blocks: ["base"],
      model,
      subagent: false,
      issueKey,
    });
    expect(run.blocks).toEqual(["TRIAL"]);
    expect(run.exposure).toMatchObject({ arm: "vendor", status: "applied", version: "v-trial" });
    defaultCalls = 0;
    const failing = trial({
      module: {
        ...trialModule,
        vendorBasePayload: () => {
          throw new Error("row matches twice");
        },
      },
    });
    const request = await vendorBaseForSession(failing, counted).payload({
      payload: { a: 1 },
      model,
      subagent: false,
      issueKey,
    });
    expect(request.payload).toBeUndefined();
    expect(request.exposure).toMatchObject({
      experiment: "vendor-base-test",
      arm: "vendor",
      status: "failed",
      detail: "request: Error: row matches twice",
    });
    expect(defaultCalls).toBe(0);
  });

  test("in the trial's vendor arm, a module that declines or throws keeps the trial's answer, and the default is not asked", async () => {
    const issueKey = keyIn("vendor");
    defaultCalls = 0;
    expect(
      await vendorBaseForSession(trial(), counted).payload({
        payload: request,
        model,
        subagent: false,
        issueKey,
      })
    ).toEqual({ payload: { a: 1, by: "TRIAL" } });
    const declining = vendorBaseForSession(
      trial({
        module: { ...trialModule, vendorBase: () => undefined, vendorBasePayload: () => undefined },
      }),
      counted
    );
    const trialExposure = { experiment: "vendor-base-test", arm: "vendor", issueKey };
    expect(await declining.blocks({ blocks: ["base"], model, subagent: false, issueKey })).toEqual({
      exposure: { ...trialExposure, status: "not_applicable", version: "v-trial" },
    });
    expect(await declining.payload({ payload: request, model, subagent: false, issueKey })).toEqual(
      {}
    );
    const throwing = vendorBaseForSession(
      trial({
        module: {
          ...trialModule,
          vendorBase: () => {
            throw new Error("no block 0");
          },
        },
      }),
      counted
    );
    expect(await throwing.blocks({ blocks: ["base"], model, subagent: false, issueKey })).toEqual({
      exposure: { ...trialExposure, status: "failed", detail: "Error: no block 0" },
    });
    expect(defaultCalls).toBe(0);
  });

  test.each([
    ["2025-12-31T23:59:59.999Z", "DEFAULT"],
    ["2026-01-01T00:00:00.000Z", "TRIAL"],
    ["2026-01-31T23:59:59.999Z", "TRIAL"],
    ["2026-02-01T00:00:00.000Z", "DEFAULT"],
  ])("at %s, both hooks use the %s module", async (time, mark) => {
    const session = vendorBaseForSession(trial({ now: Date.parse(time) }), fallback());
    const input = { model, subagent: false, issueKey: keyIn("vendor") };
    expect((await session.blocks({ ...input, blocks: ["base"] })).blocks).toEqual([mark]);
    expect((await session.payload({ ...input, payload: request })).payload).toEqual({
      a: 1,
      by: mark,
    });
  });

  test("another assignee's issue, an issue-less session, a closed window, a failed assignee read and a missing or broken trial file each get the default", async () => {
    const issueKey = keyIn("vendor");
    const brokenPath = join(dir, "broken.json");
    writeFileSync(brokenPath, "{");
    const cases = [
      { decider: trial({ assignee: "other@example.com" }), issueKey },
      { decider: trial(), issueKey: undefined },
      { decider: trial({ now: Date.parse("2026-03-01T00:00:00Z") }), issueKey },
      {
        decider: trial({
          assigneeOf: async () => {
            throw new Error("Dispatch is unreachable");
          },
        }),
        issueKey,
      },
      { decider: trial({ configPath: join(dir, "missing.json") }), issueKey },
      { decider: trial({ configPath: brokenPath }), issueKey },
      { decider: trial({ configPath: undefined }), issueKey },
    ];
    for (const { decider, issueKey: key } of cases) {
      const session = vendorBaseForSession(decider, fallback());
      expect(
        await session.blocks({ blocks: ["base"], model, subagent: false, issueKey: key })
      ).toEqual({
        blocks: ["DEFAULT"],
        exposure: { ...unassigned, issueKey: key ?? null, status: "applied", version: "v-default" },
      });
      expect(
        await session.payload({ payload: request, model, subagent: true, issueKey: key })
      ).toEqual({
        payload: { a: 1, by: "DEFAULT" },
        exposure: { ...unassigned, issueKey: key ?? null, status: "applied", version: "v-default" },
      });
    }
  });

  test("without the default, a session the trial leaves out keeps the trial's exposure and nothing changes", async () => {
    const off = createVendorBaseDefault({
      modulePath: undefined,
      importModule: async () => defaultModule,
    });
    const session = vendorBaseForSession(trial({ assignee: "other@example.com" }), off);
    expect(session.enabled).toBe(true);
    const issueKey = keyIn("vendor");
    expect(await session.blocks({ blocks: ["base"], model, subagent: false, issueKey })).toEqual({
      exposure: {
        experiment: "vendor-base-test",
        arm: null,
        issueKey,
        status: "excluded",
        detail: "another assignee",
      },
    });
    expect(await session.payload({ payload: { a: 1 }, model, subagent: false, issueKey })).toEqual(
      {}
    );
    expect(vendorBaseForSession(trial({ configPath: undefined }), off).enabled).toBe(false);
  });
});
