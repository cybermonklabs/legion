import { expect } from "bun:test";
import { writeFile } from "node:fs/promises";
import * as path from "node:path";
import type { ContextDigest } from "./resume-host-context-digest";
import { assertEffectsAfterAdmission, assertStoredCoverage } from "./resume-host-coverage";
import {
  ANSWER_WORDS,
  digest,
  life,
  liveContextDigest,
  type Proof,
  privateSnapshot,
  prompt,
  type RpcContextReply,
  records,
  restore,
  rpcContextDigest,
  rpcV2Transport,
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

/** The failure of a context-only comparison whose two complete-history opens hold as many
 *  messages and as many bytes of them, but different text. */
export const CONTEXT_DIGEST_DIFFERS = "the complete-history opens differ in their context digest";

export interface FullFallbackOptions {
  /** The second arm's input: by default the candidate without its resume records. */
  readonly full?: string;
  /** The name the case's evidence files carry: by default its label. */
  readonly name?: string;
  /**
   * A context-only case also asks each arm's host, on protocol v2 (`rpcV2Transport`), for its whole
   * `get_messages` reply once, and requires that reply's digest to be the live array's. With
   * `"measure"`, the host may refuse a reply past its 64 MiB reassembly limit instead: the refusal
   * is kept with the size of the reply refused, which must then exceed that limit.
   */
  readonly rpc?: "equal" | "measure";
}

/** What a context-only arm read: its live context, the `get_messages` reply beside it when asked
 *  for, that reply's UTF-8 size, sent or refused, and the stored bytes its open covered. */
interface ContextArm {
  live: ContextDigest;
  rpc?: RpcContextReply;
  replyBytes?: number;
  coveredBytes?: number;
}

/**
 * Each arm is a fresh actual host. No extension explicitly completes history in either arm.
 * Once both are captured, the original transcript and then the original private state are put
 * back whether the comparison passes or throws, the second even when the first fails, so no later
 * case starts from this case's candidate. A context-only case compares the two arms' live
 * message arrays by their digests (`liveContextDigest`): the message counts and byte counts first,
 * so that a change of text alone fails on the digest itself (`CONTEXT_DIGEST_DIFFERS`).
 */
export async function compareFullFallback(
  proof: Proof,
  label: Fallback | "before-half",
  candidate: string,
  options: FullFallbackOptions = {}
) {
  const name = options.name ?? label;
  const original = await textOf(proof);
  const resetPrivate = await privateSnapshot(proof, `${name}-private`);
  try {
    const requests: unknown[] = [];
    const effects: unknown[] = [];
    const measurements: unknown[] = [];
    const contextOnly = label === "no-compaction" || label === "before-half";
    if (options.rpc !== undefined && !contextOnly) {
      throw new Error(`${label} reads no context to compare`);
    }
    const transport = options.rpc === undefined ? undefined : await rpcV2Transport();
    const contexts: ContextArm[] = [];
    const full = options.full ?? withoutResume(candidate);
    // A failed equality's message cuts its values short, so the digests read so far are kept, as
    // read, before a digest assertion below fails (`compare` keeps both records the same way).
    const keepContexts = () =>
      writeFile(
        path.join(proof.output, `${name}-contexts.json`),
        JSON.stringify({ input: digest(candidate), full: digest(full), contexts }, null, 2)
      );
    for (const [arm, input] of [candidate, full].entries()) {
      await restore(proof, input);
      await resetPrivate();
      const from = proof.pane.requests.length;
      const wireFrom = proof.services.wire.length;
      const effectsFrom = proof.services.effects.length;
      const guard = arm === 0 && (label === "bad-state" || label === "unreadable-state");
      const measured = await life(
        proof,
        async (rpc) => {
          if (contextOnly) {
            // A complete 50 MiB uncompacted conversation need not fit the provider's context
            // window, nor one v1 RPC frame. c-resume-reads requires the same open, not an
            // over-budget provider call or reply: the driver digests the live array inside the host.
            const reply =
              transport === undefined
                ? undefined
                : await rpcContextDigest(proof, rpc, transport, options.rpc === "measure");
            const live = await liveContextDigest(proof, rpc);
            contexts.push({ live, ...(reply === undefined ? {} : { rpc: reply }) });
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
          : { partial: false, idStart: 0x73000000, protocolV2: transport }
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
        expect(startup!.loads).toEqual({ partial: 1, full: 0, history: 1, recovery: 0 });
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
      const read = contexts[arm];
      if (contextOnly) {
        if (read === undefined) throw new Error("a context-only arm read no live context");
        read.coveredBytes = coverage.coveredBeforeAdmission;
        const reply = read.rpc;
        if (reply?.refusal !== undefined) {
          // The host refuses a reply past its reassembly limit without naming its size: the reply
          // it would have written is the live array inside `get_messages`' own envelope.
          const envelope = JSON.stringify({
            id: reply.refusal.id,
            type: "response",
            command: "get_messages",
            success: true,
            data: { messages: [] },
          });
          read.replyBytes = Buffer.byteLength(envelope) - "[]".length + read.live.bytes;
          expect(
            read.replyBytes,
            "a refused get_messages reply must exceed the host's reassembly limit"
          ).toBeGreaterThan(reply.maxReassembledBytes);
        } else if (reply !== undefined) {
          read.replyBytes = reply.replyBytes;
          if (reply.digest.sha256 !== read.live.sha256) await keepContexts();
          expect(read.live, "the live context digest must be the get_messages reply's").toEqual(
            reply.digest
          );
        }
      } else {
        requests.push(provider);
      }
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
    if (contextOnly) {
      const [first, second] = contexts;
      if (first === undefined || second === undefined) throw new Error("an arm read no context");
      if (first.live.sha256 !== second.live.sha256) await keepContexts();
      expect(second.live.messages, "the complete-history opens hold different messages").toBe(
        first.live.messages
      );
      expect(second.live.bytes, "the complete-history opens hold different bytes").toBe(
        first.live.bytes
      );
      expect(second.live.sha256, CONTEXT_DIGEST_DIFFERS).toBe(first.live.sha256);
    }
    if (!contextOnly) expect(requests[0]).toEqual(requests[1]);
    expect(effects[0]).toEqual(effects[1]);
    await writeFile(
      path.join(proof.output, `${name}.json`),
      JSON.stringify(
        {
          input: digest(candidate),
          full: digest(full),
          contextOnly,
          contexts,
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
