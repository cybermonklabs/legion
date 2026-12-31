import { captureCommand, dispatchCreateKey } from "./commands.ts";
import { proxySession } from "./failure-report.ts";
import { asObject } from "./json.ts";
import {
  attributeCommittedLearningCreate,
  learningDispatchGet,
  type LearningDispatchCreate,
  learningWriter,
  postLearningCreate,
  savedLearningCommit,
} from "./learning-dispatch-create.ts";
import {
  artifactLocation,
  type ArtifactResponse,
  readLearningDocument,
} from "./learning-document.ts";
import type { FileReviewJournal } from "./learning-file-review.ts";
import { readDocumentText } from "./record-doc.ts";

function normalizeSnapshotMarkdown(markdown: string) {
  return markdown.replace(/\r\n?/g, "\n").trimEnd();
}

export async function ensureSnapshot(
  scope: string,
  name: string,
  content: string,
  stop: () => Promise<void>,
  journal: FileReviewJournal
) {
  const slug = name.replace(/\.md$/, "-md");
  const ref = `dispatch://${scope}/artifact/${slug}`;
  const { collection, path: route, issue } = artifactLocation(ref);
  const write: LearningDispatchCreate = {
    key: dispatchCreateKey("learning-snapshot", scope, name),
    ref,
    operation: "learning_snapshot",
  };
  const records = await journal.read();
  const checkpoint = records.filter(
    (row) =>
      row.type === "learning_snapshot_intent" &&
      row.snapshot_key === write.key &&
      row.snapshot_ref === ref
  );
  const session = proxySession();
  const summary = `Snapshot contents ${write.key}`;
  async function remember(phase: "create" | "populate") {
    if (checkpoint.some((row) => row.session === session && row.state === phase)) return;
    checkpoint.push(
      await journal.append({
        type: "learning_snapshot_intent",
        state: phase,
        session,
        snapshot_key: write.key,
        snapshot_ref: ref,
      })
    );
  }
  function owns(value: unknown, phase: "create" | "populate") {
    return checkpoint.some((row) => row.state === phase && learningWriter(value, row.session));
  }
  const previous = savedLearningCommit(records, write);
  const append = (fields: Record<string, unknown>) => journal.append(fields);
  async function readSnapshot(result: ArtifactResponse, expectedId?: string) {
    const document = readLearningDocument(result, ref, issue);
    const artifact = asObject(result.body);
    const [first, ...later] = document.versions;
    if (
      !/^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i.test(document.id) ||
      (expectedId !== undefined && document.id !== expectedId) ||
      artifact?.name !== name ||
      artifact.slug !== slug ||
      artifact.issue_key !== (issue ?? null) ||
      (!issue && artifact.project !== scope) ||
      first.number !== 1 ||
      first.summary !== write.key ||
      !owns(artifact.created_by, "create") ||
      !Array.isArray(first.authors) ||
      first.authors.length !== 1 ||
      !owns(first.authors[0], "create") ||
      asObject(first.authors[0])?.id !== asObject(artifact.created_by)?.id
    ) {
      throw new Error(`Dispatch did not return an attributable review snapshot ${ref}`);
    }
    const text = await readDocumentText(learningDispatchGet, document.id, ref);
    if (later.length === 0 && !normalizeSnapshotMarkdown(text.markdown)) {
      return { id: document.id, token: text.token };
    }
    if (
      !later.some(
        ({ number, summary: message, authors }) =>
          number > 1 &&
          message === summary &&
          Array.isArray(authors) &&
          authors.some((author) => owns(author, "populate"))
      ) ||
      normalizeSnapshotMarkdown(text.markdown) !== normalizeSnapshotMarkdown(content)
    ) {
      throw new Error(`The review snapshot ${ref} did not read back`);
    }
    return { id: document.id };
  }
  let snapshot: { id: string; token?: string } | undefined;
  if (previous) {
    snapshot = await attributeCommittedLearningCreate(
      write,
      previous,
      async () => readSnapshot(await learningDispatchGet(route)),
      append
    );
  } else if (checkpoint.length) {
    const result = await learningDispatchGet(route);
    if (result.status !== 404) snapshot = await readSnapshot(result);
  }
  if (!snapshot) {
    await stop();
    await remember("create");
    await stop();
    const outcome = await postLearningCreate(collection, write, { name, summary: write.key });
    if (outcome.status === "uncertain") {
      snapshot = await readSnapshot(await learningDispatchGet(route));
    } else {
      snapshot = await attributeCommittedLearningCreate(
        write,
        undefined,
        async () => {
          const receipt = outcome.status === "receipt" ? asObject(outcome.receipt) : undefined;
          const id = asObject(receipt?.artifact)?.id;
          const version = asObject(receipt?.version);
          if (
            outcome.status === "receipt" &&
            (typeof id !== "string" || version?.number !== 1 || version.summary !== write.key)
          )
            return;
          return readSnapshot(
            await learningDispatchGet(route),
            typeof id === "string" ? id : undefined
          );
        },
        append
      );
    }
  }
  if (snapshot.token !== undefined) {
    await stop();
    await remember("populate");
    await stop();
    await captureCommand(
      [
        "dispatch",
        "doc-edit",
        "--ref",
        ref,
        "--precondition-json",
        JSON.stringify({ document: snapshot.token }),
        "--ops-json-file",
        "-",
        "--summary",
        summary,
      ],
      {
        stdin: JSON.stringify([{ op: "insert", after: "end", markdown: content }]),
        timeoutMs: 30_000,
      }
    );
    const populated = await readSnapshot(await learningDispatchGet(route), snapshot.id);
    if (populated.token !== undefined)
      throw new Error(`The review snapshot ${ref} did not read back`);
  }
  return { ref, id: snapshot.id };
}
