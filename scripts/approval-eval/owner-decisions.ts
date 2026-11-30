import type { CaseRow } from "./build-corpus";
import { pool } from "./corpus-io";
import { DispatchRefusedError } from "./dispatch-read";
import type { HistoricalEvent } from "./owner-evidence";
import { issueOwnerWords, type OwnerWords } from "./owner-history";
import { nearestOwnerDecisions } from "./retrieval";

export async function ownerDecisionHistory(
  corpus: readonly CaseRow[],
  row: CaseRow,
  person: string,
  readIssue: (issue: string) => Promise<HistoricalEvent[]>,
  maxBytes: number
) {
  const first = nearestOwnerDecisions(corpus, row);
  const events = new Map<string, HistoricalEvent[]>();
  const omitted: string[] = [];
  await pool(
    [...new Set(first.neighbours.flatMap(({ row }) => row.issueKey ?? []))],
    8,
    async (issue) => {
      try {
        events.set(issue, await readIssue(issue));
      } catch (error) {
        if (!(error instanceof DispatchRefusedError)) throw error;
        omitted.push(`dispatch://${issue}: prior owner replies unreadable (${error.message})`);
      }
    }
  );
  const context = new Map<string, OwnerWords[]>();
  for (const { row: past } of first.neighbours) {
    const related = (events.get(past.issueKey ?? "") ?? []).filter(
      (event) => event.type.startsWith("comment.") && event.payload.ask_id === past.askId
    );
    context.set(
      past.askId,
      issueOwnerWords(related, person).filter(
        (word) => Date.parse(word.at) < Date.parse(row.answeredAt)
      )
    );
  }
  const ranked = nearestOwnerDecisions(
    first.neighbours.map((entry) => entry.row),
    row,
    new Map([...context].map(([ask, words]) => [ask, words.map((word) => word.text).join("\n")]))
  );
  const neighbours: ((typeof ranked.neighbours)[number] & { replies: OwnerWords[] })[] = [];
  const words: OwnerWords[] = [];
  let bytes = 0;
  for (const neighbour of ranked.neighbours) {
    const replies = context.get(neighbour.row.askId) ?? [];
    const text = JSON.stringify(decisionRecord(neighbour.row, replies));
    const size = Buffer.byteLength(text);
    if (bytes + size > maxBytes) {
      omitted.push(
        `dispatch://${neighbour.row.issueKey}/ask/${neighbour.row.askId}: prior decision omitted by packet byte budget`
      );
      continue;
    }
    bytes += size;
    neighbours.push({ ...neighbour, replies });
    words.push(...replies);
  }
  omitted.sort();
  const summary = `Offline lexical approximation of the skill's nearest-owner-decision search over the pre-case owner-answer snapshot. Up to 50 answers per query; at most two broadenings.\n${JSON.stringify(ranked.queries)}\n${neighbours.length ? `${neighbours.length} relevant prior owner decisions retained.` : "No relevant prior owner decision found."}\n${omitted.join("\n")}`;
  return {
    nearest: {
      ...ranked,
      allowed: first.allowed,
      excluded: first.excluded,
      neighbours,
      summary,
      ownerWordSources: words.map((word) => word.source),
    },
    words,
    summary,
    omitted,
  };
}

export function decisionRecord(row: CaseRow, replies: OwnerWords[] = []) {
  return {
    source: `dispatch://${row.issueKey}/ask/${row.askId}`,
    case: row.caseId,
    at: row.answeredAt,
    question: row.question,
    options: row.options,
    selected: row.selected,
    words: row.words,
    replies,
  };
}
