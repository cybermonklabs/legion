import type { ProxyConfig } from "./config.ts";
import {
  askIdFromPath,
  dispatchGet,
  matchingAsk,
  requireDispatchCut,
  UnreadableDispatchFact,
} from "./dispatch-ask.ts";
import {
  artifactSlugPath,
  readArtifactBySlug,
  readDispatchRows,
} from "./dispatch-item-evidence.ts";
import { readScopedEvents } from "./dispatch-scoped-events.ts";
import { asObject, stringField } from "./json.ts";
import { JudgeReadHttpAnswer, withJudgeRead } from "./judge-read-failures.ts";
import type { JudgeWork } from "./judge-work.ts";
import {
  type PublicLearnedSpecReceipt,
  type PublicLearningRead,
  type PublicLearningVersion,
  publicLearningWriteKey,
  readPublicLearnedSpecVersion,
} from "./learning-public-receipt.ts";
import { readVisibleVersionBlocks } from "./learning-version-text.ts";
import { timestampMicros } from "./timestamp.ts";

const documentRef =
  /^dispatch:\/\/([A-Z][A-Z0-9]*(?:-\d+)?)(?:\/artifact\/([a-zA-Z0-9._-]+)|\/spec)$/;
const uuid = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;
const eventPageSize = 100;

type ReadSpec = <T>(
  path: string,
  decode: (answer: unknown) => T,
  load?: () => Promise<unknown>
) => Promise<T>;
type NativeApproval = { version: number; approvedAt: string; time: bigint };

interface SpecSnapshot {
  path: string;
  version: number;
  createdAt: string;
  markdown: string;
  summary: unknown;
  blocks: unknown;
}

export interface JudgeSpecReplayPin {
  ref: string;
  artifact: string;
  nativeVersion: number;
  version: number;
  approvedAt: string;
}

function replayApproval(
  pin: JudgeSpecReplayPin | undefined,
  ref: string,
  artifact: string,
  native: NativeApproval,
  cut: bigint
): NativeApproval {
  const time = timestampMicros(pin?.approvedAt);
  if (
    !pin ||
    pin.ref !== ref ||
    pin.artifact !== artifact ||
    pin.nativeVersion !== native.version ||
    !positiveInteger(pin.version) ||
    pin.version < native.version ||
    time === undefined ||
    time > cut ||
    (pin.version === native.version ? time !== native.time : time < native.time)
  )
    throw new UnreadableDispatchFact(
      `The replay pin does not match the native approval for ${ref}`
    );
  return { version: pin.version, approvedAt: pin.approvedAt, time };
}

export interface JudgeReplayGuidance {
  guidanceAt?: string;
  replayPins?: readonly JudgeSpecReplayPin[];
}

function positiveInteger(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value > 0;
}

interface SpecDocument {
  artifact: string;
  issue: string | null;
  project: string;
  document: string;
  slug: string;
}

async function resolveSpec(
  ref: string,
  read: ReadSpec,
  readAtCutoff: PublicLearningRead,
  guidanceAt: string,
  linked: boolean
): Promise<SpecDocument | undefined> {
  const [, owner, slug] = documentRef.exec(ref) ?? [];
  if (!owner) throw new UnreadableDispatchFact(`Cannot resolve the configured Spec ${ref}`);
  const separator = owner.indexOf("-");
  const issue = separator < 0 ? null : owner;
  const project = issue ? owner.slice(0, separator) : owner;
  const root = `/api/v2/issues/${owner}`;
  const id = slug && uuid.test(slug) ? slug.toLowerCase() : undefined;
  const primary = !slug
    ? await read(root, (answer) => {
        const id = stringField(answer, "primary_artifact_id");
        if (stringField(answer, "key") !== issue || !uuid.test(id))
          throw new UnreadableDispatchFact(
            `Dispatch returned no primary Spec for ${ref} at ${root}`
          );
        return id;
      })
    : undefined;
  const target = id ?? primary;
  const path = target ? `/api/v2/artifacts/${target}` : artifactSlugPath(project, issue, slug);
  const check = (answer: unknown) => {
    const metadata = asObject(answer);
    const artifact = stringField(metadata, "id");
    if (
      !metadata ||
      !uuid.test(artifact) ||
      metadata.project !== project ||
      metadata.issue_key !== issue ||
      (target !== undefined && artifact !== target)
    )
      throw new UnreadableDispatchFact(`Dispatch returned no matching Spec for ${ref} at ${path}`);
    if (metadata.kind !== "doc") {
      if (linked && typeof metadata.kind === "string") return undefined;
      throw new UnreadableDispatchFact(`Dispatch returned no matching Spec for ${ref} at ${path}`);
    }
    return {
      artifact,
      issue,
      project,
      document: stringField(metadata, "name"),
      slug: stringField(metadata, "slug"),
    };
  };
  return read(
    path,
    check,
    target ? undefined : () => readArtifactBySlug(project, issue, slug, readAtCutoff, guidanceAt)
  );
}

type LinkedVersions = Map<number | undefined, string>;

async function* resolveGuidanceSpecs(
  refs: readonly string[],
  read: ReadSpec,
  readAtCutoff: PublicLearningRead,
  guidanceAt: string,
  fromArtifact?: string
): AsyncGenerator<{ ref: string; document: SpecDocument; versions?: LinkedVersions }> {
  if (!fromArtifact) {
    for (const ref of refs) {
      const document = await resolveSpec(ref, read, readAtCutoff, guidanceAt, false);
      if (document) yield { ref, document };
    }
    return;
  }

  const byRef = new Map<string, SpecDocument | undefined>();
  const byArtifact = new Map<
    string,
    { ref: string; document: SpecDocument; versions: LinkedVersions }
  >();
  for (const source of refs) {
    const [ref, pin] = source.split("@v");
    const version = pin === undefined ? undefined : Number(pin);
    if (version !== undefined && !positiveInteger(version))
      throw new UnreadableDispatchFact(`Cannot read the linked Spec version at ${source}`);
    if (!byRef.has(ref))
      byRef.set(ref, await resolveSpec(ref, read, readAtCutoff, guidanceAt, true));
    const document = byRef.get(ref);
    if (!document || document.artifact === fromArtifact) continue;
    let spec = byArtifact.get(document.artifact);
    if (!spec) {
      spec = { ref, document, versions: new Map() };
      byArtifact.set(document.artifact, spec);
    }
    if (!spec.versions.has(version)) spec.versions.set(version, ref);
  }
  yield* byArtifact.values();
}

function isDirectSpecOwner(actor: Record<string, unknown> | null, owner: string) {
  return (
    actor?.kind === "user" &&
    stringField(actor, "id").toLowerCase() === owner &&
    actor.act == null &&
    actor.session == null &&
    actor.agent == null &&
    (actor.proven === undefined || actor.proven === true)
  );
}

async function readNativeApproval(
  document: { artifact: string; issue: string | null },
  guidanceAt: string,
  ownerEmail: string,
  cut: bigint,
  read: PublicLearningRead
): Promise<NativeApproval | undefined> {
  const owner = ownerEmail.toLowerCase();
  let latest: NativeApproval | undefined;
  const scope = document.issue ? { issue: document.issue } : { artifact: document.artifact };
  for await (const row of readScopedEvents(read, scope, {
    at: guidanceAt,
    descending: true,
    limit: eventPageSize,
  })) {
    if (row.type !== "artifact.approved") continue;
    const approval = asObject(row.payload);
    const artifact = stringField(approval, "artifact_id");
    if (!uuid.test(artifact) || (!document.issue && artifact !== document.artifact))
      throw new UnreadableDispatchFact(
        `Dispatch returned an approval for an unknown Spec on ${document.artifact}`
      );
    if (artifact !== document.artifact) continue;
    const actor = asObject(approval?.actor);
    const invocation = asObject(row.actor);
    const version = approval?.version;
    const approvedAt = stringField(row, "created_at");
    const time = timestampMicros(approvedAt);
    if (
      !positiveInteger(version) ||
      typeof approval?.kind !== "string" ||
      typeof actor?.kind !== "string" ||
      typeof actor.id !== "string" ||
      time === undefined ||
      time > cut
    )
      throw new UnreadableDispatchFact(`Dispatch returned unreadable Spec approval on ${artifact}`);
    if (
      approval.kind !== "person" ||
      approval.carries_version != null ||
      !isDirectSpecOwner(actor, owner) ||
      (row.actor !== undefined && !isDirectSpecOwner(invocation, owner))
    )
      continue;
    if (!latest || version > latest.version || (version === latest.version && time < latest.time))
      latest = { version, approvedAt, time };
  }
  return latest;
}

function readSnapshot(
  artifact: string,
  version: number,
  time: bigint,
  read: ReadSpec
): Promise<SpecSnapshot> {
  const path = `/api/v2/artifacts/${artifact}?version=${version}&include=text,blocks`;
  return read(path, (answer) => {
    const snapshot = asObject(answer);
    const selected = asObject(snapshot?.selected_version);
    const createdAt = stringField(selected, "created_at");
    const created = timestampMicros(createdAt);
    if (
      snapshot?.id !== artifact ||
      snapshot.kind !== "doc" ||
      snapshot.version !== version ||
      selected?.number !== version ||
      typeof snapshot.markdown !== "string" ||
      created === undefined ||
      created > time
    )
      throw new UnreadableDispatchFact(`Dispatch returned no matching Spec version at ${path}`);
    return {
      path,
      version,
      createdAt,
      markdown: snapshot.markdown,
      summary: selected.summary,
      blocks: snapshot.blocks,
    };
  });
}

function readDraft(artifact: string, read: ReadSpec) {
  const path = `/api/v2/artifacts/${artifact}?include=text,blocks`;
  return read(path, (answer) => {
    const draft = asObject(answer);
    const version = draft?.version;
    const markdown = draft?.markdown;
    if (
      draft?.id !== artifact ||
      draft.kind !== "doc" ||
      !positiveInteger(version) ||
      typeof markdown !== "string"
    )
      throw new UnreadableDispatchFact(`Dispatch returned no readable draft at ${path}`);
    return { version, markdown };
  });
}

async function proofVersion(
  snapshot: SpecSnapshot,
  artifact: string,
  read: PublicLearningRead
): Promise<PublicLearningVersion> {
  const { version, createdAt, markdown, summary } = snapshot;
  const { text } = await readVisibleVersionBlocks(read, artifact, version);
  const { blocks } = text;
  const fail = () =>
    new UnreadableDispatchFact(`Unreadable paragraph blocks in Spec version ${version}`);
  if (text.markdown !== markdown || !Array.isArray(blocks)) throw fail();
  const bytes = Buffer.from(markdown);
  const paragraphs = new Map<string, string>();
  for (const value of blocks) {
    const block = asObject(value);
    if (block?.type !== "paragraph" || !block.id) continue;
    const { id, from, to } = block;
    if (
      typeof id !== "string" ||
      paragraphs.has(id) ||
      typeof from !== "number" ||
      !Number.isInteger(from) ||
      typeof to !== "number" ||
      !Number.isInteger(to) ||
      from < 0 ||
      to <= from ||
      to > bytes.length
    )
      throw fail();
    paragraphs.set(id, bytes.subarray(from, to).toString().trim());
  }
  return { version, createdAt, markdown, summary, paragraphs };
}

function learningCandidates(versions: unknown, native: number, cut: bigint, ref: string) {
  const fail = () =>
    new UnreadableDispatchFact(`Dispatch returned unreadable Spec version history for ${ref}`);
  if (!Array.isArray(versions)) throw fail();
  const all = new Set<number>();
  const candidates = [];
  for (const row of versions) {
    const value = asObject(row);
    const number = value?.number;
    const createdAt = stringField(value, "created_at");
    const time = timestampMicros(createdAt);
    if (!positiveInteger(number) || all.has(number) || time === undefined || time > cut)
      throw fail();
    all.add(number);
    if (number > native && publicLearningWriteKey(value?.summary))
      candidates.push({ number, createdAt, summary: value?.summary });
  }
  if (!all.has(native)) throw fail();
  return candidates.sort((left, right) => left.number - right.number);
}

function checkedProofAnswer(path: string, value: unknown) {
  const url = new URL(path, "http://localhost");
  const expectId = askIdFromPath(url.pathname);
  if (expectId) return matchingAsk(value, expectId, path);
  const expectVersion = /\/versions\/(\d+)$/.exec(url.pathname)?.[1];
  if (expectVersion && asObject(value)?.number !== Number(expectVersion))
    throw new UnreadableDispatchFact(`Dispatch returned no matching learning evidence at ${path}`);
  return value;
}

function datedPath(path: string, guidanceAt: string, cut: bigint) {
  const explicit = new URLSearchParams(path.split("?")[1]).getAll("as_of");
  if (explicit.length) {
    const time = timestampMicros(explicit[0]);
    if (explicit.length !== 1 || time === undefined || time > cut)
      throw new UnreadableDispatchFact(`Learning evidence exceeds the guidance cutoff at ${path}`);
    return path;
  }
  return `${path}${path.includes("?") ? "&" : "?"}as_of=${encodeURIComponent(guidanceAt)}`;
}

export async function readJudgeSpecGuidance(
  config: Pick<ProxyConfig, "path" | "owner" | "specs" | "learning_to">,
  project: string,
  options: {
    guidanceAt: string;
    work?: JudgeWork;
    finalRead?: boolean;
    read?: (path: string) => Promise<unknown>;
    proofRead?: PublicLearningRead;
    replayPins?: readonly JudgeSpecReplayPin[];
    includeBlocks?: boolean;
    linked?: { refs: readonly string[]; fromArtifact: string };
  }
) {
  const { guidanceAt, work, read = dispatchGet, proofRead = read, replayPins, linked } = options;
  const cut = timestampMicros(guidanceAt);
  if (cut === undefined) throw new Error("Spec guidance needs a valid cutoff");
  const readPrefix = options.finalRead ? "Final " : "";
  const readAtCutoff = async (path: string) => {
    const target = datedPath(path, guidanceAt, cut);
    const answer = await read(target);
    requireDispatchCut(answer, guidanceAt, target);
    return answer;
  };
  function trackRead<T>(
    name: string,
    run: () => Promise<T>,
    isReadFailure?: (error: unknown) => boolean
  ) {
    return work
      ? withJudgeRead(config, work, `${readPrefix}${name}`, run, undefined, isReadFailure)
      : run();
  }
  const readSpec: ReadSpec = (path, decode, load = () => readAtCutoff(path)) =>
    trackRead(`Spec guidance ${path}`, async () => decode(await load()));
  const documents = [];
  const drafts: {
    ref: string;
    artifact: string;
    version: number;
    markdown: string;
    approvedAt: null;
  }[] = [];
  const missing: string[] = [];
  const specArtifacts: string[] = [];
  const appendLinkedDrafts = async (
    artifact: string,
    versions: LinkedVersions | undefined,
    approved?: number
  ) => {
    if (!versions) return;
    for (const [version, ref] of versions) {
      if (version === undefined || version === approved) continue;
      const { markdown } = await readSnapshot(artifact, version, cut, readSpec);
      drafts.push({ ref, artifact, version, markdown, approvedAt: null });
    }
    const unpinned = versions.get(undefined);
    if (approved === undefined && unpinned) {
      const draft = await readDraft(artifact, readSpec);
      if (!versions.has(draft.version))
        drafts.push({ ref: unpinned, artifact, ...draft, approvedAt: null });
    }
  };

  for await (const { ref, document, versions } of resolveGuidanceSpecs(
    linked?.refs ?? config.specs[project] ?? [],
    readSpec,
    readAtCutoff,
    guidanceAt,
    linked?.fromArtifact
  )) {
    const { artifact, issue } = document;
    specArtifacts.push(artifact);
    const filter = issue ? `issue=${issue}` : `artifact=${artifact}`;
    const events = `/api/v2/events?${filter}&sort=-id&limit=${eventPageSize}`;
    const native = await trackRead(`Spec guidance ${events}`, () =>
      readNativeApproval(document, guidanceAt, config.owner.email, cut, readAtCutoff)
    );
    if (!native) {
      missing.push(ref);
      await appendLinkedDrafts(artifact, versions);
      continue;
    }
    const approval: NativeApproval = replayPins
      ? replayApproval(replayPins[documents.length], ref, artifact, native, cut)
      : native;
    let snapshot = await readSnapshot(artifact, approval.version, approval.time, readSpec);
    let approvedAt: string = approval.approvedAt;
    const learnedSources: PublicLearnedSpecReceipt[] = [];
    if (!replayPins && config.learning_to) {
      const scope = `dispatch://${config.learning_to}`;
      const history = `/api/v2/artifacts/${artifact}/versions`;
      const versions = await trackRead(`Spec guidance ${history}`, () =>
        readDispatchRows(history, "number", readAtCutoff, guidanceAt)
      );
      const candidates = learningCandidates(versions, native.version, cut, ref);
      for (const candidate of candidates) {
        const next = await readSnapshot(artifact, candidate.number, cut, readSpec);
        if (next.createdAt !== candidate.createdAt || next.summary !== candidate.summary)
          throw new UnreadableDispatchFact(
            `Spec version ${candidate.number} changed in the history for ${ref}`
          );
        let readError: unknown;
        const readProof = (path: string) => {
          const target = datedPath(path, guidanceAt, cut);
          const run = async () => {
            try {
              const answer = await proofRead(target);
              const at = new URL(target, "http://localhost").searchParams.get("as_of");
              if (at === null)
                throw new UnreadableDispatchFact(`No learning evidence cutoff at ${target}`);
              requireDispatchCut(answer, at, target);
              return checkedProofAnswer(path, answer);
            } catch (error) {
              if (
                error instanceof JudgeReadHttpAnswer &&
                error.status === 404 &&
                askIdFromPath(path)
              )
                return undefined;
              throw error;
            }
          };
          return trackRead(`Spec learning evidence ${path}`, run).catch((error: unknown) => {
            readError = error;
            throw error;
          });
        };
        const proof = async () => {
          const base = await proofVersion(snapshot, artifact, readProof);
          const learned = await proofVersion(next, artifact, readProof);
          return readPublicLearnedSpecVersion({
            artifact: document,
            learningTo: scope,
            owner: config.owner.email,
            base,
            candidate: learned,
            read: readProof,
            onReadError: (error) => {
              throw error;
            },
          });
        };
        const receipt = await trackRead(
          `Spec learning proof for ${ref}@v${candidate.number}`,
          proof,
          (error) => error !== readError
        );
        if (!receipt) continue;
        const approved = timestampMicros(receipt.approvedAt);
        if (
          approved === undefined ||
          approved > cut ||
          approved < (timestampMicros(approvedAt) ?? approved)
        )
          throw new UnreadableDispatchFact(
            `Spec learning approval falls outside the approved history for ${ref}`
          );
        snapshot = next;
        approvedAt = receipt.approvedAt;
        learnedSources.push(receipt);
      }
    }
    if (!snapshot.markdown.trim())
      throw new UnreadableDispatchFact(
        `Dispatch returned blank approved Spec text at ${snapshot.path}`
      );
    documents.push({
      ref: versions?.get(snapshot.version) ?? ref,
      artifact,
      nativeVersion: native.version,
      version: snapshot.version,
      markdown: snapshot.markdown,
      ...(options.includeBlocks ? { blocks: snapshot.blocks } : {}),
      approvedAt,
      learnedSources,
    });
    await appendLinkedDrafts(artifact, versions, snapshot.version);
  }
  if (replayPins && documents.length !== replayPins.length)
    throw new UnreadableDispatchFact("The replay pins do not match the configured approved Specs");
  return { documents, ...(drafts.length ? { drafts } : {}), missing, specArtifacts };
}
