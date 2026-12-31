import { mkdir } from "node:fs/promises";
import { homedir } from "node:os";
import { join } from "node:path";
import {
  captureCommand,
  captureDispatchLedgerCommand,
  captureDispatchLedgerCreate,
  type DispatchGet,
  dispatchApiAnswer,
  dispatchCreateKey,
} from "./commands.ts";
import { dispatchCreateAttempt } from "./dispatch-create-attempt.ts";
import { datedDays } from "./entry-format.ts";
import { field, stringField } from "./json.ts";
import type { LedgerBackend, LedgerSnapshot } from "./ledger.ts";
import {
  type CommandText,
  type RecordDocument,
  readDocumentText,
  readRecordDocument,
  recordName,
  recordSectionPlacement,
  recordSlug,
} from "./record-doc.ts";

type Scope = "issue" | "project";
interface Edit {
  scope: Scope;
  key: string;
  slug: string;
  token: string;
  after: string;
  markdown: string;
}
export interface DispatchLedgerDeps {
  get: DispatchGet;
  create(project: string, name: string, content: string): Promise<CommandText>;
  insert(edit: Edit): Promise<CommandText>;
}

const timeoutMs = 30_000;
const dispatch: DispatchLedgerDeps = {
  async get(path) {
    const result = await captureCommand(["dispatch", "api", "--path", path], { timeoutMs });
    return dispatchApiAnswer(result.code, result.stdout, result.stderr);
  },
  async create(project, name, content) {
    const day = /^owner-proxy-record-(\d{4}-\d\d-\d\d)\.md$/.exec(name)?.[1];
    if (!/^[A-Z][A-Z0-9]*$/.test(project) || !day || content !== `# Owner proxy record ${day}\n`) {
      throw new Error("Unknown Dispatch ledger document create");
    }
    const attempt = await dispatchCreateAttempt(
      `/api/v1/projects/${project}/artifacts`,
      dispatchCreateKey("ledger-day", project, day),
      { name, content }
    );
    if (!attempt.replayable) {
      return { ok: false, text: "The Dispatch ledger create replay window has expired" };
    }
    const result = await captureDispatchLedgerCreate(
      project,
      stringField(attempt.body, "name"),
      stringField(attempt.body, "content"),
      attempt.key,
      attempt.actor,
      { timeoutMs, beforeSpawn: attempt.beforeSpawn }
    );
    return { ok: result.code === 0, text: (result.stderr || result.stdout).trim() };
  },
  async insert(edit) {
    const result = await captureDispatchLedgerCommand(
      [
        "dispatch",
        "doc-edit",
        `--${edit.scope}`,
        edit.key,
        "--artifact",
        edit.slug,
        "--precondition-json",
        JSON.stringify({ document: edit.token }),
        "--ops-json-file",
        "-",
      ],
      {
        timeoutMs,
        stdin: JSON.stringify([{ op: "insert", after: edit.after, markdown: edit.markdown }]),
      }
    );
    return { ok: result.code === 0, text: (result.stderr || result.stdout).trim() };
  },
};

async function withProjectControlLock<T>(
  project: string,
  action: () => Promise<T>,
  waitForRelease: boolean
): Promise<T> {
  const state = process.env.XDG_STATE_HOME || join(homedir(), ".local", "state");
  const dir = join(state, "owner-proxy", "ledger-locks");
  await mkdir(dir, { recursive: true, mode: 0o700 });
  const child = Bun.spawn(
    [
      "flock",
      "--exclusive",
      ...(waitForRelease ? [] : ["--wait", "30", "--conflict-exit-code", "75"]),
      "--no-fork",
      join(dir, `${project}.lock`),
      "sh",
      "-c",
      "printf 'locked\\n' && exec cat >/dev/null",
    ],
    { stdin: "pipe", stdout: "pipe", stderr: "pipe" }
  );
  const ready = child.stdout.getReader();
  const error = new Response(child.stderr).text();
  try {
    if ((await ready.read()).done) {
      if ((await child.exited) === 75)
        throw new Error("The Dispatch ledger control lock stayed busy");
      throw new Error((await error).trim() || "Could not lock the Dispatch ledger");
    }
    return await action();
  } finally {
    child.stdin.end();
    ready.releaseLock();
    await child.exited;
  }
}

export function dispatchBackend(ref: string, deps: DispatchLedgerDeps = dispatch): LedgerBackend {
  const match =
    /^dispatch:\/\/([A-Z][A-Z0-9]*(?:-\d+)?)(?:\/(?:artifact\/([A-Za-z0-9_.-]+)|(spec)))?$/.exec(
      ref
    );
  if (!match) throw new Error(`Invalid Dispatch ledger reference: ${ref}`);
  const key = match[1] as string;
  const slug = match[2] ?? match[3];
  const scope: Scope = key.includes("-") ? "issue" : "project";
  if (scope === "issue" && !slug) throw new Error("A Dispatch issue ledger must name a document");
  const dated = slug !== undefined;

  async function readExisting(day: string): Promise<RecordDocument | null> {
    if (scope === "project") return readRecordDocument(deps.get, key, slug ?? recordSlug(day), ref);
    const response = await deps.get(`/api/v1/issues/${key}/artifacts/${slug}`);
    const id = stringField(response.body, "id");
    if (response.status !== 200 || !id || field(response.body, "kind") !== "doc") {
      throw new Error(`${ref} cannot be read as a document (status ${response.status})`);
    }
    return readDocumentText(deps.get, id, ref);
  }
  return {
    dated,
    ...(!dated && {
      serializeControl: <T>(action: () => Promise<T>, waitForRelease: boolean) =>
        withProjectControlLock(key, action, waitForRelease),
    }),
    async days() {
      if (dated) {
        const doc = await readExisting("");
        if (!doc) throw new Error(`Ledger document ${ref} is absent`);
        return datedDays(doc.markdown);
      }
      const response = await deps.get(`/api/v1/projects/${key}/artifacts?unlinked=true`);
      if (response.status !== 200 || !Array.isArray(response.body))
        throw new Error(`Could not list ledger documents of ${ref}`);
      return response.body.flatMap((artifact) => {
        const day =
          field(artifact, "kind") === "doc" &&
          /^owner-proxy-record-(\d{4}-\d\d-\d\d)\.md$/.exec(stringField(artifact, "name"));
        return day ? [day[1] as string] : [];
      });
    },
    async read(day) {
      const doc = await readExisting(day);
      if (doc) return doc;
      if (dated) throw new Error(`Ledger document ${ref} is absent`);
      return { markdown: "", token: "" };
    },
    async insert(snapshot: LedgerSnapshot, day, section, rendered) {
      if (!snapshot.token && !dated) {
        const created = await deps.create(key, recordName(day), `# Owner proxy record ${day}\n`);
        return (await readExisting(day))
          ? { status: "stale" }
          : { status: "ambiguous", reason: created.text || "New day did not read back" };
      }
      const doc = snapshot as RecordDocument;
      const answer = await deps.insert({
        scope,
        key,
        slug: slug ?? recordSlug(day),
        token: doc.token,
        ...recordSectionPlacement(doc, section, rendered, dated ? day : undefined),
      });
      if (answer.ok) return { status: "sent" };
      if (/^PRECONDITION_FAILED:/m.test(answer.text)) return { status: "stale" };
      if (/^(CAP_EXCEEDED|FORBIDDEN|UNAUTHORIZED|INVALID_OP):/m.test(answer.text)) {
        return { status: "rejected", reason: answer.text };
      }
      return { status: "ambiguous", reason: answer.text };
    },
  };
}
