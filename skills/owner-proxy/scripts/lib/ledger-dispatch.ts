import { mkdir, open } from "node:fs/promises";
import { homedir } from "node:os";
import { join } from "node:path";
import { captureDispatchLedgerCommand, type DispatchGet } from "./commands.ts";
import { datedDays } from "./entry-format.ts";
import { acquireExclusiveFlock } from "./file-flock.ts";
import { field, stringField } from "./json.ts";
import type { InsertResult, LedgerBackend, LedgerInsert, LedgerSnapshot } from "./ledger.ts";
import {
  createProjectDay,
  type DayCreateResult,
  dayHeading,
  dayOfDocument,
  dispatchLedgerGet,
  ledgerCommandTimeoutMs,
  readCanonicalProjectDay,
} from "./ledger-day-create.ts";
import {
  type CommandText,
  type RecordDocument,
  readDocumentText,
  readRecordDocument,
  recordName,
  recordSectionPlacement,
  recordSlug,
} from "./record-doc.ts";
import { checkWakeDeadline } from "./wake-deadline.ts";

type Scope = "issue" | "project";

interface Edit {
  scope: Scope;
  key: string;
  slug: string;
  token: string;
  after: string;
  markdown: string;
}
type Placement = Pick<Edit, "after" | "markdown">;
type BatchEdit = Omit<Edit, keyof Placement> & { inserts: readonly Placement[] };

export interface DispatchLedgerDeps {
  get: DispatchGet;
  create(project: string, name: string, content: string): Promise<DayCreateResult>;
  insert(edit: Edit): Promise<CommandText>;
  insertBatch?(edit: BatchEdit): Promise<CommandText>;
}

async function sendEdit(edit: BatchEdit): Promise<CommandText> {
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
      timeoutMs: ledgerCommandTimeoutMs,
      stdin: JSON.stringify(edit.inserts.map((placement) => ({ op: "insert", ...placement }))),
    }
  );
  return { ok: result.code === 0, text: (result.stderr || result.stdout).trim() };
}

const dispatch: DispatchLedgerDeps = {
  get: dispatchLedgerGet,
  create: createProjectDay,
  insert(edit) {
    const { after, markdown, ...target } = edit;
    return sendEdit({ ...target, inserts: [{ after, markdown }] });
  },
  insertBatch: sendEdit,
};

function resultOf(answer: CommandText): InsertResult {
  if (answer.ok) return { status: "sent" };
  if (/^PRECONDITION_FAILED:/m.test(answer.text)) return { status: "stale" };
  if (/^(CAP_EXCEEDED|FORBIDDEN|UNAUTHORIZED|INVALID_OP):/m.test(answer.text))
    return { status: "rejected", reason: answer.text };
  return { status: "ambiguous", reason: answer.text };
}

function batchPlacements(
  doc: RecordDocument,
  inserts: readonly LedgerInsert[],
  dated: boolean
): Placement[] {
  const days = new Map<string, Map<string, string[]>>();
  for (const { day, section, rendered } of inserts) {
    const sections = days.get(day) ?? new Map<string, string[]>();
    const rows = sections.get(section) ?? [];
    rows.push(rendered.trimEnd());
    sections.set(section, rows);
    days.set(day, sections);
  }
  const existingDays = new Set(datedDays(doc.markdown));
  const placements = new Map<string, { entries: string[]; sections: string[] }>();
  const newDays: string[] = [];
  for (const [day, sections] of days) {
    if (dated && !existingDays.has(day)) {
      const contents = [...sections].map(
        ([section, rows]) => `## ${section}\n\n${rows.join("\n\n")}`
      );
      newDays.push(`# ${day}\n\n${contents.join("\n\n")}`);
      continue;
    }
    for (const [section, rows] of sections) {
      const rendered = rows.join("\n\n");
      const { after, markdown } = recordSectionPlacement(
        doc,
        section,
        rendered,
        dated ? day : undefined
      );
      const grouped = placements.get(after) ?? { entries: [], sections: [] };
      (markdown === rendered ? grouped.entries : grouped.sections).push(markdown);
      placements.set(after, grouped);
    }
  }
  if (newDays.length) {
    const end = placements.get("end") ?? { entries: [], sections: [] };
    end.sections.push(...newDays);
    placements.set("end", end);
  }
  return [...placements].map(([after, { entries, sections }]) => ({
    after,
    markdown: [...entries, ...sections].join("\n\n"),
  }));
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
    if (scope === "project") {
      return slug
        ? readRecordDocument(deps.get, key, slug, ref)
        : readCanonicalProjectDay(deps.get, key, day, ref);
    }
    const response = await deps.get(`/api/v1/issues/${key}/artifacts/${slug}`);
    const id = stringField(response.body, "id");
    if (response.status !== 200 || !id || field(response.body, "kind") !== "doc") {
      throw new Error(`${ref} cannot be read as a document (status ${response.status})`);
    }
    return readDocumentText(deps.get, id, ref);
  }

  async function createDay(day: string): Promise<InsertResult> {
    const created = await deps.create(key, recordName(day), dayHeading(day));
    if ("status" in created) {
      return created.status === "confirmed"
        ? { status: "stale" }
        : { status: "ambiguous", reason: created.detail };
    }
    return (await readExisting(day))
      ? { status: "stale" }
      : { status: "ambiguous", reason: created.text || "New day did not read back" };
  }

  const sendBatch = deps.insertBatch;
  const insertBatch: LedgerBackend["insertBatch"] =
    sendBatch &&
    (async (snapshot, inserts) => {
      const day = inserts[0]?.day;
      if (!day) return { status: "sent" };
      if (!dated && inserts.some((entry) => entry.day !== day))
        return {
          status: "rejected",
          reason: "An atomic project ledger batch must use one daily document",
        };
      if (!snapshot.token && !dated) return createDay(day);
      return resultOf(
        await sendBatch({
          scope,
          key,
          slug: slug ?? recordSlug(day),
          token: snapshot.token,
          inserts: batchPlacements(snapshot as RecordDocument, inserts, dated),
        })
      );
    });
  return {
    dated,
    reuseWriteSnapshot: true,
    insertBatch,
    ...(!dated && {
      async serializeControl<T>(action: () => Promise<T>, waitForRelease: boolean): Promise<T> {
        checkWakeDeadline();
        const state = process.env.XDG_STATE_HOME || join(homedir(), ".local", "state");
        const directory = join(state, "owner-proxy", "ledger-locks");
        await mkdir(directory, { recursive: true, mode: 0o700 });
        const lock = await open(join(directory, `${key}.lock`), "a", 0o600);
        try {
          if (!(await acquireExclusiveFlock(lock.fd, waitForRelease ? Infinity : 30_000)))
            throw new Error("The Dispatch ledger control lock stayed busy");
          return await action();
        } finally {
          await lock.close();
        }
      },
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
          field(artifact, "kind") === "doc" && dayOfDocument(stringField(artifact, "name"));
        return day ? [day] : [];
      });
    },
    async read(day) {
      const doc = await readExisting(day);
      if (doc) return doc;
      if (dated) throw new Error(`Ledger document ${ref} is absent`);
      return { markdown: "", token: "" };
    },
    async insert(snapshot: LedgerSnapshot, day, section, rendered) {
      if (!snapshot.token && !dated) return createDay(day);
      const doc = snapshot as RecordDocument;
      const answer = await deps.insert({
        scope,
        key,
        slug: slug ?? recordSlug(day),
        token: doc.token,
        ...recordSectionPlacement(doc, section, rendered, dated ? day : undefined),
      });
      return resultOf(answer);
    },
  };
}
