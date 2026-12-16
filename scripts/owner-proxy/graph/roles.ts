import type { Role } from "./entry.ts";
import { stringsField } from "./json.ts";

/** `person` in any case, or a `[[…]]` link whose last path part is the person's slug. */
export function namesPerson(value: string, person: string): boolean {
  if (value.trim().toLowerCase() === person.toLowerCase()) return true;
  const link = /^\[\[([^\]|#]+)(?:[|#][^\]]*)?\]\]$/.exec(value.trim());
  const slug = person.toLowerCase().replace(/ /g, "-");
  return link !== null && (link[1] as string).split("/").at(-1) === slug;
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
