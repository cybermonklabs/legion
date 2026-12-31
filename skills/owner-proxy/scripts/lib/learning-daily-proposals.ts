import { dispatchCreateKey } from "./commands.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import type { LearningJournal } from "./learning-daily-asks.ts";
import type { DailyEdit } from "./learning-daily-documents.ts";
import { getLearning, scopedLearningEvents } from "./learning-daily-events.ts";
import { uuid } from "./learning-daily-sources.ts";
import {
  attributeCommittedLearningCreate,
  type LearningDispatchCreate,
  LearningWriteRefused,
  learningWriter,
  postLearningCreate,
  savedLearningCommit,
} from "./learning-dispatch-create.ts";
import { encodePublicLearningProposal } from "./learning-public-receipt.ts";

export const fixedProposalVersion = 1;

export function learningTarget(edit: DailyEdit) {
  const ref = `dispatch://${edit.project}/artifact/${edit.artifact}`;
  return edit.block === null ? ref : `${ref}#b-${edit.block}`;
}

function proposalText(edit: DailyEdit) {
  if (edit.baseVersion !== undefined)
    return encodePublicLearningProposal({ ...edit, baseVersion: edit.baseVersion });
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
  edit: DailyEdit
) {
  const point = asObject(
    await getLearning(
      `/api/v1/issues/${issue}/artifacts/${row.proposal_slug}/versions/${fixedProposalVersion}`
    )
  );
  return (
    point?.number === fixedProposalVersion &&
    point.summary === row.proposal_key &&
    Array.isArray(point.authors) &&
    point.authors.length === 1 &&
    typeof row.proposal_writer === "string" &&
    learningWriter(point.authors[0], row.proposal_writer) &&
    typeof point.markdown === "string" &&
    point.markdown.trimEnd() === proposalText(edit).trimEnd()
  );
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
  const rows = records.filter(
    (row) => row.type === "learning_proposal" && row.proposal_key === key
  );
  const previous = fixedProposal(rows, key);
  if (previous) return previous;
  const refused = rows.findLast(({ state }) => state === "refused");
  if (refused) throw new LearningWriteRefused(String(refused.code), write.ref);
  const committed = savedLearningCommit(records, write);
  const sessions = rows.filter(({ state }) => state === "sending").map(({ session }) => session);
  const name = `learning-proposal-${key.slice("owner-proxy:".length)}.md`;
  const save = (state: string, fields: Record<string, unknown> = {}) =>
    append({ type: "learning_proposal", proposal_key: key, state, ...fields });

  let returned = rows.findLast(({ state }) => state === "receipt");
  if (!committed && !returned) {
    await beforeWrite();
    if (!sessions.includes(session)) {
      await save("sending");
      sessions.push(session);
    }
    await verifyWriter();
    await beforeWrite();
    const outcome = await postLearningCreate(`${root}/artifacts`, write, {
      name,
      content: proposalText(edit),
      summary: key,
    }).catch(async (error) => {
      if (error instanceof LearningWriteRefused) await save("refused", { code: error.code });
      throw error;
    });
    if (outcome.status === "in_flight" || outcome.status === "uncertain") return;
    if (outcome.status === "receipt") {
      const receipt = asObject(outcome.receipt);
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
  }

  const proven = await attributeCommittedLearningCreate(
    write,
    committed,
    async () => {
      if (returned?.proposal_id === null) return;
      const matches = [];
      for await (const event of scopedLearningEvents(root)) {
        if (
          event.type !== "artifact.created" ||
          event.issue_key !== issue ||
          event.artifact_id !== null
        )
          continue;
        const artifact = asObject(asObject(event.payload)?.artifact);
        if (
          artifact?.issue_key !== issue ||
          artifact.name !== name ||
          artifact.kind !== "doc" ||
          typeof artifact.id !== "string" ||
          !uuid.test(artifact.id) ||
          (returned && artifact.id !== returned.proposal_id) ||
          typeof artifact.slug !== "string" ||
          !/^[\w.-]+$/.test(artifact.slug) ||
          !Array.isArray(artifact.versions) ||
          artifact.versions.length !== 1
        )
          continue;
        const version = asObject(artifact.versions[0]);
        const authors = version?.authors;
        if (
          version?.number !== fixedProposalVersion ||
          version.summary !== key ||
          !Array.isArray(authors) ||
          authors.length !== 1
        )
          continue;
        const writer = sessions.find(
          (session) =>
            learningWriter(event.actor, session) &&
            learningWriter(artifact.created_by, session) &&
            learningWriter(authors[0], session)
        );
        if (!writer) continue;
        matches.push({
          proposal_id: artifact.id,
          proposal_slug: artifact.slug,
          proposal_writer: writer,
        });
      }
      const [match] = matches;
      if (
        matches.length === 1 &&
        (await verifyFixedProposal(issue, { ...match, proposal_key: key }, edit))
      )
        return match;
    },
    append
  );
  return save("fixed", proven);
}
