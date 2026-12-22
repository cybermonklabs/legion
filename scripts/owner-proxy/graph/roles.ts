import type { Role } from "./entry.ts";
import { stringsField } from "./json.ts";

/**
 * Whether `value`, as a record names someone, is `person`, the way ctx's `open --owner` and
 * `--waiting-on` match (ctx-memory `src/open.rs`, `person_matches`): the whole name in any case,
 * or a `[[…]]` link in it whose target, or the last path part of the target, is the person's name
 * or slug in any case. ctx also follows a link to the record it names; without the tree, the
 * target's own text stands for that record's stem.
 */
export function namesPerson(value: string, person: string): boolean {
  const name = person.trim().toLowerCase();
  if (name === "") return false;
  if (value.trim().toLowerCase() === name) return true;
  const slug = name.replace(/\s+/g, "-");
  for (const link of value.matchAll(/\[\[([^\]|#]+)(?:[|#][^\]]*)?\]\]/g)) {
    const target = (link[1] as string).trim().toLowerCase();
    const stem = target.split("/").at(-1)?.replace(/\.md$/, "") ?? "";
    if ([target, stem].some((t) => t === name || t === slug)) return true;
  }
  return false;
}

/** The names a frontmatter key holds: one text, or a list of texts. */
export function namesOf(front: Record<string, unknown>, key: string): string[] {
  const value = front[key];
  return typeof value === "string" ? [value] : stringsField(front, key);
}

export function ownsIt(front: Record<string, unknown>, person: string): boolean {
  return namesOf(front, "owner").some((name) => namesPerson(name, person));
}

export function waitsOnIt(front: Record<string, unknown>, person: string): boolean {
  return namesOf(front, "waiting_on").some((name) => namesPerson(name, person));
}

/** The roles in which a record's frontmatter names the person: its owner, and who it waits on. */
export function rolesOf(front: Record<string, unknown>, person: string): Role[] {
  return [
    ...(ownsIt(front, person) ? (["owner"] as const) : []),
    ...(waitsOnIt(front, person) ? (["waiting_on"] as const) : []),
  ];
}
