// What a run's phases share: state.json, which one phase writes and a later one reads, and the
// dsession cookies of alice and bob, which each phase that signs them in sets.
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
