// The written grammar and numeric domain match pmdoc's parseMinutesAttributeValue.
// Keep this separate from display durations, which may contain fractions or days.
const writtenMinutes = /^(?:([0-9]+)h)?(?:([0-9]+)m)?$/;

export function validateMinutesAttribute(typeName: string, name: string, value: unknown): number {
  if (typeof value !== "number" || !Number.isSafeInteger(value) || value < 0) {
    throw new Error(
      `typed block ${JSON.stringify(typeName)} attribute ${JSON.stringify(name)} must be a non-negative safe whole number of minutes`
    );
  }
  return value === 0 ? 0 : value;
}

export function parseMinutesAttribute(typeName: string, name: string, raw: string): number {
  const parts = writtenMinutes.exec(raw);
  if (raw === "" || parts === null) {
    throw new Error(
      `typed block ${JSON.stringify(typeName)} attribute ${JSON.stringify(name)} must use whole hours and minutes (45m, 2h or 1h30m)`
    );
  }
  return validateMinutesAttribute(
    typeName,
    name,
    Number(parts[1] ?? 0) * 60 + Number(parts[2] ?? 0)
  );
}

export function minutesAttributeText(typeName: string, name: string, value: unknown): string {
  return `${validateMinutesAttribute(typeName, name, value)}m`;
}
