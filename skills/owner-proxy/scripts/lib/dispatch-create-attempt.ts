import { asObject, stringField } from "./json.ts";
import { readReportRows, runReportPath, withRunReport } from "./run-report-file.ts";

const replayWindowMs = 23 * 60 * 60_000;

type CreateBody = { body: string } | { name: string; content: string };

export function proxySession(): string {
  const id =
    process.env.OMP_SESSION_ID ||
    process.env.ENVOY_SESSION_ID ||
    process.env.CLAUDE_CODE_SESSION_ID;
  if (!id) throw new Error("The owner proxy requires an agent session ID");
  return id;
}

function replayable(firstPostAt: number | undefined): boolean {
  if (firstPostAt === undefined) return true;
  const age = Date.now() - firstPostAt;
  return age >= 0 && age < replayWindowMs;
}

export async function dispatchCreateAttempt(path: string, key: string, proposed: CreateBody) {
  const origin = process.env.DISPATCH_URL ?? "";
  const journal = `${runReportPath()}.dispatch-creates.jsonl`;
  const identity = { origin, path, key };
  const matches = (row: Record<string, unknown> | null) =>
    row?.origin === origin && row.path === path && row.key === key;
  async function read() {
    return withRunReport(
      true,
      async (file) => {
        const rows = (await readReportRows(file)).filter(matches);
        const saved = rows.find((row) => row?.type === "dispatch_create_attempt");
        const started = rows.find((row) => row?.type === "dispatch_create_started");
        const firstPostAt = started?.at;
        if (started && (typeof firstPostAt !== "number" || !Number.isSafeInteger(firstPostAt))) {
          throw new Error("Invalid Dispatch create start time");
        }
        const session = saved ? stringField(saved, "session") : proxySession();
        const body: Record<string, unknown> | null = saved ? asObject(saved.body) : proposed;
        if (
          !session ||
          !body ||
          ("body" in proposed
            ? typeof body.body !== "string"
            : typeof body.name !== "string" || typeof body.content !== "string")
        ) {
          throw new Error("Invalid saved Dispatch create request");
        }
        if (!saved) {
          await file.writeFile(
            `${JSON.stringify({ type: "dispatch_create_attempt", ...identity, session, body })}\n`
          );
          await file.sync();
        }
        return {
          session,
          body,
          firstPostAt: typeof firstPostAt === "number" ? firstPostAt : undefined,
        };
      },
      journal
    );
  }
  const saved = await read();
  return {
    key,
    body: saved.body,
    actor: { kind: "session" as const, id: saved.session },
    replayable: replayable(saved.firstPostAt),
    async hasPost() {
      return (await read()).firstPostAt !== undefined;
    },
    async beforeSpawn() {
      await withRunReport(
        true,
        async (file) => {
          const started = (await readReportRows(file)).find(
            (row) => row?.type === "dispatch_create_started" && matches(row)
          );
          if (started) {
            if (typeof started.at !== "number" || !replayable(started.at)) {
              throw new Error("The Dispatch create replay window has expired");
            }
          } else {
            await file.writeFile(
              `${JSON.stringify({ type: "dispatch_create_started", ...identity, at: Date.now() })}\n`
            );
            await file.sync();
          }
        },
        journal
      );
    },
  };
}
