import { z } from "zod";
import {
  Rejected,
  requireFact,
  runControls,
  Target,
  validateReceipts,
} from "./staging-controller-list-evidence";

const usage = `bun scripts/e2e/staging-controller-list.ts --controls
bun scripts/e2e/staging-controller-list.ts --receipts FILE
  Set STAGING_DISPATCH_ORIGIN, STAGING_TEST_REPOSITORY and STAGING_LEGION_BUILD
  to the approved staging Dispatch HTTPS origin, dedicated owner/repo, and the
  deployed daemon's full Git commit. This is an offline receipt reader; it opens
  no connection and creates, closes or deletes nothing.

Capture prerequisite: provision seven run-owned fixtures in isolated staging
with a test-only Dispatch account and notifications disabled. The existing
scratch live rig proves delivery; it does not provision the aged waits or
capture the real staging controller's turns. Use the daemon's scheduled wake
for each fixture, not a manually published lookalike or the launch test tick.
Keep the deployed build and test-account routing readbacks, runtime-composed
controller prompt, daemon claim, before/after Envoy role holders, JetStream rows
(subject, sequence, time, envelope), and one bounded Oh My Pi agent_end frame.
Keep the raw Dispatch issue events (GET /api/v1/issues/{key}/events) for any ask,
and capture the ask command's result with the full ask ID.
Use the schema in this script to package the selected wire records and their
source paths. For facts, transcribe only from the retained fixture and turn
reads; for the queue keep both observations, observed wait clock and GitHub
comment/label events for the separate noise run. Keep the raw evidence private.
This validates consistency, not the authenticity or completeness of operator
exports. Review the named sources and the relevance of the chosen intervention
before attesting. The carrier must clean up only the records it created.`;

if (import.meta.main) {
  try {
    const args = process.argv.slice(2);
    if (args.length === 1 && args[0] === "--help") console.log(usage);
    else if (args.length === 1 && args[0] === "--controls") {
      console.log(
        JSON.stringify({ result: "deterministic-controls", controls: runControls() }, null, 2)
      );
    } else {
      const file = args[1];
      requireFact(
        args.length === 2 && args[0] === "--receipts" && file,
        "prerequisite:staging-capture",
        `provide an operator receipt bundle\n${usage}`
      );
      const input = Target.safeParse({
        origin: process.env.STAGING_DISPATCH_ORIGIN,
        repository: process.env.STAGING_TEST_REPOSITORY,
        build: process.env.STAGING_LEGION_BUILD,
      });
      requireFact(
        input.success,
        "prerequisite:staging-target",
        "set a validated staging origin, test repository and deployed build (see --help)"
      );
      const receipt = Bun.file(file);
      requireFact(
        await receipt.exists(),
        "prerequisite:staging-capture",
        "the operator receipt file does not exist"
      );
      console.log(JSON.stringify(validateReceipts(input.data, await receipt.json()), null, 2));
    }
  } catch (error) {
    // Do not dump malformed captured rows or a Zod error's values to a shared log.
    const detail =
      error instanceof z.ZodError
        ? error.issues.map((issue) => issue.path.join(".")).join(", ")
        : error instanceof Rejected
          ? error.message
          : "could not read or decode the checks or receipt bundle";
    console.error(`v-controller-list: ${detail}`);
    process.exitCode = 1;
  }
}
