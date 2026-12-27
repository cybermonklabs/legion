import { readFileSync, statSync } from "node:fs";
import { dirname, isAbsolute, join } from "node:path";

export const vendorBaseTrialVariable = "LEGION_VENDOR_BASE_TRIAL";

export interface TrialModel {
  readonly provider: string;
  readonly id: string;
  readonly api?: string;
}

interface Options {
  readonly subagent?: boolean;
}

export interface VendorBaseModule {
  readonly VERSION?: string;
  vendorBase(
    blocks: readonly string[],
    model: TrialModel | undefined,
    options: Options
  ): string[] | undefined;
  vendorBasePayload<T>(payload: T, model: TrialModel | undefined, options: Options): T | undefined;
}

export type TrialStatus =
  | "applied"
  | "control"
  | "excluded"
  | "inactive"
  | "not_applicable"
  | "failed";

export interface TrialExposure {
  readonly experiment: string | null;
  readonly arm: string | null;
  readonly issueKey: string | null;
  readonly status: TrialStatus;
  readonly detail?: string;
  readonly version?: string;
}

interface TrialConfig {
  readonly experiment: string;
  readonly start: number;
  readonly end: number;
  readonly vendorArm: string;
  readonly arms: readonly { readonly name: string; readonly cutoff: bigint }[];
  readonly total: bigint;
  readonly assignee: string;
  readonly module: string;
}

const BUCKETS = 10_000;
const ASSIGNEE_TTL_MS = 10 * 60_000;

type AssigneeCache = Map<string, { readonly value: string | undefined; readonly at: number }>;

const sharedAssignees: AssigneeCache = new Map();

function fnv1a32(text: string): number {
  let hash = 0x811c9dc5;
  for (let i = 0; i < text.length; i++) hash = Math.imul(hash ^ text.charCodeAt(i), 0x01000193);
  return hash >>> 0;
}

export function assignArm(
  config: Pick<TrialConfig, "experiment" | "arms" | "total">,
  key: string
): string {
  const scaled = BigInt(fnv1a32(String(fnv1a32(config.experiment + key))) % BUCKETS) * config.total;
  const arm =
    config.arms.find((candidate) => scaled < candidate.cutoff) ??
    config.arms[config.arms.length - 1];
  return arm?.name ?? "";
}

function fail(reason: string): never {
  throw new Error(`${vendorBaseTrialVariable}: ${reason}`);
}

export function parseTrialConfig(text: string, configPath: string): TrialConfig {
  const raw: unknown = JSON.parse(text);
  if (typeof raw !== "object" || raw === null || Array.isArray(raw))
    fail("the file is not a JSON object");
  const config = raw as Record<string, unknown>;
  const { experiment, startsAt, endsAt, arms, vendorArm, assignee, module } = config;
  if (typeof experiment !== "string" || !/^[a-z0-9-]{1,48}$/.test(experiment))
    fail("experiment must be a short lowercase name");
  const start = typeof startsAt === "string" ? Date.parse(startsAt) : Number.NaN;
  const end = typeof endsAt === "string" ? Date.parse(endsAt) : Number.NaN;
  if (Number.isNaN(start) || Number.isNaN(end) || end <= start)
    fail("startsAt and endsAt must be times, endsAt after startsAt");
  if (!Array.isArray(arms) || arms.length < 2) fail("arms must list two or more arms");
  let total = 0n;
  const cutoffs = arms.map((arm: unknown) => {
    const { name, weight } = (arm ?? {}) as Record<string, unknown>;
    if (
      typeof name !== "string" ||
      !name ||
      typeof weight !== "number" ||
      !Number.isInteger(weight) ||
      weight < 1
    ) {
      fail("each arm needs a name and a positive integer weight");
    }
    total += BigInt(weight);
    return { name, cutoff: total * BigInt(BUCKETS) };
  });
  if (new Set(cutoffs.map((arm) => arm.name)).size !== cutoffs.length)
    fail("arm names must differ");
  if (typeof vendorArm !== "string" || !cutoffs.some((arm) => arm.name === vendorArm))
    fail("vendorArm must name an arm");
  if (typeof assignee !== "string" || !assignee)
    fail("assignee must name the person whose issues take part");
  if (typeof module !== "string" || !module) fail("module must name the vendor base module");
  return {
    experiment,
    start,
    end,
    vendorArm,
    arms: cutoffs,
    total,
    assignee,
    module: isAbsolute(module) ? module : join(dirname(configPath), module),
  };
}

function fileStamp(path: string): string {
  const info = statSync(path);
  return `${info.dev}:${info.ino}:${info.size}:${info.mtimeMs}`;
}

export function vendorBaseModuleLoader(
  importModule: (path: string) => Promise<VendorBaseModule>
): (path: string) => Promise<VendorBaseModule> {
  let loaded: { stamp: string; module: Promise<VendorBaseModule> } | undefined;
  return (path) => {
    const stamp = fileStamp(path);
    if (loaded?.stamp !== stamp)
      loaded = { stamp, module: importModule(`${path}?v=${encodeURIComponent(stamp)}`) };
    return loaded.module;
  };
}

export interface TrialDependencies {
  readonly configPath: string | undefined;
  readonly now: () => number;
  readonly assigneeOf: (issueKey: string) => Promise<string | undefined>;
  readonly importModule: (path: string) => Promise<VendorBaseModule>;
  readonly assignees?: AssigneeCache;
}

export interface TrialInput {
  readonly model?: TrialModel;
  readonly subagent: boolean;
  readonly issueKey?: string;
}

export interface VendorBaseTrial {
  readonly enabled: boolean;
  blocks(
    input: TrialInput & { readonly blocks: readonly string[] }
  ): Promise<{ blocks?: string[]; exposure: TrialExposure }>;
  payload<T>(
    input: TrialInput & { readonly payload: T }
  ): Promise<{ arm: string | null; payload?: T; failure?: TrialExposure }>;
}

export function createVendorBaseTrial(deps: TrialDependencies): VendorBaseTrial {
  let cached: { stamp: string; config?: TrialConfig; error?: string } | undefined;
  const module = vendorBaseModuleLoader(deps.importModule);
  const assignees = deps.assignees ?? sharedAssignees;

  const config = (): { config?: TrialConfig; error?: string } => {
    if (!deps.configPath) return { error: "no trial file" };
    try {
      const stamp = fileStamp(deps.configPath);
      if (cached?.stamp !== stamp) {
        try {
          cached = {
            stamp,
            config: parseTrialConfig(readFileSync(deps.configPath, "utf8"), deps.configPath),
          };
        } catch (error) {
          cached = { stamp, error: String(error) };
        }
      }
      return cached;
    } catch (error) {
      return { error: `cannot read the trial file: ${String(error)}` };
    }
  };
  const assignee = async (issueKey: string): Promise<string | undefined> => {
    const hit = assignees.get(issueKey);
    if (hit && deps.now() - hit.at < ASSIGNEE_TTL_MS) return hit.value;
    try {
      const value = await deps.assigneeOf(issueKey);
      assignees.set(issueKey, { value, at: deps.now() });
      return value;
    } catch (error) {
      if (!hit) throw error;
      assignees.set(issueKey, { value: hit.value, at: deps.now() });
      return hit.value;
    }
  };
  const decide = async (
    issueKey: string | undefined
  ): Promise<{ exposure: TrialExposure; config?: TrialConfig }> => {
    const read = config();
    if (!read.config)
      return {
        exposure: {
          experiment: null,
          arm: null,
          issueKey: issueKey ?? null,
          status: "failed",
          detail: read.error,
        },
      };
    const trial = read.config;
    const base = { experiment: trial.experiment, issueKey: issueKey ?? null };
    const now = deps.now();
    if (now < trial.start || now >= trial.end)
      return { exposure: { ...base, arm: null, status: "inactive" } };
    if (!issueKey)
      return { exposure: { ...base, arm: null, status: "excluded", detail: "no issue key" } };
    let owner: string | undefined;
    try {
      owner = await assignee(issueKey);
    } catch (error) {
      return {
        exposure: {
          ...base,
          arm: null,
          status: "excluded",
          detail: `assignee unknown: ${String(error)}`,
        },
      };
    }
    if (owner !== trial.assignee)
      return { exposure: { ...base, arm: null, status: "excluded", detail: "another assignee" } };
    const arm = assignArm(trial, issueKey);
    return {
      exposure: { ...base, arm, status: arm === trial.vendorArm ? "applied" : "control" },
      config: trial,
    };
  };

  return {
    enabled: Boolean(deps.configPath),

    async blocks(
      input: TrialInput & { readonly blocks: readonly string[] }
    ): Promise<{ blocks?: string[]; exposure: TrialExposure }> {
      const { exposure, config: trial } = await decide(input.issueKey);
      if (!trial || exposure.status !== "applied") return { exposure };
      try {
        const vendor = await module(trial.module);
        const blocks = vendor.vendorBase(input.blocks, input.model, { subagent: input.subagent });
        const version = vendor.VERSION;
        if (!blocks) return { exposure: { ...exposure, status: "not_applicable", version } };
        return { blocks, exposure: { ...exposure, version } };
      } catch (error) {
        return { exposure: { ...exposure, status: "failed", detail: String(error) } };
      }
    },

    async payload<T>(
      input: TrialInput & { readonly payload: T }
    ): Promise<{ arm: string | null; payload?: T; failure?: TrialExposure }> {
      const { exposure, config: trial } = await decide(input.issueKey);
      const arm = exposure.arm;
      if (!trial || exposure.status !== "applied") return { arm };
      try {
        const vendor = await module(trial.module);
        const payload = vendor.vendorBasePayload(input.payload, input.model, {
          subagent: input.subagent,
        });
        return payload === undefined ? { arm } : { arm, payload };
      } catch (error) {
        return {
          arm,
          failure: { ...exposure, status: "failed", detail: `request: ${String(error)}` },
        };
      }
    },
  };
}
