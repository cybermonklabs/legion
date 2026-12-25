import { mkdirSync, readFileSync, realpathSync, writeFileSync } from "node:fs";
import path from "node:path";

/** What a rig shell prints when its tree key went from tree-one to tree-two while it ran. */
export const KEY_CHANGED =
  "skill-scenarios: the checkout changed while the rig ran: its tree key was tree-one when the rig started and is tree-two as it ends\n";

/** A shell line that changes the key of the checkout given as $1. */
export const TREE_TWO = 'echo tree-two >"$1/key"';

/**
 * A checkout under `dir` whose label-texts.sh keys its tree as the line its `key` file holds,
 * tree-one after each `reset`, and counts each key it takes in `scans`.
 */
export function treeKeyCheckout(dir: string) {
  const checkout = path.join(dir, "current");
  const entry = path.join(checkout, "packages/pi-legion/scripts/skill-scenarios");
  mkdirSync(entry, { recursive: true });
  const key = path.join(checkout, "key");
  const scans = path.join(checkout, "scans");
  writeFileSync(
    path.join(entry, "label-texts.sh"),
    `echo scan >>${JSON.stringify(scans)}\ncat ${JSON.stringify(key)}\n`
  );
  const reset = () => {
    writeFileSync(key, "tree-one\n");
    writeFileSync(scans, "");
  };
  reset();
  return {
    checkout: realpathSync(checkout),
    reset,
    scanned: () => readFileSync(scans, "utf8").split("\n").filter(Boolean).length,
  };
}
