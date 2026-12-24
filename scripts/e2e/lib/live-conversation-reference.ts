import type { Wire } from "./live-conversation-browser";
import type { Failure } from "./live-conversation-check";
import { blocks, fields, text } from "./live-conversation-runtime";

export type DrawnRow = {
  index: number;
  place: number;
  style: string;
  source: string | null;
  native: boolean;
  drawnWords: string;
  frameId?: string;
  words: { drawn: string; frame?: string; own?: boolean };
};

export type Observed = {
  count: number;
  source: boolean;
  misses?: string[];
  wireKeys: string[];
  transport: boolean;
  rows: DrawnRow[];
};

const compactionHeadings: readonly string[] = [
  "Claude Code compaction:",
  "Oh My Pi compaction summary:",
];

function compactionRow({ source }: Pick<DrawnRow, "source">): boolean {
  return source !== null && compactionHeadings.includes(source);
}

export function referenceProblems(
  observed: Observed,
  recorded: Observed,
  { restyled, modelWords, placed }: { restyled: boolean; modelWords: boolean; placed: boolean }
): Failure[] {
  const failures: Failure[] = [];
  const fail = (text: string) => failures.push({ text });
  if (recorded.count === 0) {
    if (observed.count > 0) {
      fail(`${observed.count} matching rendered rows, where main's web draws none`);
    }
    if (observed.transport && !recorded.transport) {
      fail("a frame of this row crossed the transport, where main's stack carried none");
    }
    return failures;
  }
  if (!observed.transport) failures.push({ text: "no matching frame", class: "unseen" });
  if (observed.count !== recorded.count) {
    fail(`${observed.count} matching rendered rows, where main's web draws ${recorded.count}`);
  }
  if (observed.wireKeys.length > Math.max(1, recorded.wireKeys.length)) {
    fail("duplicate wire identities");
  }
  if (observed.count === 0) return failures;
  if (restyled ? !observed.source : recorded.source && !observed.source) {
    fail("wrong frame shape, source or rendered content");
  } else if (!restyled && !recorded.source && !observed.source) {
    const extra = (observed.misses ?? []).filter((miss) => !recorded.misses?.includes(miss));
    if (extra.length > 0) {
      fail(
        `the case's own check fails on ${extra.join(", ")}, which main's row passes (main's fails on ${(recorded.misses ?? []).join(", ")})`
      );
    }
  }
  for (const [at, mine] of observed.rows.entries()) {
    const main = recorded.rows[at];
    if (main === undefined) break;
    const which = recorded.count > 1 ? `row ${at + 1} of ${recorded.count}: ` : "";
    if (placed && mine.place !== main.place) {
      fail(`${which}drawn at ${mine.place}, where main's web draws it at ${main.place}`);
    }
    if (mine.frameId !== undefined && main.frameId !== undefined && mine.frameId !== main.frameId) {
      fail(`${which}drawn from ${mine.frameId}, where main's web draws it from ${main.frameId}`);
    }
    if (restyled) continue;
    if (mine.style !== main.style) {
      fail(`${which}drawn as ${mine.style}, where main's web draws ${main.style}`);
    }
    if (mine.source !== main.source) {
      fail(
        `${which}drawn under ${mine.source ?? "no source heading"}, where main's web draws it under ${main.source ?? "none"}`
      );
    }
    if (!compactionRow(main) && otherWords(mine.words, main.words, modelWords)) {
      fail(`${which}drawn in other words than main's web draws`);
    }
  }
  return failures;
}

function otherWords(
  mine: DrawnRow["words"],
  main: DrawnRow["words"],
  modelWords: boolean
): boolean {
  if (mine.frame === undefined || main.frame === undefined) return false;
  return mine.frame === main.frame
    ? mine.drawn !== main.drawn
    : !modelWords && mine.own !== main.own;
}

export type UnjudgedWords = {
  when: string;
  row: number;
  of: number;
  main: { frame?: string; words: string };
  head: { frame?: string; words: string };
};

export function unjudgedWords(
  when: string,
  observed: Observed,
  recorded: Observed,
  { restyled, modelWords }: { restyled: boolean; modelWords: boolean }
): UnjudgedWords[] {
  if (restyled) return [];
  return observed.rows.flatMap((mine, at) => {
    const main = recorded.rows[at];
    if (main === undefined) return [];
    if (!compactionRow(main) && !wordsUncompared(mine.words, main.words, modelWords)) return [];
    return [
      {
        when,
        row: at + 1,
        of: recorded.count,
        main: { frame: main.frameId, words: main.drawnWords },
        head: { frame: mine.frameId, words: mine.drawnWords },
      },
    ];
  });
}

function wordsUncompared(
  mine: DrawnRow["words"],
  main: DrawnRow["words"],
  modelWords: boolean
): boolean {
  if (mine.frame === undefined || main.frame === undefined) return true;
  return mine.frame !== main.frame && (modelWords || (main.own === false && mine.own === false));
}

export function reloadChanges(
  before: Observed,
  after: Observed,
  recorded: ReferenceCase
): string[] {
  const { beforeReload: mainBefore, afterReload: mainAfter } = recorded;
  const failures: string[] = [];
  if (mainBefore.count === mainAfter.count && before.count !== after.count) {
    failures.push(
      `reload changed its rows from ${before.count} to ${after.count}, where main's web kept ${mainBefore.count}`
    );
  }
  const kept: [string, (row: DrawnRow) => unknown][] = [
    ["place", (row) => row.place],
    ["style", (row) => row.style],
    ["source heading", (row) => row.source],
    ["drawn words", (row) => row.words.drawn],
  ];
  for (const [at, mainLive] of mainBefore.rows.entries()) {
    const [mainReloaded, mine, mineReloaded] = [
      mainAfter.rows[at],
      before.rows[at],
      after.rows[at],
    ];
    if (mainReloaded === undefined || mine === undefined || mineReloaded === undefined) continue;
    const which = mainAfter.count > 1 ? `row ${at + 1} of ${mainAfter.count}: ` : "";
    for (const [what, of] of kept) {
      if (of(mainLive) === of(mainReloaded) && of(mine) !== of(mineReloaded)) {
        failures.push(
          `${which}reload changed its ${what}, which main's web kept across its reload`
        );
      }
    }
  }
  return failures;
}

export type ReferenceCase = {
  beforeReload: Observed;
  afterReload: Observed;
  displayRecords?: number;
};

export const PAGE_ROWS = "rows of the page";

const pageWords = 60;

export type PageRow = {
  id: string;
  style: string;
  source: string | null;
  drawnWords: string;
  model: boolean;
  restyled?: boolean;
  words: DrawnRow["words"];
};

export type PageRecord = { rows: PageRow[]; sends: PageRow[] };

export type RecordedPage = { beforeReload: PageRecord; afterReload?: PageRecord };

export function pageProblems(observed: PageRecord, recorded: PageRecord): string[] {
  return [
    ...pagePairProblems("row", observed.rows, recorded.rows, true),
    ...pagePairProblems("Send row", observed.sends, recorded.sends, false),
  ];
}

function pagePairProblems(
  what: string,
  mine: readonly PageRow[],
  main: readonly PageRow[],
  styled: boolean
): string[] {
  const named = ({ id, drawnWords }: PageRow) =>
    `${id} ${JSON.stringify(drawnWords.slice(0, pageWords))}`;
  const drawnAs = ({ style, source }: PageRow) =>
    source === null ? style : `${style} under ${source}`;
  const failures: string[] = [];
  for (let at = 0; at < Math.max(mine.length, main.length); at++) {
    const head = mine[at];
    const theirs = main[at];
    const which = `${what} ${at + 1} of the page`;
    if (theirs === undefined) {
      if (head !== undefined) {
        failures.push(`${which}, ${named(head)}, is drawn where main's web draws none`);
      }
      continue;
    }
    if (head === undefined) {
      failures.push(`${which} is not drawn, where main's web draws ${named(theirs)}`);
      continue;
    }
    const restyled = head.restyled === true;
    const unframedSend =
      !styled && (head.words.frame === undefined || theirs.words.frame === undefined);
    const worded = unframedSend
      ? head.words.drawn !== theirs.words.drawn
      : otherWords(head.words, theirs.words, head.model || theirs.model);
    const otherwise = [
      ...(styled && !restyled && (head.style !== theirs.style || head.source !== theirs.source)
        ? [`as ${drawnAs(head)}, where main's web draws ${drawnAs(theirs)}`]
        : []),
      ...(!restyled && worded ? ["in other words than main's web draws"] : []),
      ...(!unframedSend && head.id !== theirs.id ? ["from another frame than main's"] : []),
    ];
    if (otherwise.length > 0) {
      failures.push(
        `${which}, ${named(head)}, is drawn ${otherwise.join(" and ")}, beside main's ${named(theirs)}`
      );
    }
  }
  return failures;
}

export function pageUnjudgedWords(
  when: string,
  observed: PageRecord,
  recorded: PageRecord
): UnjudgedWords[] {
  return observed.rows.flatMap((head, at): UnjudgedWords[] => {
    const theirs = recorded.rows[at];
    if (theirs === undefined || head.restyled === true) return [];
    if (!wordsUncompared(head.words, theirs.words, head.model || theirs.model)) return [];
    const side = ({ id, words, drawnWords }: PageRow) => ({
      ...(words.frame !== undefined && { frame: id }),
      words: drawnWords,
    });
    return [{ when, row: at + 1, of: recorded.rows.length, main: side(theirs), head: side(head) }];
  });
}

export function displayRecordsWanted(
  baseline: boolean,
  record: ReferenceCase | string | undefined
): number {
  if (typeof record === "object" && record.displayRecords !== undefined) {
    return record.displayRecords;
  }
  return baseline ? 0 : 3;
}

export function mainCompactions(
  ids: readonly (string | undefined)[],
  recorded: readonly (ReferenceCase | string | undefined)[]
): Set<string> {
  return new Set(
    ids.flatMap((id, index) => {
      const record = recorded[index];
      if (id === undefined || typeof record !== "object") return [];
      const compaction = [record.beforeReload, record.afterReload].some(({ rows }) =>
        rows.some((drawn) => drawn.native && compactionRow(drawn))
      );
      return compaction ? [id] : [];
    })
  );
}

export function frameCompactions(
  ids: readonly (string | undefined)[],
  wires: readonly Wire[]
): Set<string> {
  const own = new Set(ids.filter((id) => id !== undefined));
  return new Set(
    wires.flatMap(({ frame }) => {
      if (frame.kind !== "message") return [];
      const message = fields(frame.message);
      const id = text(message.id);
      const first = blocks(message.parts)[0];
      const heading = first?.type === "text" ? text(first.text) : "";
      return own.has(id) && compactionHeadings.includes(heading) ? [id] : [];
    })
  );
}
