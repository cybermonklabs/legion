export interface EndedChild {
  readonly exitCode: number | null;
  readonly signalCode: NodeJS.Signals | number | string | null;
}

export function endedAs(child: EndedChild): string | undefined {
  if (child.signalCode !== null) return `signal ${child.signalCode}`;
  return child.exitCode === null ? undefined : String(child.exitCode);
}
