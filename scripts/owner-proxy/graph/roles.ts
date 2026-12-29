import { stringsField } from "../../../skills/owner-proxy/scripts/lib/json.ts";
import type { Role } from "./entry.ts";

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

export function rolesOf(front: Record<string, unknown>, person: string): Role[] {
  return [
    ...(ownsIt(front, person) ? (["owner"] as const) : []),
    ...(waitsOnIt(front, person) ? (["waiting_on"] as const) : []),
  ];
}
