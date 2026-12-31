import { type CommandResult, captureCommand } from "./commands.ts";
import { asObject, field, stringField } from "./json.ts";
import { readSampleJournal, type SampleWakePorts, sampleIdentityKey } from "./sample-draw.ts";
import type { SampleJournalStore } from "./sample-journal-file.ts";

const UUID = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;
const TIMEOUT_MS = 30_000;

export interface SampleDispatchRuntime {
  captureKeyedDispatchCreate(
    path: string,
    key: string,
    body: Record<string, unknown>,
    options: { env: Record<string, string | undefined>; timeoutMs: number; keyedOutcome: true }
  ): Promise<CommandResult>;
  isolatedReportOrigin(env: Readonly<Record<string, string | undefined>>): string | undefined;
  captureRead?: typeof captureCommand;
  env?: Record<string, string | undefined>;
}

export async function sampleDispatch(
  session: string,
  journal: SampleJournalStore,
  beforeOpen: (key: string) => Promise<void>,
  runtime: SampleDispatchRuntime
) {
  const {
    captureKeyedDispatchCreate,
    isolatedReportOrigin,
    captureRead = captureCommand,
  } = runtime;
  const env = { ...(runtime.env ?? process.env) };
  const origin = isolatedReportOrigin(env);
  if (!origin) throw new Error("Sampling requires attested Dispatch");
  env.DISPATCH_URL = origin;
  async function get(path: string, login?: string): Promise<unknown> {
    if (isolatedReportOrigin(env) !== origin)
      throw new Error("Sample Dispatch attestation changed");
    const result = await captureRead(
      ["dispatch", "api", "--path", path, ...(login ? ["--expect-owner", login] : [])],
      { env, timeoutMs: TIMEOUT_MS }
    );
    if (result.timedOut || result.code !== 0) throw new Error("Sample Dispatch read failed");
    return JSON.parse(result.stdout);
  }
  const identity = await get("/auth/whoami");
  const actor = await get("/api/v1/whoami");
  const login = stringField(identity, "login");
  if (
    field(identity, "kind") !== "user" ||
    !login.trim() ||
    field(actor, "kind") !== "agent" ||
    field(actor, "session") !== session ||
    field(actor, "sign_in_required") === true
  ) {
    throw new Error("Could not verify the signed-in Dispatch login and sample writer session");
  }
  const authScope = JSON.stringify([origin, login]);
  const dispatch: SampleWakePorts["dispatch"] = {
    async open({ issue, question, options, multiple, asked_of }, key) {
      if (!/^[A-Z][A-Z0-9]*-\d+$/.test(issue)) throw new Error("Invalid sample issue");
      const previous = await journal.nativeOutcome(key, authScope);
      if (previous) return previous;
      const current = await get("/auth/whoami");
      if (field(current, "kind") !== "user" || field(current, "login") !== login)
        throw new Error("The sample writer's Dispatch login changed before creation");
      await beforeOpen(key);
      if (isolatedReportOrigin(env) !== origin)
        throw new Error("Sample Dispatch attestation changed");
      const result = await captureKeyedDispatchCreate(
        `/api/v1/issues/${issue}/asks`,
        key,
        { question, asked_of, options, multiple },
        { env, timeoutMs: TIMEOUT_MS, keyedOutcome: true }
      );
      if (result.dispatchPostOmitted)
        return { status: "refused", reason: "The shared Dispatch post budget omitted the request" };
      if (result.timedOut || result.code !== 0 || result.dispatchRefusal)
        throw new Error("Sample ask creation outcome is unavailable");
      const outcome: unknown = JSON.parse(result.stdout);
      const status = field(outcome, "status");
      if (status === "committed_no_receipt") {
        const landed = { status: "landed" } as const;
        await journal.saveOutcome(key, authScope, issue, landed);
        return landed;
      }
      if (status === "created" || status === "replayed") {
        const id = stringField(field(outcome, "receipt"), "id");
        if (UUID.test(id)) {
          const opened = { status: "opened", id } as const;
          await journal.saveOutcome(key, authScope, issue, opened);
          return opened;
        }
      }
      throw new Error("Sample ask creation has no admitted UUID receipt");
    },
    async read(id) {
      if (!UUID.test(id)) throw new Error("Invalid sample ask receipt UUID");
      const state = readSampleJournal(await journal.read());
      const draw = state.opened.find(({ sample }) => sample.ask.endsWith(`/${id}`));
      if (draw) {
        const key = JSON.stringify([draw.wakeId, sampleIdentityKey(draw.sample.item)]);
        if (state.openings.get(key)?.[0]?.authScope !== authScope)
          throw new Error("Sample ask read needs the original Dispatch auth scope");
      }
      const raw = await get(`/api/v2/asks/${id}?include=thread`, login);
      const ask = asObject(field(raw, "ask"));
      return ask ? { ...ask, thread: ask.thread ?? field(raw, "thread") } : raw;
    },
  };
  return { authScope, dispatch };
}
