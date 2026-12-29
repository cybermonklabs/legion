import { appendFileSync } from "node:fs";
import { join } from "node:path";

const TELLS_SAVES = "flushSyncThenConfirm";

interface ExtensionApi {
  on(
    event: "session_start",
    handler: (event: unknown, context: { readonly sessionManager: object }) => void
  ): void;
}

/** An extension that takes from Oh My Pi the function that tells when a line is saved, before a plugin that loads later looks for it. */
export default function olderBuild(pi: ExtensionApi): void {
  const evidence = process.env.LEGION_HOST_RECORDS_PROOF_DIR;
  if (evidence === undefined) throw new Error("LEGION_HOST_RECORDS_PROOF_DIR names no directory");
  pi.on("session_start", (_event, { sessionManager }) => {
    const had = TELLS_SAVES in sessionManager;
    for (
      let holder: object | null = sessionManager;
      holder !== null;
      holder = Object.getPrototypeOf(holder)
    )
      if (Object.hasOwn(holder, TELLS_SAVES)) Reflect.deleteProperty(holder, TELLS_SAVES);
    appendFileSync(
      join(evidence, "older-build.jsonl"),
      `${JSON.stringify({ at: Date.now(), had, has: TELLS_SAVES in sessionManager })}\n`
    );
  });
}
