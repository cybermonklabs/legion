import { captureDispatchLedgerCommand, type DispatchGet } from "./commands.ts";
import { DispatchCreateRefused } from "./dispatch-create-outcome.ts";
import { datedDays } from "./entry-format.ts";
import { field, stringField } from "./json.ts";
import type { LedgerBackend, LedgerSnapshot } from "./ledger.ts";
import {
  createProjectDay,
  type DayCreateResult,
  dayCreateProblem,
  dayHeading,
  dayOfDocument,
  dispatchLedgerGet,
  hasProjectDayCreateReceipt,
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
import { WakeDeadlineExceeded } from "./wake-deadline.ts";

type Scope = "issue" | "project";

function createDetail(created: DayCreateResult): string {
  if ("text" in created) return created.text || "New day did not read back";
  return created.status === "uncertain"
    ? created.detail
    : `New day did not read back (${created.status})`;
}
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
  create(project: string, name: string, content: string): Promise<DayCreateResult>;
  insert(edit: Edit): Promise<CommandText>;
}

const dispatch: DispatchLedgerDeps = {
  get: dispatchLedgerGet,
  create: createProjectDay,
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
        timeoutMs: ledgerCommandTimeoutMs,
        stdin: JSON.stringify([{ op: "insert", after: edit.after, markdown: edit.markdown }]),
      }
    );
    return { ok: result.code === 0, text: (result.stderr || result.stdout).trim() };
  },
};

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
  return {
    dated,
    reuseWriteSnapshot: true,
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
      if (!snapshot.token && !dated) {
        const created = await deps.create(key, recordName(day), dayHeading(day));
        if ("status" in created && created.status === "refused") {
          throw new DispatchCreateRefused(created.code);
        }
        const problem =
          "status" in created &&
          (created.status === "expired" || created.status === "committed_no_receipt")
            ? dayCreateProblem(key, day, created.status === "committed_no_receipt")
            : undefined;
        const canonical = await readExisting(day).catch((error: unknown) => {
          if (!problem || error instanceof WakeDeadlineExceeded) throw error;
          return null;
        });
        if (canonical && problem && "writingSession" in created) {
          const confirmed = await hasProjectDayCreateReceipt(
            deps.get,
            canonical,
            day,
            created.writingSession
          ).catch((error: unknown) => {
            if (error instanceof WakeDeadlineExceeded) throw error;
            return false;
          });
          if (!confirmed) throw problem;
        }
        if (canonical) {
          if ("confirm" in created) await created.confirm();
          return { status: "stale" };
        }
        if (problem) throw problem;
        return { status: "ambiguous", reason: createDetail(created) };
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
