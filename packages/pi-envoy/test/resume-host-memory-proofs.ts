import { z } from "zod";

/** The host's reducer of the memory transcript (`memoryTranscriptReducer` in Oh My Pi). */
const MEMORY_TRANSCRIPT = "core.memory-transcript";
/** A proof is a sum of line terms modulo this: 52 bits, so each sum is exact in a double. */
const PROOF_MODULUS = 2 ** 52;
const PROOF_MASK = BigInt(PROOF_MODULUS - 1);

const ByteOffset = z.number().int().nonnegative();
const MemoryRecord = z.object({
  cutEntryId: z.string(),
  reducers: z.object({ states: z.object({ [MEMORY_TRANSCRIPT]: z.string() }) }),
});
const MemoryState = z.object({
  items: z.record(
    z.string(),
    z.object({
      line: z.object({ start: ByteOffset }).optional(),
      proof: ByteOffset.optional(),
    })
  ),
  proofEnd: ByteOffset,
});

/** What the line at `start` adds to a proof, from its bytes and not through the host's helpers. */
function lineTerm(start: number, line: Uint8Array): number {
  const content = Bun.hash.wyhash(line.subarray(0, -1)) & PROOF_MASK;
  return Number(Bun.hash.wyhash(`${content}:${line.length}`, BigInt(start)) & PROOF_MASK);
}

/** The sum of the line terms before each line of `stored` up to the line at `end`, and that line's entry. */
function sumsTo(stored: string, end: number) {
  const bytes = Buffer.from(stored);
  const before = new Map<number, number>();
  let total = 0;
  for (let start = 0; start < bytes.length; ) {
    const newline = bytes.indexOf(0x0a, start);
    if (newline < 0) break;
    const line = bytes.subarray(start, newline + 1);
    if (start === end) return { before, total, cut: JSON.parse(line.toString()) };
    before.set(start, total);
    total = (total + lineTerm(start, line)) % PROOF_MODULUS;
    start = newline + 1;
  }
  throw new Error(`no stored line starts at byte ${end}, where the memory proofs end`);
}

/**
 * `record` as text for a comparison of two arms, with each memory proof checked against `stored`,
 * the file of the arm that built it, and replaced by the word `checked`.
 *
 * A proof sums the stored lines from its item's line to the record's cut. The arms' files differ in
 * those lines: the complete-history arm's input has blanks where the other has each older
 * compaction's record (`withoutResume`). So two right proofs differ. An item that only one arm
 * proves, and every other difference between the records, stays in the text.
 */
export function recordWithCheckedProofs(stored: string, record: unknown): string {
  const { cutEntryId, reducers } = MemoryRecord.parse(record);
  const decoded = JSON.parse(
    Bun.zstdDecompressSync(Buffer.from(reducers.states[MEMORY_TRANSCRIPT], "base64")).toString()
  );
  const { items, proofEnd } = MemoryState.parse(decoded);
  const { before, total, cut } = sumsTo(stored, proofEnd);
  if (cut.id !== cutEntryId) {
    throw new Error(
      `the memory proofs end at entry ${cut.id}, not at the record's cut ${cutEntryId}`
    );
  }
  let proved = 0;
  for (const [id, { line, proof }] of Object.entries(items)) {
    if (proof === undefined) continue;
    const sum = line === undefined ? undefined : before.get(line.start);
    const expected = sum === undefined ? undefined : (total - sum + PROOF_MODULUS) % PROOF_MODULUS;
    if (proof !== expected) {
      throw new Error(
        `the memory proof of item ${id} is ${proof}, and its arm's stored lines give ${expected}`
      );
    }
    decoded.items[id].proof = "checked";
    proved++;
  }
  if (proved === 0) throw new Error("the record proves no memory item, so nothing was checked");
  const copy = structuredClone(record) as z.infer<typeof MemoryRecord>;
  copy.reducers.states[MEMORY_TRANSCRIPT] = decoded;
  return JSON.stringify(copy);
}
