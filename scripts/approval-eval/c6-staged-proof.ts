import { run as coverage } from "./__tests__/c6-staged-proof-coverage";
import { run as crash } from "./__tests__/c6-staged-proof-crash";
import { run as expiry } from "./__tests__/c6-staged-proof-expiry";
import { run as guide } from "./__tests__/c6-staged-proof-guide";
import { run as integrity } from "./__tests__/c6-staged-proof-integrity";
import { run as leak } from "./__tests__/c6-staged-proof-leak";
import { run as newFact } from "./__tests__/c6-staged-proof-new-fact";
import { run as retry } from "./__tests__/c6-staged-proof-retry";
import { run as transient } from "./__tests__/c6-staged-proof-transient";

const scenarios = {
  guide,
  leak,
  coverage,
  retry,
  transient,
  crash,
  expiry,
  integrity,
  "new-fact": newFact,
};

export async function runC6ProofScenario(name: keyof typeof scenarios) {
  await scenarios[name]();
}

if (import.meta.main) {
  const names = Object.keys(scenarios) as (keyof typeof scenarios)[];
  const flag = Bun.argv[2];
  const selected = names.filter((name) => flag === undefined || flag === `--${name}-only`);
  if (selected.length === 0) throw new Error(`Unknown C6 proof scenario: ${flag}`);
  for (const name of selected) await runC6ProofScenario(name);
}
