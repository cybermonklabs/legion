/**
 * The census each plugin's carry-rule test takes of what its factory declares at load
 * (`declareCarryRules`, `@legion/pi-shared/carry-rules`): every name the plugin writes has exactly
 * one rule, and each rule is one Oh My Pi's `registerCarryRule` accepts. Its check is the one the
 * host makes (`registerCarryRule` in `packages/coding-agent/src/session/cold-entry-policy.ts` of
 * the resume-record member of INFRA-7923, at 66b7ad50): one of the five rules; `key` a field name
 * or a function; `untilField` a field name; `maxAgeMs` a positive finite number; `limit` a positive
 * whole number; `accepts`, `project` and `fold` functions, and `fold` only with a newest rule. A
 * field the host does not read is refused here too, so a misspelt one fails.
 *
 * Beside it, `carriedByRule`: what a record keeps of one name's entries under its rule, as that
 * file's `keepByRules` keeps them, which a plugin's test reads its readers over.
 */
import type {
  CarryContext,
  CarryEntry,
  CarryRule,
  CarryRuleOptions,
  CarryRuleSpec,
  PiApi,
} from "../src/pi-types";

/** One `registerCarryRule` call as the host received it. */
export interface CarryRuleCall {
  readonly name: string;
  readonly rule: unknown;
  readonly options: unknown;
}

const RULES: Record<CarryRule, true> = {
  "newest-on-path": true,
  newest: true,
  "all-on-path": true,
  all: true,
  none: true,
};
const SPEC_FIELDS: Record<keyof CarryRuleSpec, true> = {
  rule: true,
  accepts: true,
  key: true,
  untilField: true,
  maxAgeMs: true,
  limit: true,
  project: true,
  fold: true,
};
const OPTION_FIELDS: Record<keyof CarryRuleOptions, true> = {
  key: true,
  untilField: true,
  maxAgeMs: true,
};

/** A `registerCarryRule` that records each call into `calls`. */
export function carryRuleRecorder(calls: CarryRuleCall[]): NonNullable<PiApi["registerCarryRule"]> {
  return (name, rule, options) => {
    calls.push({ name, rule, options });
  };
}

/** Why the host refuses `call`, or undefined when it accepts it. */
function refusal(call: CarryRuleCall): string | undefined {
  const fields: Readonly<Record<string, true>> =
    typeof call.rule === "string" ? OPTION_FIELDS : SPEC_FIELDS;
  if (typeof call.rule === "string" && call.options !== undefined) {
    if (typeof call.options !== "object" || call.options === null) {
      return "the options are no object";
    }
  }
  const spec: Readonly<Record<string, unknown>> | undefined =
    typeof call.rule === "string"
      ? { ...(call.options as object | undefined), rule: call.rule }
      : typeof call.rule === "object" && call.rule !== null
        ? (call.rule as Readonly<Record<string, unknown>>)
        : undefined;
  if (spec === undefined) return "the rule is neither a rule name nor a spec";
  const { rule, key, untilField, maxAgeMs, limit, fold } = spec;
  if (typeof rule !== "string" || !Object.hasOwn(RULES, rule)) {
    return `the rule ${String(rule)} is none of the five`;
  }
  for (const field of Object.keys(spec)) {
    if (field !== "rule" && !Object.hasOwn(fields, field)) {
      return `the field ${field} is none the host reads`;
    }
  }
  if (key !== undefined && typeof key !== "function" && (typeof key !== "string" || key === "")) {
    return "key is neither a field name nor a function";
  }
  if (untilField !== undefined && (typeof untilField !== "string" || untilField === "")) {
    return "untilField is no field name";
  }
  if (
    maxAgeMs !== undefined &&
    (typeof maxAgeMs !== "number" || !Number.isFinite(maxAgeMs) || maxAgeMs <= 0)
  ) {
    return "maxAgeMs is no positive finite number";
  }
  if (limit !== undefined && !(Number.isSafeInteger(limit) && (limit as number) > 0)) {
    return "limit is no positive whole number";
  }
  for (const field of ["accepts", "project", "fold"]) {
    if (spec[field] !== undefined && typeof spec[field] !== "function") {
      return `${field} is no function`;
    }
  }
  if (fold !== undefined && rule !== "newest" && rule !== "newest-on-path") {
    return "fold takes a newest rule";
  }
  return undefined;
}

/**
 * What is wrong between the rules a factory declared (`calls`) and the names the plugin writes
 * (`written`): a name with no rule, a name with more than one, a rule for a name the plugin does
 * not write, and a rule the host refuses. Empty when every written name has one rule the host
 * accepts.
 */
export function carryCensusFindings(
  calls: readonly CarryRuleCall[],
  written: readonly string[]
): string[] {
  const findings: string[] = [];
  const writtenNames = new Set(written);
  for (const name of writtenNames) {
    const count = calls.filter((call) => call.name === name).length;
    if (count === 0) findings.push(`${name}: written with no carry rule`);
    if (count > 1) findings.push(`${name}: ${count} carry rules`);
  }
  for (const call of calls) {
    if (!writtenNames.has(call.name)) {
      findings.push(`${call.name}: a carry rule for a name the plugin does not write`);
    }
    const refused = refusal(call);
    if (refused !== undefined) findings.push(`${call.name}: ${refused}`);
  }
  return findings;
}

/** One call a factory made on its host: the member, and what its first argument names (an
 *  event, a command, a custom type, or a tool's `name`). */
export interface HostCall {
  readonly member: string;
  readonly names: string | undefined;
}

/** What `value`, a host call's first argument, names. */
function named(value: unknown): string | undefined {
  if (typeof value === "string") return value;
  if (typeof value === "object" && value !== null && "name" in value) {
    return typeof value.name === "string" ? value.name : undefined;
  }
  return undefined;
}

/**
 * `host` with each of its methods recording into `calls` the call it takes, before it runs, so a
 * test reads what a factory did on its host at load. `registerCarryRule` is left out of the
 * record: the test compares a host that has it with one that does not.
 */
export function recordingHost<T extends object>(host: T, calls: HostCall[]): T {
  return new Proxy(host, {
    get(object, key) {
      const value = Reflect.get(object, key, object) as unknown;
      if (typeof value !== "function" || typeof key !== "string") return value;
      return (...args: unknown[]) => {
        if (key !== "registerCarryRule") calls.push({ member: key, names: named(args[0]) });
        return value.apply(object, args);
      };
    },
  });
}

/** The record being built, for `carriedByRule`: its session and the compaction's time, which
 *  entries lie on the compaction's branch (all of them unless it says), and each such entry's
 *  newest `message`/`custom_message` time up to it. */
export interface CarryScope {
  readonly sessionId: string;
  readonly now: number;
  readonly onPath?: (entry: CarryEntry) => boolean;
  readonly pathTime?: (entry: CarryEntry) => number | undefined;
}

/** The payload field `field` of `entry`, as the host reads a `key` or an `untilField`. */
function payloadField(entry: CarryEntry, field: string): unknown {
  const payload = entry.type === "custom" ? entry.data : entry.details;
  return typeof payload === "object" && payload !== null ? Reflect.get(payload, field) : undefined;
}

/**
 * What a compaction's record keeps of `entries`, the entries of one name before its cut in file
 * order, under `spec`, as Oh My Pi's `keepByRules` keeps them: of the entries `accepts` takes (and
 * only on the branch for an `*-on-path` rule), every one in force for an `all` rule; for a newest
 * rule, the newest of each key while it is in force, or the fold of the key's entries framed as its
 * newest; then `limit`, then `project`. In file order.
 */
export function carriedByRule(
  spec: CarryRuleSpec,
  entries: readonly CarryEntry[],
  scope: CarryScope
): CarryEntry[] {
  const contextOf = (entry: CarryEntry): CarryContext => {
    const onPath = scope.onPath?.(entry) ?? true;
    return {
      sessionId: scope.sessionId,
      now: scope.now,
      onPath,
      pathTime: onPath ? scope.pathTime?.(entry) : undefined,
    };
  };
  const inForce = (entry: CarryEntry): boolean => {
    const field = spec.untilField === undefined ? undefined : payloadField(entry, spec.untilField);
    const until =
      typeof field === "number" ? field : spec.untilField === undefined ? Infinity : -Infinity;
    const aged =
      spec.maxAgeMs === undefined ? Infinity : Date.parse(String(entry.timestamp)) + spec.maxAgeMs;
    return Math.min(until, Number.isNaN(aged) ? -Infinity : aged) > scope.now;
  };
  const kept = new Map<number, CarryEntry>();
  const newest = new Map<string, number>();
  const folds = new Map<string, number[]>();
  entries.forEach((entry, order) => {
    const context = contextOf(entry);
    if (spec.rule === "none") return;
    if (!context.onPath && (spec.rule === "newest-on-path" || spec.rule === "all-on-path")) return;
    if (spec.accepts !== undefined && !spec.accepts(entry, context)) return;
    if (spec.rule === "all" || spec.rule === "all-on-path") {
      if (inForce(entry)) kept.set(order, entry);
      return;
    }
    const keyed =
      typeof spec.key === "function"
        ? spec.key(entry, context)
        : spec.key === undefined
          ? ""
          : (JSON.stringify(payloadField(entry, spec.key)) ?? "");
    const keys = typeof keyed === "string" || keyed === undefined ? [keyed ?? ""] : [...keyed];
    if (keys.length === 0) return;
    if (spec.fold !== undefined) {
      newest.set(keys[0] ?? "", order);
      folds.set(keys[0] ?? "", [...(folds.get(keys[0] ?? "") ?? []), order]);
      return;
    }
    for (const key of keys) newest.set(key, order);
  });
  for (const [key, order] of newest) {
    const entry = entries[order];
    if (entry === undefined || !inForce(entry)) continue;
    const folded = folds.get(key);
    if (folded === undefined || spec.fold === undefined) {
      kept.set(order, entry);
      continue;
    }
    let result: CarryEntry | undefined;
    for (const index of folded) {
      const each = entries[index];
      if (each !== undefined) result = spec.fold(result, each, contextOf(each));
    }
    if (result !== undefined) {
      kept.set(order, {
        ...result,
        type: entry.type,
        id: entry.id,
        parentId: entry.parentId,
        timestamp: entry.timestamp,
        customType: entry.customType,
      });
    }
  }
  const ordered = [...kept].sort(([a], [b]) => a - b);
  const limited = spec.limit === undefined ? ordered : ordered.slice(-spec.limit);
  return limited.map(([, entry]) => (spec.project === undefined ? entry : spec.project(entry)));
}
