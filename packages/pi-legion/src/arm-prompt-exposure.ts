import { readFileSync } from "node:fs";
import { basename, dirname, isAbsolute, join } from "node:path";
import { prompt as ompPrompt } from "@oh-my-pi/pi-utils";

import * as host from "@oh-my-pi/pi-coding-agent";
const manifestSuffix = ".arms.json";

export const systemPromptArmsVariable = "LEGION_SYSTEM_PROMPT_ARMS_FILE";

interface AuthenticatedLaunch {
  readonly claimToken: string;
  readonly generation: number;
  readonly issue: string;
  readonly sessionID: string;
}

interface PromptArmSpan {
  readonly experiment: string;
  readonly arm: string;
  readonly start: number;
  readonly end: number;
}

interface ArmExposure {
  readonly v: 1;
  readonly live: {
    readonly experiment: string;
    readonly arm: string;
    readonly issueKey: string;
    readonly intendedText: string;
    readonly surface: "system_prompt";
  };
}

export type RecordArmPrompt = (session: string, event: unknown) => void;

export interface LaunchTrialPrompt {
  readonly prompt: string;
  readonly arms: readonly ArmExposure[];
}

interface TrialRosterEntry {
  readonly id: string;
  readonly kind: string;
  readonly parentId?: string;
  readonly session: { readonly sessionManager: { getSessionId(): string } } | null;
}

export class TrialPromptLineage {
  readonly #roots = new Map<string, LaunchTrialPrompt>();

  register(rootSessionID: string, trial: LaunchTrialPrompt): void {
    this.#roots.set(rootSessionID, trial);
  }

  forget(rootSessionID: string): void {
    this.#roots.delete(rootSessionID);
  }

  soleRootSessionID(): string | undefined {
    return this.#roots.size === 1 ? this.#roots.keys().next().value : undefined;
  }

  child(
    sessionID: string,
    roster: readonly TrialRosterEntry[]
  ):
    | {
        readonly kind: "verified";
        readonly rootSessionID: string;
        readonly trial: LaunchTrialPrompt;
      }
    | { readonly kind: "unverified" }
    | undefined {
    if (this.#roots.size === 0 || !sessionID) return undefined;
    const own = roster.filter(
      (entry) => entry.session?.sessionManager.getSessionId() === sessionID
    );
    if (own.length !== 1 || own[0]?.kind !== "sub") return undefined;
    const seen = new Set([own[0].id]);
    let current = own[0];
    while (
      current.kind === "sub" &&
      current.parentId !== undefined &&
      !seen.has(current.parentId)
    ) {
      const parents = roster.filter((entry) => entry.id === current.parentId);
      const parent = parents[0];
      if (parents.length !== 1 || !parent?.session) break;
      if (parent.kind === "main") {
        const rootSessionID = parent.session.sessionManager.getSessionId();
        const trial = this.#roots.get(rootSessionID);
        return trial === undefined ? undefined : { kind: "verified", rootSessionID, trial };
      }
      current = parent;
      seen.add(current.id);
    }
    return { kind: "unverified" };
  }
}

// Agent Registry is process-wide, including nested Task sessions whose plugins load independently.
const lineageKey = Symbol.for("@legion/pi-legion/authenticated-trial-prompts");
const registries = globalThis as typeof globalThis & {
  [lineageKey]?: WeakMap<object, TrialPromptLineage>;
};

export function liveTrialRoster() {
  const roster = host.AgentRegistry?.global();
  if (!roster) return undefined;
  registries[lineageKey] ??= new WeakMap();
  const lineages = registries[lineageKey];
  let lineage = lineages.get(roster);
  if (!lineage) {
    lineage = new TrialPromptLineage();
    lineages.set(roster, lineage);
  }
  return { roster, lineage };
}

function recordOf(value: unknown): Record<string, unknown> | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

function containsPrompt(content: unknown, prompt: string): boolean {
  if (typeof content === "string") return content.includes(prompt);
  return (
    Array.isArray(content) &&
    content.some((block) => {
      const text = recordOf(block)?.text;
      return typeof text === "string" && text.includes(prompt);
    })
  );
}

function leadingSystemPrompt(messages: unknown, prompt: string): boolean {
  if (!Array.isArray(messages)) return false;
  for (const message of messages) {
    const item = recordOf(message);
    if (item?.role !== "system" && item?.role !== "developer") return false;
    if (containsPrompt(item.content, prompt)) return true;
  }
  return false;
}

function carriesSystemPrompt(event: unknown, prompt: string): boolean {
  const payload = recordOf(recordOf(event)?.payload);
  if (!payload) return false;
  if (containsPrompt(payload.instructions, prompt) || containsPrompt(payload.system, prompt))
    return true;
  if (containsPrompt(recordOf(payload.systemInstruction)?.parts, prompt)) return true;
  // OpenAI can encode system blocks as leading developer items. Do not scan past this
  // prefix: subsequent developer messages can come from a rules refresh.
  return (
    leadingSystemPrompt(payload.input, prompt) || leadingSystemPrompt(payload.messages, prompt)
  );
}

export function readLaunchTrialPrompt(
  manifestPath: string,
  bootTokenPath: string,
  launch: AuthenticatedLaunch
): LaunchTrialPrompt | undefined {
  if (!isAbsolute(bootTokenPath) || !/^[a-z0-9-]+$/.test(launch.claimToken)) return undefined;
  const bootName = basename(bootTokenPath);
  const promptName =
    bootName === launch.claimToken
      ? `${launch.claimToken}-system-prompt.md`
      : bootName === "LEGION_BOOT_TOKEN" &&
          basename(dirname(bootTokenPath)) === `g${launch.generation}`
        ? "system-prompt.md"
        : undefined;
  if (promptName === undefined) return undefined;
  const promptPath = join(dirname(bootTokenPath), promptName);
  if (manifestPath !== `${promptPath}${manifestSuffix}`) return undefined;
  const manifest = recordOf(JSON.parse(readFileSync(manifestPath, "utf8")));
  if (
    manifest?.claim !== launch.claimToken ||
    manifest.generation !== launch.generation ||
    manifest.issue !== launch.issue ||
    !Array.isArray(manifest.spans)
  )
    return undefined;
  const promptBytes = readFileSync(promptPath);
  // Oh My Pi formats the appended file as part of rendering its project prompt.
  const prompt = ompPrompt.format(promptBytes.toString("utf8"), { renderPhase: "post-render" });
  const spans: readonly unknown[] = manifest.spans;
  const records: ArmExposure[] = [];
  for (const span of spans) {
    const { experiment, arm, start, end } = (recordOf(span) ?? {}) as Partial<PromptArmSpan>;
    if (
      typeof experiment !== "string" ||
      typeof arm !== "string" ||
      !/^[a-zA-Z0-9_-]+$/.test(experiment) ||
      !/^[a-zA-Z0-9_-]+$/.test(arm) ||
      typeof start !== "number" ||
      !Number.isSafeInteger(start) ||
      typeof end !== "number" ||
      !Number.isSafeInteger(end) ||
      start < 0 ||
      end <= start ||
      end > promptBytes.length
    ) {
      throw new Error("invalid system prompt arm span");
    }
    const text = ompPrompt.format(promptBytes.toString("utf8", start, end), {
      renderPhase: "post-render",
    });
    if (text !== "" && prompt.includes(text)) {
      records.push({
        v: 1,
        live: {
          experiment,
          arm,
          issueKey: launch.issue,
          intendedText: text,
          surface: "system_prompt",
        },
      });
    }
  }
  return records.length > 0 ? { prompt, arms: records } : undefined;
}

export function armPromptExposure(
  trial: LaunchTrialPrompt,
  launchSession: string,
  append: (type: "experiments", data: ArmExposure) => void
): RecordArmPrompt {
  let pending = true;
  return (session, event) => {
    if (!pending || session !== launchSession || !carriesSystemPrompt(event, trial.prompt)) return;
    for (const record of trial.arms) append("experiments", record);
    pending = false;
  };
}
