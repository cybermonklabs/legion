// writers-report.ts - the report compare-writers.ts writes with --report <file>, and the types of
// the run it reports on, which compare-writers.ts takes from here.
//
// With --report <file>, compare-writers.ts also writes to that file one JSON document of every
// writing it compared: `base` and `head`, the paths of the two checkouts, and `fixtures`, an array
// of fixture paths (one with --fixtures, both default paths otherwise); then `entries`, for each
// entry, for each writer in compare-writers.ts's order (go, headless, live), its whole document and
// then each of its blocks. An entry holds the entry's name (`fixture`), the `writer`, the unit
// (`block`: the block's index, or "whole"), each side's writing (`base`, `head`: the Markdown written,
// `markdown`, or the writer's refusal, `refused`, with that text's length in UTF-8 bytes,
// `utf8_length`, and its SHA-256 in hex, `sha256`) and the `verdict`: `equal`, `refused at both`
// (the same refusal at base and head), or `differs` with its `class`. An entry that differs also
// holds the writings of each copy its class rests on: where it holds a span mark, its neutralized
// copy's at base and head (`neutralized`); where it holds a shape, its copy's without its shapes
// at base and head (`without_shapes`); and where it holds a mark whose edge whitespace Milkdown
// moves, the head's of each copy without one such mark, with the whitespace moved from its start
// and its end (`moved_spaces`). The report holds what the printed lines leave out: the units
// written alike at both, and each whole document whose difference passes; the printed count of
// refusals at both counts blocks alone. The printed lines, the counts and the exit status are the
// same with --report as without it.
import { createHash } from "node:crypto";
import { writeFileSync } from "node:fs";

/** A writer compare-writers.ts compares: pmdoc.Render (`go`), the Proof editor's headless engine
 *  (`headless`) or its live editor (`live`). */
export type Writer = "go" | "headless" | "live";

/** One writer's writing of one document: the Markdown it wrote, or its refusal, the error it gave
 *  for the document. */
export type Rendering = { markdown: string } | { error: string };

/** What the report reads of a document compare-writers.ts compares: an entry's whole document,
 *  or one of its blocks in a document of its own (`block`, its index), and, by their indexes in
 *  the list of documents written, the document itself (`doc`), its neutralized copy where it holds
 *  a span mark (`neutral`), its copy without its shapes where it holds one (`shapeless`), and its
 *  copies each without one mark whose edge whitespace Milkdown moves (`movedSpaces`). */
export type ReportedUnit = {
  entry: string;
  block: number | "whole";
  doc: number;
  neutral?: number;
  shapeless?: number;
  movedSpaces: { leading: string; trailing: string; copy: number }[];
};

/** What one writer's writings of one unit at base and head came to: the same Markdown, the same
 *  refusal, or a difference and its class. The report holds it as it stands. */
export type Verdict =
  | { verdict: "equal" | "refused at both" }
  | { verdict: "differs"; class: string };

/** One side's writing as the report holds it: the Markdown written or the writer's refusal, with
 *  that text's length in UTF-8 bytes and its SHA-256 in hex. */
function reportedWriting(rendering: Rendering) {
  const text = "error" in rendering ? rendering.error : rendering.markdown;
  const bytes = Buffer.from(text);
  return {
    ...("error" in rendering ? { refused: text } : { markdown: text }),
    utf8_length: bytes.length,
    sha256: createHash("sha256").update(bytes).digest("hex"),
  };
}

/** Writes the report to `reportPath`: each writer's writings of each unit of `units` at base and
 *  head (`renderings`, by the index of the document written) and its verdict on them (`verdicts`,
 *  by the unit's index). */
export function writeReport(
  reportPath: string,
  run: {
    checkouts: { base: string; head: string };
    fixtures: string[];
    units: ReportedUnit[];
    writers: Writer[];
    renderings: Record<Writer, { base: Rendering[]; head: Rendering[] }>;
    verdicts: Record<Writer, Verdict[]>;
  }
) {
  const { checkouts, fixtures, units, writers, renderings, verdicts } = run;
  // Each entry's units, which stand together in `units`, its whole document first.
  const entryUnits: number[][] = [];
  for (const [index, unit] of units.entries()) {
    if (unit.block === "whole") entryUnits.push([]);
    entryUnits[entryUnits.length - 1].push(index);
  }
  const entries = entryUnits.flatMap((indexes) =>
    writers.flatMap((writer) => {
      const { base, head } = renderings[writer];
      const writings = (index: number) => ({
        base: reportedWriting(base[index]),
        head: reportedWriting(head[index]),
      });
      return indexes.map((index) => {
        const { entry, block, doc, neutral, shapeless, movedSpaces } = units[index];
        const verdict = verdicts[writer][index];
        const differs = verdict.verdict === "differs";
        return {
          fixture: entry,
          writer,
          block,
          ...writings(doc),
          ...verdict,
          ...(differs && neutral !== undefined ? { neutralized: writings(neutral) } : {}),
          ...(differs && shapeless !== undefined ? { without_shapes: writings(shapeless) } : {}),
          ...(differs && movedSpaces.length > 0
            ? {
                moved_spaces: movedSpaces.map(({ leading, trailing, copy }) => ({
                  leading,
                  trailing,
                  head: reportedWriting(head[copy]),
                })),
              }
            : {}),
        };
      });
    })
  );
  const report = {
    base: checkouts.base,
    head: checkouts.head,
    fixtures,
    entries,
  };
  writeFileSync(reportPath, `${JSON.stringify(report, null, 2)}\n`);
  console.error(`report: ${entries.length} writings in ${reportPath}`);
}
