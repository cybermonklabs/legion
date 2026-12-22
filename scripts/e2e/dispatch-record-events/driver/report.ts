// What a phase prints: one `ok` or `FAIL` line per check, and indented notes between them. The
// count of failed checks sets the run's exit status (acc.ts).

let failed = 0;

export function check(name: string, ok: boolean, detail: unknown): boolean {
  const text = typeof detail === "string" ? detail : (JSON.stringify(detail) ?? String(detail));
  const limit = ok ? 300 : 2000;
  console.log(
    `${ok ? "ok  " : "FAIL"} ${name}: ${text.length > limit ? `${text.slice(0, limit)}…` : text}`
  );
  if (!ok) failed++;
  return ok;
}

export const note = (line: string) => console.log(`     ${line}`);

/** The number of checks that failed so far. */
export const failures = () => failed;
