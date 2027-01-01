import { closeSync, fstatSync, openSync, readFileSync } from "node:fs";
import { isMode, type Mode, parseDuration } from "./graph-config.ts";
import { asObject, isStrings } from "./json.ts";

const REPOSITORY = /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/;
export const ISSUE_KEY = /^[A-Z][A-Z0-9]*-\d+$/;

export function learningIssueOf(value: unknown, mode: "off" | "propose") {
  if (mode === "off") return;
  const issue = typeof value === "string" ? value.trim().replace(/^dispatch:\/\//, "") : "";
  if (!ISSUE_KEY.test(issue))
    throw new ConfigError("learning: propose requires learning_to to name a Dispatch issue");
  return issue;
}

export const MAX_REPORT_ITEMS = 50;
export const MAX_REPORT_UNITS = 32_000;

export function optionalReportLimit(
  value: unknown,
  field: string,
  maximum?: number
): number | undefined {
  if (value === undefined) return;
  if (typeof value !== "number" || !Number.isSafeInteger(value) || value < 1)
    throw new ConfigError(`${field} must be a positive integer`);
  if (maximum !== undefined && value > maximum)
    throw new ConfigError(`${field} must be at most ${maximum}`);
  return value;
}

export class ConfigError extends Error {
  override name = "ConfigError";
}

export function mapping(value: unknown, field: string): Record<string, unknown> {
  const object = asObject(value);
  if (!object) throw new ConfigError(`${field} must be a mapping`);
  return object;
}

export function optionalMapping(value: unknown, field: string): Record<string, unknown> {
  return value === undefined ? {} : mapping(value, field);
}

export function nonemptyString(value: unknown, field: string): string {
  if (typeof value !== "string" || value.trim() === "") {
    throw new ConfigError(`${field} must be a nonempty string`);
  }
  return value;
}

export function optionalString(value: unknown, field: string): string | undefined {
  return value === undefined ? undefined : nonemptyString(value, field);
}

export function stringList(value: unknown, field: string): string[] {
  if (value === undefined) return [];
  if (!isStrings(value) || value.some((entry) => entry.trim() === "")) {
    throw new ConfigError(`${field} must be a list of nonempty strings`);
  }
  return value;
}

export function modeOf(value: unknown, field: string): Mode {
  if (!isMode(value)) throw new ConfigError(`${field} must be off, shadow or decide`);
  return value;
}

export function durationMs(value: unknown, field: string, fallback?: number): number {
  if (value === undefined && fallback !== undefined) return fallback;
  const text = nonemptyString(value, field);
  try {
    return parseDuration(text);
  } catch (error) {
    throw new ConfigError(`${field}: ${error instanceof Error ? error.message : String(error)}`, {
      cause: error,
    });
  }
}
export type DeploymentRepository = string | { repository: string; preview_artifact?: string };

export function deploymentRepositories(value: unknown): DeploymentRepository[] {
  const field = "github.deploy_repositories";
  if (value === undefined) return [];
  if (!Array.isArray(value)) throw new ConfigError(`${field} must be a list`);
  return value.map((entry: unknown, index) => {
    const item = `${field}[${index}]`;
    const options = typeof entry === "string" ? undefined : mapping(entry, item);
    const repository = options ? nonemptyString(options.repository, `${item}.repository`) : entry;
    if (typeof repository !== "string" || !REPOSITORY.test(repository)) {
      throw new ConfigError(`${item} must name an <owner>/<repo> repository`);
    }
    if (!options) return repository;
    return {
      repository,
      preview_artifact: optionalString(options.preview_artifact, `${item}.preview_artifact`),
    };
  });
}

export function readConfigFile(path: string): { raw: Record<string, unknown>; changed_at: string } {
  const file = openSync(path, "r");
  let text: string;
  let changed_at: string;
  try {
    const before = fstatSync(file, { bigint: true });
    text = readFileSync(file, "utf8");
    const after = fstatSync(file, { bigint: true });
    if (
      before.mtimeNs !== after.mtimeNs ||
      before.ctimeNs !== after.ctimeNs ||
      before.size !== after.size
    ) {
      throw new ConfigError("config changed while being read");
    }
    changed_at = after.mtime.toISOString();
  } finally {
    closeSync(file);
  }

  let parsed: unknown;
  try {
    parsed = Bun.YAML.parse(text);
  } catch (error) {
    const lines = text.trimEnd().split(/\r?\n/);
    let location = "";
    for (let end = lines.length - 1; end >= 0 && end >= lines.length - 20; end--) {
      try {
        Bun.YAML.parse(lines.slice(0, end).join("\n"));
        location = ` near line ${end + 1} (after the last parseable prefix)`;
        break;
      } catch {}
    }
    throw new ConfigError(
      `invalid YAML${location}: ${error instanceof Error ? error.message : String(error)}`,
      {
        cause: error,
      }
    );
  }
  return { raw: mapping(parsed, "config"), changed_at };
}
