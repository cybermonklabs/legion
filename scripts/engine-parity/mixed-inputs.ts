// mixed-inputs.ts - the head's stored bytes of each text, for the mixed-build reading: where the
// head reads a text and writes its tree as other bytes than the text, and reads those bytes back
// itself, main reading those bytes is what a main server serves after the head stored them (a
// rollback, or both builds serving one database). Their answers come from main's own dump run on
// this file; compare.ts counts the refusals by main's words (main-refusals.ts).
//
//   bun mixed-inputs.ts <inputs.jsonl> <candidate.jsonl> <out.jsonl>
import { jsonlWriter, records } from "./jsonl.ts";

interface Input {
  id: string;
  source: string;
  md?: string;
}
interface Candidate {
  id: string;
  write?: { markdown?: string; read_back?: { tree?: unknown } };
}

/** Writes each text's head-stored bytes where they differ from the text and the head reads them
 *  back; the two files must follow each other line for line. Answers how many it wrote. */
export function writeMixedInputs(
  inputsPath: string,
  candidatePath: string,
  outPath: string
): number {
  const candidates = records<Candidate>(candidatePath);
  const out = jsonlWriter(outPath);
  let written = 0;
  for (const input of records<Input>(inputsPath)) {
    const candidate = candidates.next().value as Candidate | undefined;
    if (candidate?.id !== input.id)
      throw Error("mixed-inputs: the dump does not follow the inputs");
    const stored = candidate.write?.markdown;
    if (input.md === undefined || stored === undefined || stored === input.md) continue;
    if (candidate.write?.read_back?.tree === undefined) continue;
    out.write({ id: input.id, source: input.source, md: stored });
    written++;
  }
  out.close();
  return written;
}

if (import.meta.main) {
  const [inputs, candidate, out] = process.argv.slice(2);
  if (!inputs || !candidate || !out) {
    console.error("usage: bun mixed-inputs.ts <inputs.jsonl> <candidate.jsonl> <out.jsonl>");
    process.exit(2);
  }
  console.error(
    `mixed-inputs: ${writeMixedInputs(inputs, candidate, out)} texts the head stores otherwise`
  );
}
