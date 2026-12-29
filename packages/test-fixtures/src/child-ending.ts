export interface EndedChild {
  readonly exitCode: number | null;
  readonly signalCode: number | string | null;
}

export function endedAs(child: EndedChild): string | undefined {
  if (child.signalCode !== null) return `signal ${child.signalCode}`;
  return child.exitCode === null ? undefined : String(child.exitCode);
}

export function endedHow(child: EndedChild): string {
  return child.signalCode === null ? `exited ${endedAs(child)}` : `was killed by ${endedAs(child)}`;
}
