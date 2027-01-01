import type { ProxyConfig } from "../../lib/config.ts";
import { field, stringField } from "../../lib/json.ts";
import { type DispatchRead, readAsDispatchOwner } from "../dispatch/transport.ts";
import { readGitHubArchitecture } from "../github/architecture.ts";
import { type PacketReads, withGitHubPacketReads } from "../github/packet-reads.ts";
import { PacketBindingChanged } from "../github/packet-snapshot.ts";
import { type ArgumentEntry, writeGitHubPackets } from "../github/packets.ts";
import {
  type GitHubRead,
  GitHubReadError,
  githubReadError,
  readAsGitHubOwner,
} from "../github/transport.ts";
import type { WorkItem } from "../registry.ts";
import { readCodeowners } from "./codeowners.ts";
import { readFullDiff } from "./diff.ts";
import {
  linkedDecisions,
  type ReviewEvidence,
  readDecisionWords,
  readDiscussion,
} from "./discussion.ts";
import { commitSha, pullBinding, pullPath, pullTarget, readPull } from "./review-api.ts";
import { orgInScope } from "./scope.ts";

interface PacketDependencies {
  read?: GitHubRead;
  dispatch?: DispatchRead;
}

export async function prepareReviewPackets(
  work: WorkItem,
  config: ProxyConfig,
  dependencies: PacketDependencies = {}
): Promise<string> {
  return withGitHubPacketReads(work, config, dependencies.read ?? readAsGitHubOwner, (reads) =>
    prepare(work, config, reads, dependencies.dispatch ?? readAsDispatchOwner)
  );
}

async function prepare(
  work: WorkItem,
  config: ProxyConfig,
  reads: PacketReads,
  dispatch: DispatchRead
): Promise<() => Promise<string>> {
  const { read, live, failures, check } = reads;
  const target = pullTarget(work.item);
  if (
    work.kind !== "code_owner_reviews" ||
    work.mode === "off" ||
    !target ||
    !orgInScope(config, target.repository.split("/")[0]) ||
    typeof work.revision !== "string" ||
    !commitSha.test(work.revision)
  ) {
    throw new Error("Review packet work must bind a live GitHub pull request to a head commit");
  }
  const readBoundPull = async () => {
    const pull = await readPull(live, config, target);
    try {
      return { pull, binding: pullBinding(pull, target) };
    } catch (error) {
      if (error instanceof GitHubReadError) await reads.invalidate(error.path, error.message, true);
      throw error;
    }
  };
  const {
    pull,
    binding: { item, head, base, state },
  } = await readBoundPull();
  if (!commitSha.test(base) || head !== work.revision || state !== "open") {
    throw new PacketBindingChanged("GitHub pull request moved before review packet preparation");
  }
  await reads.bind();

  const subject = `Review ${target.repository} pull request #${target.number} at ${head}`;
  const evidence: ReviewEvidence[] = [];
  const title = stringField(pull, "title");
  const body = stringField(pull, "body");
  const argument: ArgumentEntry[] = [];
  if (title)
    argument.push({ source: item, id: String(target.number), field: "title", text: title });
  if (body) argument.push({ source: item, id: String(target.number), field: "body", text: body });
  const decisions = linkedDecisions(`${body}\n${title}`);
  const decisionIssues = [...new Set(decisions.map(({ issue }) => issue))];
  const decisionIssue = decisionIssues.length === 1 ? decisionIssues[0] : undefined;
  if (decisionIssue)
    evidence.push({
      link: `dispatch://${decisionIssue}`,
      text: JSON.stringify({ resolved_repo: target.repository }),
    });
  const diffLink = `https://github.com/${target.repository}/compare/${base}...${head}`;
  const facts: Record<string, unknown> & { evidence: ReviewEvidence[] } = {
    subject,
    evidence,
    base,
    head,
    diffLink,
    linkedDecisions: decisions,
  };

  const limits: string[] = [];
  let unavailable = "the full pull request diff";
  try {
    const fullDiff = await readFullDiff(read, config, target, base, head, pull);
    facts.fullDiff = fullDiff;
    evidence.push({ link: diffLink, text: `Complete diff from ${base} to ${head}` });
    unavailable = "CODEOWNERS at the pull request base";
    const owners = await readCodeowners(read, config, target.repository, base);
    facts.ownerDiff = fullDiff.filter(
      ({ filename, previousFilename }) =>
        owners.owns(filename) || (previousFilename !== undefined && owners.owns(previousFilename))
    );
    facts.codeownersLink = owners.link;
    unavailable = "the repository principles at the pull request base";
    facts.architecture = await readGitHubArchitecture(
      read,
      config,
      target.repository,
      base,
      fullDiff.flatMap(({ filename, previousFilename }) =>
        previousFilename ? [filename, previousFilename] : [filename]
      )
    );
    unavailable = "the owner's words and the pull request discussion";
    const author = stringField(field(pull, "user"), "login").toLowerCase();
    if (!author) {
      const path = pullPath(target);
      const error = githubReadError(path, "did not return the pull request author");
      await reads.invalidate(path, error.message, true);
      throw error;
    }
    const discussionFailures = await readDiscussion(
      read,
      config,
      target,
      item,
      author,
      evidence,
      argument,
      reads.invalidate
    );
    if (discussionFailures.length) {
      const reason = `Could not read ${unavailable}: ${discussionFailures.join("; ")}`;
      failures.push(reason);
      limits.push(reason);
    }
    unavailable = "the linked Dispatch decision";
    check();
    await readDecisionWords(
      reads.decisions(dispatch),
      config,
      decisions,
      evidence,
      argument,
      reads.invalidate
    );
  } catch (error) {
    if (error instanceof GitHubReadError) await reads.invalidate(error.path, error.message);
    failures.push(
      `Could not read ${unavailable}: ${error instanceof Error ? error.message : String(error)}`
    );
    limits.push(`Could not read ${unavailable}`);
  }
  if (limits.length) facts.cannotRead = limits.join("\n");

  check();
  const { binding: current } = await readBoundPull();
  if (current.head !== head || current.base !== base || current.state !== "open") {
    throw new PacketBindingChanged("GitHub pull request moved while preparing the review packet");
  }
  check();
  if (failures.length) facts.readErrors = failures;
  return () => writeGitHubPackets(work, facts, argument, decisionIssue);
}
