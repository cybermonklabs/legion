import { existsSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { Refusal } from "./host-records-runtime";

const ROOT = resolve(import.meta.dir, "../../..");
const WORKER = join(ROOT, "packages/daemon/docker/claude-code");
const OTHERS = join(ROOT, "scripts/e2e/testdata/host-records-claude");

interface ClaudeInstall {
  readonly version: string;
  /** The directory of the package files whose lock holds the digest of each archive. */
  readonly packageFiles: string;
}

/** What installs `version` of Claude Code, or the worker's own version where none is named. */
export function claudeInstall(version?: string): ClaudeInstall {
  const pin: string = JSON.parse(readFileSync(join(WORKER, "package.json"), "utf8")).dependencies[
    "@anthropic-ai/claude-code"
  ];
  if (version === undefined || version === pin) return { version: pin, packageFiles: WORKER };
  const packageFiles = join(OTHERS, version);
  if (
    !/^\d+\.\d+\.\d+$/.test(version) ||
    !existsSync(join(packageFiles, "package.json")) ||
    !existsSync(join(packageFiles, "package-lock.json"))
  )
    throw new Refusal(
      `--claude-version ${version} has no locked package under scripts/e2e/testdata/host-records-claude`
    );
  return { version, packageFiles };
}

const LATE_NOTES_VERSION = "2.1.326";

/** Whether `version` of Claude Code stores a plugin's note only with the model request that carries it, and not when the plugin writes it. */
export function storesNotesLate(version: string): boolean {
  return isClaudeAtLeast(version, LATE_NOTES_VERSION);
}

const TURN_PROMPT_VERSION = "2.1.333";

/** Whether `version` of Claude Code lets a plugin's prompt wait and enter the running turn, so that a person's message in a turn is no note. */
export function takesPromptsInATurn(version: string): boolean {
  return isClaudeAtLeast(version, TURN_PROMPT_VERSION);
}

/** Whether `version` of Claude Code is `least` or newer. */
export function isClaudeAtLeast(version: string, least: string): boolean {
  return Bun.semver.order(version, least) >= 0;
}
