export interface EndedChild {
  readonly exitCode: number | null;
  readonly signalCode: NodeJS.Signals | number | string | null;
}

// How a child ended, for a message: its exit status, or "signal" and the signal, or undefined
// while it runs. Bun 1.4.4 names a real-time signal by its number, which alone reads as a status.
export function endedAs(child: EndedChild): string | undefined {
  if (child.signalCode !== null) return `signal ${child.signalCode}`;
  return child.exitCode === null ? undefined : String(child.exitCode);
}
