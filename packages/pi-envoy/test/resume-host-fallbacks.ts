import { expect } from "bun:test";
import { writeFile } from "node:fs/promises";
import * as path from "node:path";
import { assertEffectsAfterAdmission, assertStoredCoverage } from "./resume-host-coverage";
import {
  ANSWER_WORDS,
  digest,
  life,
  type Proof,
  privateSnapshot,
  prompt,
  records,
  restore,
  textOf,
  withoutResume,
} from "./resume-host-fixture";

export const FALLBACKS = [
  "no-compaction",
  "no-record",
  "oversized",
  "older-format",
  "structurally-unreadable",
  "unreadable-state",
  "bad-state",
] as const;
export type Fallback = (typeof FALLBACKS)[number];

/** Change only the intended invalid-record property of a genuinely produced transcript. */
export function fallbackInput(text: string, kind: Fallback) {
  if (kind === "no-record") return withoutResume(text);
  const all = records(text);
  const newest = all.findLast((entry) => entry.type === "compaction");
  if (!newest) throw new Error("the fallback control needs an actual produced compaction");
  const parents = new Map(
    all.filter((entry) => entry.type === "compaction").map((entry) => [entry.id, entry.parentId])
  );
  return text
    .split("\n")
    .flatMap((line) => {
      if (!line) return [line];
      const entry = JSON.parse(line);
      if (kind === "no-compaction") {
        if (entry.type === "compaction") return [];
        let parent = entry.parentId;
        const seen = new Set<unknown>();
        while (parents.has(parent) && !seen.has(parent)) {
          seen.add(parent);
          parent = parents.get(parent);
        }
        if (parent === entry.parentId) return [line];
        return [JSON.stringify({ ...entry, parentId: parent })];
      }
      if (entry.id !== newest.id) return [line];
      if (kind === "oversized") entry.resume.oversizedControl = ANSWER_WORDS.repeat(150);
      if (kind === "older-format") entry.resume.version = 0;
      if (kind === "structurally-unreadable") entry.resume.carried = null;
      if (kind === "unreadable-state" || kind === "bad-state") {
        const id = "fixture.real-plugin-driver";
        if (typeof entry.resume.reducers.states[id] !== "string")
          throw new Error("the real record contains no driver reducer state");
        entry.resume.reducers.states[id] =
          kind === "unreadable-state"
            ? "this-is-not-a-zstd-state"
            : Buffer.from(Bun.zstdCompressSync(Buffer.from('{"entries":"invalid"}'))).toString(
                "base64"
              );
      }
      return [JSON.stringify(entry)];
    })
    .join("\n");
}

/**
 * Each arm is a fresh actual host. No extension explicitly completes history in either arm.
 * Once both are captured, the original transcript and then the original private state are put
 * back whether the comparison passes or throws, the second even when the first fails, so no later
 * case starts from this case's candidate.
 */
export async function compareFullFallback(
  proof: Proof,
  label: Fallback | "before-half",
  candidate: string
) {
  const original = await textOf(proof);
  const resetPrivate = await privateSnapshot(proof, `${label}-private`);
  try {
    const requests: unknown[] = [];
    const effects: unknown[] = [];
    const measurements: unknown[] = [];
    const contextOnly = label === "no-compaction" || label === "before-half";
    for (const [arm, input] of [candidate, withoutResume(candidate)].entries()) {
      await restore(proof, input);
      await resetPrivate();
      const from = proof.pane.requests.length;
      const wireFrom = proof.services.wire.length;
      const effectsFrom = proof.services.effects.length;
      let context: unknown;
      const guard = arm === 0 && (label === "bad-state" || label === "unreadable-state");
      const measured = await life(
        proof,
        async (rpc) => {
          if (contextOnly) {
            // A complete 50 MiB uncompacted conversation need not fit the provider's context window.
            // c-resume-reads requires the same open, not an over-budget provider call.
            context = (await rpc.command({ type: "get_messages" })).data;
          } else {
            await prompt(
              proof,
              rpc,
              "Read the same generated session through the required complete-history path."
            );
          }
        },
        guard
          ? { fullAdmission: true, idStart: 0x73000000 }
          : { partial: false, idStart: 0x73000000 }
      );
      const provider = proof.pane.requests
        .slice(from)
        .filter((request) => request.path === "/anthropic/v1/messages");
      if (!contextOnly) expect(provider.length).toBeGreaterThan(0);
      const file = (await proof.pane.session()).file;
      const coverage = assertStoredCoverage(measured.trace, file, Buffer.byteLength(input, "utf8"));
      const startup = measured.observations.find((row) => row.phase === "status");
      expect(startup).toBeDefined();
      if (guard) {
        expect(startup!.loads).toEqual({ partial: 1, full: 0, history: 1 });
        const reads = measured.trace
          .slice(0, coverage.admission)
          .filter((event) => event.event === "read.end" && event.file === file);
        const suffix = reads.filter((event) => event.operation === "suffix");
        expect(suffix, "a near-end bad-state record needs one genuine suffix read").toHaveLength(1);
        const actualBytes = reads.reduce((sum, event) => sum + event.bytes!, 0);
        expect(
          actualBytes,
          "admission must not reread more than the stored file plus its one suffix"
        ).toBeLessThanOrEqual(coverage.storedBytes + suffix[0]!.bytes!);
      }
      const startupEffects = assertEffectsAfterAdmission(
        proof.services.wire.slice(wireFrom),
        measured.traceOffset + coverage.admission + 1
      );
      requests.push(contextOnly ? context : provider);
      effects.push(
        proof.services.effects.slice(effectsFrom).map(({ path, body }) => ({ path, body }))
      );
      measurements.push({
        ...measured,
        ...coverage,
        rawStartupLoads: startup!.loads,
        guard,
        startupEffects,
      });
    }
    expect(requests[0]).toEqual(requests[1]);
    expect(effects[0]).toEqual(effects[1]);
    await writeFile(
      path.join(proof.output, `${label}.json`),
      JSON.stringify(
        {
          input: digest(candidate),
          contextOnly,
          measurements,
          requests: requests[0],
          effects: effects[0],
        },
        null,
        2
      )
    );
  } finally {
    try {
      await restore(proof, original);
    } finally {
      await resetPrivate();
    }
  }
}
