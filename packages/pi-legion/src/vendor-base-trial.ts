import { readFileSync, realpathSync, statSync } from "node:fs";
import { dirname, isAbsolute, join } from "node:path";

export const vendorBaseTrialVariable = "LEGION_VENDOR_BASE_TRIAL";

export interface TrialModel {
  readonly provider: string;
  readonly id: string;
  readonly api?: string;
  readonly maxTokens?: number;
}

interface Options {
  readonly subagent?: boolean;
  readonly tools?: readonly string[];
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
export const ASSIGNEE_READ_MS = 5_000;
export const ANOTHER_ASSIGNEE = "another assignee";

type AssigneeCache = Map<string, { readonly value: string | undefined; readonly at: number }>;

const sharedAssignees: AssigneeCache = new Map();

const cacheGenerations = new WeakMap<AssigneeCache, Map<string, number>>();
function generationsFor(cache: AssigneeCache): Map<string, number> {
  let gens = cacheGenerations.get(cache);
  if (!gens) {
    gens = new Map();
    cacheGenerations.set(cache, gens);
  }
  return gens;
}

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

export interface TrialDependencies {
  readonly configPath: string | undefined;
  readonly now: () => number;
  readonly assigneeOf: (issueKey: string) => Promise<string | undefined>;
  readonly onAssigned?: (issueKey: string, assignee: string | undefined) => void;
  readonly importModule: (path: string) => Promise<VendorBaseModule>;
  readonly assignees?: AssigneeCache;
}

export interface TrialSeat {
  readonly experiment: string;
  readonly issueKey: string;
  readonly arm: string;
}

interface TrialInput {
  readonly model?: TrialModel;
  readonly subagent: boolean;
  readonly issueKey?: string;
  readonly tookPart?: (seat: TrialSeat) => boolean | undefined;
  readonly tools?: readonly string[];
}

export function createVendorBaseTrial(deps: TrialDependencies) {
  let cached: { stamp: string; config?: TrialConfig; error?: string } | undefined;
  let loaded: { stamp: string; module: Promise<VendorBaseModule> } | undefined;
  const assignees = deps.assignees ?? sharedAssignees;

  const stampOf = (path: string): string => {
    const info = statSync(path);
    return `${info.dev}:${info.ino}:${info.size}:${info.mtimeMs}`;
  };
  const config = (): { config?: TrialConfig; error?: string; gone?: boolean } => {
    if (!deps.configPath) return { error: "no trial file" };
    try {
      const stamp = stampOf(deps.configPath);
      if (cached?.stamp !== stamp) {
        const text = readFileSync(deps.configPath, "utf8");
        try {
          cached = {
            stamp,
            config: parseTrialConfig(text, deps.configPath),
          };
        } catch (error) {
          cached = { stamp, error: String(error) };
        }
      }
      return cached;
    } catch (error) {
      return {
        error: `cannot read the trial file: ${String(error)}`,
        gone: error instanceof Error && "code" in error && error.code === "ENOENT",
      };
    }
  };
  const module = (path: string): Promise<VendorBaseModule> => {
    const stamp = stampOf(path);
    if (loaded?.stamp !== stamp) {
      const resolved = realpathSync(path);
      loaded = { stamp, module: deps.importModule(`${resolved}?v=${encodeURIComponent(stamp)}`) };
    }
    return loaded.module;
  };
  const lookupGenerations = generationsFor(assignees);
  const remember = (issueKey: string, value: string | undefined, at: number): void => {
    assignees.set(issueKey, { value, at });
    deps.onAssigned?.(issueKey, value);
  };
  const assignee = async (issueKey: string): Promise<string | undefined> => {
    const hit = assignees.get(issueKey);
    if (hit && deps.now() - hit.at < ASSIGNEE_TTL_MS) return hit.value;
    const gen = (lookupGenerations.get(issueKey) ?? 0) + 1;
    lookupGenerations.set(issueKey, gen);
    try {
      const value = await deps.assigneeOf(issueKey);
      if (lookupGenerations.get(issueKey) === gen) {
        remember(issueKey, value, deps.now());
      }
      const current = assignees.get(issueKey);
      return current && deps.now() - current.at < ASSIGNEE_TTL_MS ? current.value : value;
    } catch (error) {
      if (!hit) {
        const current = assignees.get(issueKey);
        if (current && deps.now() - current.at < ASSIGNEE_TTL_MS) return current.value;
        throw error;
      }
      if (lookupGenerations.get(issueKey) === gen) {
        remember(issueKey, hit.value, deps.now());
        return hit.value;
      }
      const current = assignees.get(issueKey);
      return current && deps.now() - current.at < ASSIGNEE_TTL_MS ? current.value : hit.value;
    }
  };
  const decide = async ({
    issueKey,
    tookPart,
  }: Pick<TrialInput, "issueKey" | "tookPart">): Promise<{
    exposure: TrialExposure;
    config?: TrialConfig;
    undecided: boolean;
  }> => {
    const read = config();
    if (!read.config)
      return {
        undecided: read.gone !== true,
        exposure: {
          experiment: null,
          arm: null,
          issueKey: issueKey ?? null,
          status: read.gone ? "inactive" : "failed",
          detail: read.error,
        },
      };
    const trial = read.config;
    const base = { experiment: trial.experiment, issueKey: issueKey ?? null };
    const now = deps.now();
    if (now < trial.start || now >= trial.end)
      return { undecided: false, exposure: { ...base, arm: null, status: "inactive" } };
    if (!issueKey)
      return {
        undecided: true,
        exposure: { ...base, arm: null, status: "excluded", detail: "no issue key" },
      };
    const arm = assignArm(trial, issueKey);
    if (!assignees.has(issueKey)) {
      const recorded = tookPart?.({ experiment: trial.experiment, issueKey, arm });
      if (recorded !== undefined)
        remember(issueKey, recorded ? trial.assignee : undefined, Number.NEGATIVE_INFINITY);
    }
    let owner: string | undefined;
    try {
      owner = await assignee(issueKey);
    } catch (error) {
      return {
        undecided: arm === trial.vendorArm,
        exposure: {
          ...base,
          arm: null,
          status: "excluded",
          detail: `assignee unknown: ${String(error)}`,
        },
      };
    }
    if (owner !== trial.assignee)
      return {
        undecided: false,
        exposure: { ...base, arm: null, status: "excluded", detail: ANOTHER_ASSIGNEE },
      };
    return {
      undecided: false,
      exposure: { ...base, arm, status: arm === trial.vendorArm ? "applied" : "control" },
      config: trial,
    };
  };

  return {
    enabled: Boolean(deps.configPath),

    async blocks(
      input: TrialInput & { readonly blocks: readonly string[] }
    ): Promise<{ blocks?: string[]; exposure: TrialExposure; undecided: boolean }> {
      const { exposure, config: trial, undecided } = await decide(input);
      if (!trial || exposure.status !== "applied") return { exposure, undecided };
      try {
        const vendor = await module(trial.module);
        const blocks = vendor.vendorBase(input.blocks, input.model, {
          subagent: input.subagent,
          ...(input.tools ? { tools: input.tools } : {}),
        });
        const version = vendor.VERSION;
        if (!blocks) {
          return { exposure: { ...exposure, status: "not_applicable", version }, undecided };
        }
        return { blocks, exposure: { ...exposure, version }, undecided };
      } catch (error) {
        return {
          exposure: { ...exposure, status: "failed", detail: String(error) },
          undecided: true,
        };
      }
    },

    async payload<T>(
      input: TrialInput & { readonly payload: T }
    ): Promise<{ payload?: T; exposure?: TrialExposure }> {
      const { exposure, config: trial } = await decide(input);
      if (exposure.detail === ANOTHER_ASSIGNEE) return { exposure };
      if (!trial || exposure.status !== "applied") return {};
      try {
        const vendor = await module(trial.module);
        const payload = vendor.vendorBasePayload(input.payload, input.model, {
          subagent: input.subagent,
          ...(input.tools ? { tools: input.tools } : {}),
        });
        return payload === undefined
          ? {}
          : { payload, exposure: { ...exposure, version: vendor.VERSION } };
      } catch (error) {
        return { exposure: { ...exposure, status: "failed", detail: `request: ${String(error)}` } };
      }
    },
  };
}
