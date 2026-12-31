import { dispatchCreateKey } from "./commands.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { UnreadableJudgeFact } from "./judge-read-failures.ts";
import type { LearningJournal } from "./learning-daily-asks.ts";
import type { DailyEdit } from "./learning-daily-documents.ts";
import { readLearning, type ScopedLearningEvent } from "./learning-daily-events.ts";
import { dailyFactReader } from "./learning-daily-history-read.ts";
import { uuid } from "./learning-daily-sources.ts";
import {
  dailyWriteEvents,
  recordDailyWriteAttempt,
  recoverDailyWrite,
} from "./learning-daily-write-recovery.ts";
import {
  attributeCommittedLearningCreate,
  type LearningDispatchCreate,
  LearningWriteRefused,
  learningWriter,
  postLearningCreate,
  savedLearningCommit,
} from "./learning-dispatch-create.ts";
import { encodePublicLearningProposal } from "./learning-public-receipt.ts";
import { publicLearningProposalRef } from "./learning-public-receipt-format.ts";

export const fixedProposalVersion = 1;

export function learningTarget(edit: DailyEdit) {
  const ref = `dispatch://${edit.project}/artifact/${edit.artifact}`;
  return edit.block === null ? ref : `${ref}#b-${edit.block}`;
}

function proposalText(edit: DailyEdit) {
  if (edit.baseVersion !== undefined)
    return encodePublicLearningProposal({
      ...edit,
      baseVersion: edit.baseVersion,
      revert: edit.revert !== undefined,
    });
  const wording = {
    target: learningTarget(edit),
    source: edit.source,
    old: edit.old,
    new: edit.text,
  };
  const json = JSON.stringify(wording, null, 2);
  const fence = "`".repeat(
    1 + (json.match(/`+/g) ?? []).reduce((longest, run) => Math.max(longest, run.length), 2)
  );
  return `# Proposed Spec edit\n\n[Owner's decision](${edit.source})\n\n${fence}json\n${json}\n${fence}\n`;
}

export function proposalKey(owner: string, day: string, issue: string, index: number) {
  return dispatchCreateKey("learning-daily-proposal", owner, day, issue, String(index));
}

export function fixedProposal(records: readonly ProxyEntry[], key: string) {
  return records.findLast(
    (row) => row.type === "learning_proposal" && row.proposal_key === key && row.state === "fixed"
  );
}

export async function verifyFixedProposal(
  issue: string,
  row: Record<string, unknown>,
  edit: DailyEdit,
  read = readLearning
) {
  const { proposal_id: id, proposal_slug: slug, proposal_ref: ref } = row;
  if (typeof id !== "string" || !uuid.test(id)) return false;
  const root = `/api/v1/artifacts/${id}`;
  let metadataPath = root;
  if (ref === undefined) {
    if (typeof slug !== "string" || !/^[\w.-]+$/.test(slug)) return false;
    metadataPath = `/api/v1/issues/${issue}/artifacts/${slug}`;
  } else if (ref !== publicLearningProposalRef(id, fixedProposalVersion)) {
    return false;
  }
  await read(metadataPath, (body) => {
    const resolved = asObject(body);
    if (
      resolved?.id !== id ||
      resolved.issue_key !== issue ||
      (ref === undefined && resolved.slug !== slug) ||
      resolved.kind !== "doc"
    )
      throw new UnreadableJudgeFact(
        `Dispatch did not identify the fixed proposal at ${metadataPath}`
      );
  });
  const versionPath = `${root}/versions/${fixedProposalVersion}`;
  return read(versionPath, (body) => {
    const point = asObject(body);
    if (
      point?.number !== fixedProposalVersion ||
      point.summary !== row.proposal_key ||
      !Array.isArray(point.authors) ||
      point.authors.length !== 1 ||
      typeof row.proposal_writer !== "string" ||
      !learningWriter(point.authors[0], row.proposal_writer) ||
      typeof point.markdown !== "string" ||
      point.markdown.trimEnd() !== proposalText(edit).trimEnd()
    )
      throw new UnreadableJudgeFact(`Dispatch did not prove the fixed proposal at ${versionPath}`);
    return true;
  });
}

export async function ensureFixedProposal(
  journal: LearningJournal,
  issue: string,
  day: string,
  edit: DailyEdit,
  index: number
) {
  const { owner, records, session, append, beforeWrite, verifyWriter } = journal;
  const key = proposalKey(owner, day, issue, index);
  const root = `/api/v1/issues/${issue}`;
  const write: LearningDispatchCreate = {
    key,
    ref: `dispatch://${issue}`,
    operation: "learning_daily_proposal",
  };
  const scope = {
    kind: "proxy" as const,
    item: write.ref,
    project: issue.split("-")[0],
    revision: write.key,
    arrived: null,
  };
  const read = dailyFactReader(journal.readConfig, scope);
  const rows = records.filter(
    (row) => row.type === "learning_proposal" && row.proposal_key === key
  );
  const previous = fixedProposal(rows, key);
  if (previous) return previous;
  const refused = rows.findLast(({ state }) => state === "refused");
  if (refused?.required_read_failed) return;
  if (refused) throw new LearningWriteRefused(String(refused.code), write.ref);
  const committed = savedLearningCommit(records, write);
  const attempts = rows.filter(({ state }) => state === "sending");
  const sessions = attempts.map(({ session }) => session);
  const name = `learning-proposal-${key.slice("owner-proxy:".length)}.md`;
  const invalid = `Dispatch did not prove the fixed proposal ${name} on ${write.ref}`;
  const save = (state: string, fields: Record<string, unknown> = {}) =>
    append({ type: "learning_proposal", proposal_key: key, state, ...fields });

  let returned = rows.findLast(({ state }) => state === "receipt");
  const recovered =
    !committed && !returned && attempts.length
      ? await recoverDailyWrite(journal, write, () => findProposal(true))
      : undefined;
  if (recovered) return save("fixed", recovered);

  if (!committed && !returned) {
    await beforeWrite();
    const requestKey = await recordDailyWriteAttempt(write, attempts, session, (fields) =>
      save("sending", fields)
    );
    if (!sessions.includes(session)) sessions.push(session);
    await verifyWriter();
    await beforeWrite();
    const outcome = await postLearningCreate(
      `${root}/artifacts`,
      write,
      { name, content: proposalText(edit), summary: key },
      requestKey
    ).catch(async (error) => {
      if (error instanceof LearningWriteRefused) await save("refused", { code: error.code });
      throw error;
    });
    if (outcome.status === "in_flight" || outcome.status === "uncertain") return;
    const receipt = outcome.status === "receipt" ? asObject(outcome.receipt) : undefined;
    const artifact = asObject(receipt?.artifact);
    const id = artifact?.id;
    const valid =
      artifact?.issue_key === issue &&
      artifact.name === name &&
      asObject(receipt?.version)?.number === fixedProposalVersion &&
      typeof id === "string" &&
      uuid.test(id);
    returned = await save("receipt", { proposal_id: valid ? id : null });
  }

  const proven = await attributeCommittedLearningCreate(write, committed, findProposal, append, {
    config: journal.readConfig,
    scope,
    read: `${root}/events fixed proposal proof`,
    diagnostic: invalid,
  });
  return save("fixed", proven);

  async function findProposal(uncertain = false) {
    const matches = [];
    for await (const event of dailyWriteEvents(root, 0, read)) {
      const match = proposalReceipt(event);
      if (match === undefined) continue;
      if (match === null && uncertain) throw new Error(invalid);
      matches.push(match);
    }
    const [match] = matches;
    if (
      matches.length === 1 &&
      match &&
      (await verifyFixedProposal(issue, { ...match, proposal_key: key }, edit, read))
    )
      return match;
    if (uncertain && matches.length > 0) throw new Error(invalid);
  }

  function proposalReceipt(event: ScopedLearningEvent) {
    if (event.type !== "artifact.created") return;
    const artifact = asObject(asObject(event.payload)?.artifact);
    if (typeof artifact?.name === "string" && artifact.name !== name) return;
    if (
      artifact?.name !== name ||
      (returned?.proposal_id != null && returned.proposal_id !== artifact.id) ||
      event.issue_key !== issue ||
      event.artifact_id !== null ||
      artifact.issue_key !== issue ||
      artifact.kind !== "doc" ||
      typeof artifact.id !== "string" ||
      !uuid.test(artifact.id) ||
      typeof artifact.slug !== "string" ||
      !/^[\w.-]+$/.test(artifact.slug) ||
      !Array.isArray(artifact.versions) ||
      artifact.versions.length !== 1
    )
      return null;
    const version = asObject(artifact.versions[0]);
    const authors = version?.authors;
    if (
      version?.number !== fixedProposalVersion ||
      version.summary !== key ||
      !Array.isArray(authors) ||
      authors.length !== 1
    )
      return null;
    const writer = sessions.find(
      (session) =>
        learningWriter(event.actor, session) &&
        learningWriter(artifact.created_by, session) &&
        learningWriter(authors[0], session)
    );
    if (!writer) return null;
    return {
      proposal_id: artifact.id,
      proposal_slug: artifact.slug,
      proposal_ref: publicLearningProposalRef(artifact.id, fixedProposalVersion),
      proposal_writer: writer,
    };
  }
}
