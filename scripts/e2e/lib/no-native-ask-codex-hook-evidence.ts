import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { fields } from "./live-conversation-runtime";
import { nativeHookAbort, renderedHookAborts } from "./no-native-ask-codex-hooks";
import { emptyHookCounts } from "./no-native-ask-codex-shards";

export function inspectCodexHookEvidence(work: string) {
  const counts = emptyHookCounts();
  for (const entry of readdirSync(work, { withFileTypes: true })) {
    if (!entry.isDirectory() || !entry.name.startsWith("codex-")) continue;
    const directory = join(work, entry.name);
    const wire = join(directory, "backend.wire.jsonl");
    if (existsSync(wire)) {
      const rows = readFileSync(wire, "utf8")
        .split("\n")
        .filter(Boolean)
        .map((line) => fields(JSON.parse(line)))
        .filter(({ direction }) => direction === "server");
      const seen = new Set<string>();
      if (rows.length) counts.wires++;
      for (const { packet } of rows) {
        const abort = nativeHookAbort(fields(packet), seen);
        if (abort) {
          counts.aborts++;
          console.error(
            `ARCHIVE HOOK ABORT ${entry.name} thread=${abort.thread} hook=${abort.hook}`
          );
        }
      }
    }
    for (const file of readdirSync(directory)) {
      const source =
        file === "exec.log"
          ? "execLogs"
          : file.endsWith(".screen.txt") && !file.startsWith("served.")
            ? "panes"
            : undefined;
      if (!source) continue;
      const output = readFileSync(join(directory, file), "utf8");
      if (!output.trim()) continue;
      counts[source]++;
      for (const abort of renderedHookAborts(output, [])) {
        counts.aborts++;
        console.error(`ARCHIVE HOOK ABORT ${entry.name} ${file} hook=${abort.hook}`);
      }
    }
  }
  return counts;
}
