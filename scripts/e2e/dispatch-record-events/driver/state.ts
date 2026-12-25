import { existsSync, readFileSync, writeFileSync } from "node:fs";
import type { Json } from "./http";
import { options } from "./options";

export function loadState(): Json {
  return options.stateFile && existsSync(options.stateFile)
    ? JSON.parse(readFileSync(options.stateFile, "utf8"))
    : {};
}

export function saveState(state: Json): void {
  writeFileSync(options.stateFile, JSON.stringify(state, null, 2));
}

export const sessions = { alice: "", bob: "" };
