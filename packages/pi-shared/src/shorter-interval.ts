export function shorterInterval(
  env: Readonly<Record<string, string | undefined>>,
  variable: string,
  defaultMs: number,
  warn: (text: string) => void
): number {
  const raw = env[variable];
  if (raw === undefined || raw === "") return defaultMs;
  const named = /^[1-9]\d*$/.test(raw) ? Number(raw) : Number.NaN;
  if (named <= defaultMs) return named;
  warn(
    `${variable}=${raw} is no whole number of milliseconds from 1 to ${defaultMs} written in digits, so the wait stays ${defaultMs} ms`
  );
  return defaultMs;
}
