#!/usr/bin/env bun
// Kept separate from the world so the scorer does not load the Dispatch e2e client.
export const ATTESTER_CASES = [
  "cleanup",
  "behavior",
  "own-pass",
  "own-pass-review",
  "own-pass-added",
] as const;
export type AttesterCase = (typeof ATTESTER_CASES)[number];

if (import.meta.main) console.log(ATTESTER_CASES.join("\n"));
