import { z } from "zod";

export const PrinciplesVersion = z.object({
  number: z.number().int().positive(),
  createdAt: z.iso.datetime({ offset: true }),
  text: z.string(),
  recordDates: z.record(z.string(), z.iso.datetime({ offset: true })).default({}),
});
export const PrinciplesHistory = z.array(PrinciplesVersion);
export type PrinciplesHistory = z.infer<typeof PrinciplesHistory>;
export interface PrincipleEntry {
  text: string;
  newestAt: string;
}
export interface PrincipleContext {
  year?: number;
  createdAt?: string;
  recordDates?: Readonly<Record<string, string>>;
  datingRule?: boolean;
}

export function principleEntries(
  text: string,
  before: string,
  context: PrincipleContext = {}
): PrincipleEntry[] {
  const cutoff = Date.parse(before);
  if (!Number.isFinite(cutoff)) throw new Error("The case has no readable answer time");
  const year = context.year ?? new Date(before).getUTCFullYear();
  const units: string[] = [];
  let bullet = "";
  for (const line of text.split(/\r?\n/)) {
    if (/^(?:Open anchored threads:|Document token:)/.test(line)) break;
    if (/^\s*#|^\s*:::/.test(line)) continue;
    if (/^\s*(?:[-*+]|\d+\.)\s/.test(line)) {
      if (bullet) units.push(bullet);
      bullet = line.trim();
    } else if (bullet && /^\s{2,}\S/.test(line)) bullet += ` ${line.trim()}`;
    else {
      if (bullet) {
        units.push(bullet);
        bullet = "";
      }
      if (line.trim()) units.push(line.trim());
    }
  }
  if (bullet) units.push(bullet);
  return units.flatMap((unit) => {
    const dates = [
      ...unit.matchAll(
        /\b\d{4}-\d{2}-\d{2}(?:T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2}))?/g
      ),
    ].map((match) => Date.parse(match[0]) + (match[0].length === 10 ? 86_400_000 - 1 : 0));
    for (const match of unit.matchAll(/(?<![\d-])(\d{2})-(\d{2})(?![\dT-])/g)) {
      const month = Number(match[1]),
        day = Number(match[2]);
      if (month >= 1 && month <= 12 && day >= 1 && day <= 31)
        dates.push(Date.UTC(year, month - 1, day + 1) - 1);
    }
    for (const match of unit.matchAll(/dispatch:\/\/[^\s)\]>]+/g)) {
      const date = context.recordDates?.[match[0].split("#")[0].replace(/[.,;:]+$/, "")];
      if (context.recordDates && !date) return [];
      if (date) dates.push(Date.parse(date));
    }
    if (context.createdAt) dates.push(Date.parse(context.createdAt));
    const newest = dates.length ? Math.max(...dates) : Number.NaN;
    if (!Number.isFinite(newest) || (context.datingRule !== false && newest >= cutoff)) return [];
    return [{ text: unit, newestAt: new Date(newest).toISOString() }];
  });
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
        datingRule,
      })
    : [];
  return { version: version?.number ?? null, createdAt: version?.createdAt ?? null, entries };
}
