import { createHash } from "node:crypto";
import { writeFileSync } from "node:fs";
import type { DocumentJSON } from "@legion/proof-editor/document-json";

export type Writer = "go" | "headless" | "live";

export type Rendering = { markdown: string } | { error: string };

export type Class = "span-content" | "other";

export type Unit = {
  entry: string;
  block: number | "whole";
  doc: DocumentJSON;
  neutral?: number;
  ownMarkOff: number[];
};

export type Verdict =
  | { verdict: "equal" | "refused at both" }
  | { verdict: "differs"; class: Class };

function reportedWriting(rendering: Rendering) {
  const text = "error" in rendering ? rendering.error : rendering.markdown;
  const bytes = Buffer.from(text);
  return {
    ...("error" in rendering ? { refused: text } : { markdown: text }),
    utf8_length: bytes.length,
    sha256: createHash("sha256").update(bytes).digest("hex"),
  };
}

export function writeReport(
  reportPath: string,
  run: {
    checkouts: { base: string; head: string };
    fixtures: string[];
    units: Unit[];
    writers: Writer[];
    renderings: Record<Writer, { base: Rendering[]; head: Rendering[] }>;
    verdicts: Record<Writer, Verdict[]>;
  }
) {
  const { checkouts, fixtures, units, writers, renderings, verdicts } = run;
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
        const { entry, block, neutral } = units[index];
        const verdict = verdicts[writer][index];
        return {
          fixture: entry,
          writer,
          block,
          ...writings(index),
          ...verdict,
          ...(verdict.verdict === "differs" && neutral !== undefined
            ? { neutralized: writings(neutral) }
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
