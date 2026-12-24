import { readFileSync, statSync } from "node:fs";
import { dirname, isAbsolute, join } from "node:path";

/** The file that declares the vendor base prompt trial; unset, every prompt stays as Oh My Pi built it. */
export const vendorBaseTrialVariable = "LEGION_VENDOR_BASE_TRIAL";

export interface TrialModel {
  readonly provider: string;
  readonly id: string;
  readonly api?: string;
}

interface Options {
  readonly subagent?: boolean;
}

/** The module the operator mounts beside the trial file; its text never enters this repository. */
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

function fnv1a32(text: string): number {
  let hash = 0x811c9dc5;
  for (let i = 0; i < text.length; i++) hash = Math.imul(hash ^ text.charCodeAt(i), 0x01000193);
  return hash >>> 0;
}

/** The arm of `key`: GrowthBook v2 bucketing of the experiment name and the key, scaled by the arms' weights. */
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

/** The trial a file declares; throws naming what is wrong. */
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

interface RosterEntry {
  readonly id: string;
  readonly kind: string;
  readonly parentId?: string;
  readonly session: { readonly sessionManager: { getSessionId(): string } } | null;
}

/** The session id of the top-level session a subagent descends from, through the agent registry. */
export function rootSessionOf(
  sessionID: string,
  roster: readonly RosterEntry[]
): string | undefined {
  let current = roster.find((entry) => entry.session?.sessionManager.getSessionId() === sessionID);
  const seen = new Set<string>();
  while (
    current &&
    current.kind !== "main" &&
    current.parentId !== undefined &&
    !seen.has(current.id)
  ) {
    seen.add(current.id);
    const parentId: string = current.parentId;
    current = roster.find((entry) => entry.id === parentId);
  }
  return current?.kind === "main" ? current.session?.sessionManager.getSessionId() : undefined;
}

export interface TrialDependencies {
  readonly configPath: string | undefined;
  readonly now: () => number;
  readonly assigneeOf: (issueKey: string) => Promise<string | undefined>;
  readonly importModule: (path: string) => Promise<VendorBaseModule>;
}

interface TrialInput {
  readonly model?: TrialModel;
  readonly subagent: boolean;
  readonly issueKey?: string;
}

/**
 * The vendor base prompt trial: an issue's every role shares the arm its issue key draws, only issues of
 * the named assignee take part, and in the vendor arm the mounted module replaces Oh My Pi's base prompt.
 */
export function createVendorBaseTrial(deps: TrialDependencies) {
  let cached: { stamp: string; config?: TrialConfig; error?: string } | undefined;
  let loaded: { stamp: string; module: Promise<VendorBaseModule> } | undefined;
  const assignees = new Map<string, { value: string | undefined; at: number }>();

  const stampOf = (path: string): string => {
    const info = statSync(path);
    return `${info.dev}:${info.ino}:${info.size}:${info.mtimeMs}`;
  };
  const config = (): { config?: TrialConfig; error?: string } => {
    if (!deps.configPath) return { error: "no trial file" };
    try {
      const stamp = stampOf(deps.configPath);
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
  const module = (path: string): Promise<VendorBaseModule> => {
    const stamp = stampOf(path);
    if (loaded?.stamp !== stamp)
      loaded = { stamp, module: deps.importModule(`${path}?v=${encodeURIComponent(stamp)}`) };
    return loaded.module;
  };
  const assignee = async (issueKey: string): Promise<string | undefined> => {
    const hit = assignees.get(issueKey);
    if (hit && deps.now() - hit.at < ASSIGNEE_TTL_MS) return hit.value;
    const value = await deps.assigneeOf(issueKey);
    assignees.set(issueKey, { value, at: deps.now() });
    return value;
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

    async payload<T>(input: TrialInput & { readonly payload: T }): Promise<T | undefined> {
      const { exposure, config: trial } = await decide(input.issueKey);
      if (!trial || exposure.status !== "applied") return undefined;
      try {
        return (await module(trial.module)).vendorBasePayload(input.payload, input.model, {
          subagent: input.subagent,
        });
      } catch {
        return undefined;
      }
    },
  };
}
