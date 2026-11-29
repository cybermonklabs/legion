import { z } from "zod";

export const CitationActor = z.object({
  kind: z.string(),
  id: z.string(),
  act: z.record(z.string(), z.unknown()).nullish(),
});
type CitationActor = z.infer<typeof CitationActor>;

export const PrinciplesVersion = z.object({
  number: z.number().int().positive(),
  createdAt: z.iso.datetime({ offset: true }),
  text: z.string(),
  recordDates: z.record(z.string(), z.iso.datetime({ offset: true })).default({}),
  recordActors: z.record(z.string(), CitationActor.nullable()).optional(),
});
export const PrinciplesHistory = z.array(PrinciplesVersion);
export type PrinciplesHistory = z.infer<typeof PrinciplesHistory>;
export interface PrincipleEntry {
  text: string;
  newestAt: string;
  directive: boolean;
  sources: { link: string; at: string; actor?: CitationActor | null }[];
}
export interface PrincipleContext {
  year?: number;
  createdAt?: string;
  recordDates?: Readonly<Record<string, string>>;
  recordActors?: Readonly<Record<string, CitationActor | null>>;
  datingRule?: boolean;
}
const references = (text: string) =>
  [...text.matchAll(/dispatch:\/\/[^\s)\]>]+/g)].map((match) =>
    match[0].split("#")[0].replace(/[.,;:]+$/, "")
  );

export function principleEntries(
  text: string,
  before: string,
  context: PrincipleContext = {}
): PrincipleEntry[] {
  const cutoff = Date.parse(before);
  if (!Number.isFinite(cutoff)) throw new Error("The case has no readable answer time");
  const year = context.year ?? new Date(before).getUTCFullYear();
  const units: { text: string; list: boolean }[] = [];
  let bullet = "";
  const flush = () => {
    if (bullet) units.push({ text: bullet, list: true });
    bullet = "";
  };
  for (const line of text.split(/\r?\n/)) {
    if (/^(?:Open anchored threads:|Document token:)/.test(line)) break;
    if (/^\s*#/.test(line)) {
      flush();
      continue;
    }
    if (/^\s*:::/.test(line)) continue;
    if (/^\s*(?:[-*+]|\d+\.)\s/.test(line)) {
      flush();
      bullet = line.trim();
    } else if (bullet && /^\s{2,}\S/.test(line)) bullet += ` ${line.trim()}`;
    else {
      flush();
      if (line.trim()) units.push({ text: line.trim(), list: false });
    }
  }
  flush();
  return units.flatMap((unit) => {
    const dates = [
      ...unit.text.matchAll(
        /\b\d{4}-\d{2}-\d{2}(?:T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2}))?/g
      ),
    ].map((match) => Date.parse(match[0]) + (match[0].length === 10 ? 86_400_000 - 1 : 0));
    for (const match of unit.text.matchAll(/(?<![\d-])(\d{2})-(\d{2})(?![\dT-])/g)) {
      const month = Number(match[1]),
        day = Number(match[2]);
      if (month >= 1 && month <= 12 && day >= 1 && day <= 31)
        dates.push(Date.UTC(year, month - 1, day + 1) - 1);
    }
    const refs = references(unit.text);
    if (context.recordDates && refs.some((link) => !context.recordDates?.[link])) return [];
    const sources = refs.flatMap((link) => {
      const at = context.recordDates?.[link];
      const actor = context.recordActors?.[link];
      return at ? [{ link, at, ...(actor === undefined ? {} : { actor }) }] : [];
    });
    dates.push(...sources.map((source) => Date.parse(source.at)));
    if (context.createdAt) dates.push(Date.parse(context.createdAt));
    const newest = dates.length ? Math.max(...dates) : Number.NaN;
    if (!Number.isFinite(newest) || (context.datingRule !== false && newest >= cutoff)) return [];
    const introduction =
      /^(?:How\b|This (?:document|list|guide)\b|As of\b|None of\b|Architects read\b)/i.test(
        unit.text
      );
    const directive =
      !introduction &&
      (unit.list ||
        /\b(?:should|must|never|instead|only when|no longer|needs? to|requires?)\b|^(?:Use|Keep|Do not|Don't|Stop|Approve|Remove|Replace)\b/i.test(
          unit.text
        ));
    return [{ text: unit.text, newestAt: new Date(newest).toISOString(), directive, sources }];
  });
}

/** A dated introduction or a later editorial revision is not a later owner decision. */
export function laterOwnerDecision(
  entries: readonly PrincipleEntry[],
  before: string,
  cutText: string
) {
  for (const entry of entries) {
    if (!entry.directive || cutText.includes(entry.text)) continue;
    const source = entry.sources.find(
      (source) =>
        Date.parse(source.at) >= Date.parse(before) &&
        (source.actor === undefined || source.actor?.kind === "user") &&
        source.actor?.act == null
    );
    if (source)
      return { text: entry.text, laterAt: new Date(source.at).toISOString(), source: source.link };
  }
  return null;
}

export function principlesAt(history: PrinciplesHistory, before: string, datingRule = true) {
  const candidates = history.filter(
    (version) => !datingRule || Date.parse(version.createdAt) < Date.parse(before)
  );
  const version = candidates.sort((a, b) => Date.parse(b.createdAt) - Date.parse(a.createdAt))[0];
  const entries = version
    ? principleEntries(version.text, before, {
        createdAt: version.createdAt,
        year: new Date(version.createdAt).getUTCFullYear(),
        recordDates: version.recordDates,
        recordActors: version.recordActors,
        datingRule,
      })
    : [];
  return { version: version?.number ?? null, createdAt: version?.createdAt ?? null, entries };
}
