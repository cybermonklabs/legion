import { MINUTES_ATTRIBUTE_MAX } from "@legion/contracts/dispatch-api-limits";

function refusal(typeName: string, name: string): Error {
  return new Error(
    `typed block ${JSON.stringify(typeName)} attribute ${JSON.stringify(name)} must be a whole number of minutes from 1 to ${MINUTES_ATTRIBUTE_MAX}`
  );
}

export function minutesValue(typeName: string, name: string, value: unknown): number {
  const held = heldMinutesValue(typeName, name, value);
  if (held < 1 || held > MINUTES_ATTRIBUTE_MAX) throw refusal(typeName, name);
  return held;
}

function heldMinutesValue(typeName: string, name: string, value: unknown): number {
  if (typeof value !== "number" || !Number.isSafeInteger(value) || value < 0) {
    throw refusal(typeName, name);
  }
  return value === 0 ? 0 : value;
}

export function minutesText(typeName: string, name: string, value: unknown): string {
  return String(heldMinutesValue(typeName, name, value));
}

export function parseMinutesAttribute(typeName: string, name: string, raw: string): number {
  const match = /^([0-9]+)m?$/.exec(raw);
  return heldMinutesValue(typeName, name, match === null ? Number.NaN : Number(match[1]));
}

export function parseWrittenMinutesAttribute(typeName: string, name: string, raw: string): number {
  return minutesValue(typeName, name, /^[0-9]+$/.test(raw) ? Number(raw) : Number.NaN);
}
