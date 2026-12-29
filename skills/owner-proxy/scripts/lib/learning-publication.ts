import { isDeepStrictEqual } from "node:util";
import type { Principles, ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { checkGitHub, type GitHubReceipt } from "./learning-github.ts";
import { actorFields, latestPublication } from "./learning-ledger.ts";
import { chooseArchitecture, learningDestination } from "./learning-plan.ts";
import { answerText } from "./learning-records.ts";
import type { Destination } from "./learning-types.ts";
import type { Ledger } from "./ledger.ts";

function latestTarget(records: readonly ProxyEntry[], id: string) {
  return records.findLast(
    (entry) => entry.type === "principle_target" && entry.principle_id === id
  );
}

export async function planPublication(
  config: ProxyConfig,
  ledger: Ledger,
  records: readonly ProxyEntry[],
  answer: ProxyEntry,
  line: ProxyEntry,
  stop: () => Promise<void>
) {
  const existing = latestTarget(records, line.id);
  if (existing) return existing;
  if (line.target) return line;
  const destination = await learningDestination(
    config,
    answer,
    line.principles as Principles | undefined
  );
  let target: Destination = destination.target;
  if (target.kind === "github" && destination.architecture.length > 0) {
    target = {
      ...target,
      path: await chooseArchitecture(config, answer, line.line, destination.architecture),
    };
  }
  const previous = records.find((entry) => entry.id === line.replaces);
  const publication = previous && latestPublication(records, previous.id);
  const receipt = asObject(publication?.receipt);
  const same = previous && receipt && isDeepStrictEqual(receipt.destination, target);
  let publicationId = answer.id;
  if (same && previous && publication?.destination === "github") {
    const state = await checkGitHub(publication.receipt as GitHubReceipt, config.owner);
    const priorId = latestTarget(records, previous.id)?.publication_id ?? previous.publication_id;
    if (state.state === "active" && state.open && typeof priorId === "string") {
      publicationId = priorId;
    }
  }
  await stop();
  return ledger.append(
    newEntry({
      ...actorFields(),
      type: "principle_target",
      project: line.project,
      principle_id: line.id,
      publication_id: publicationId,
      target,
      previous_line: same ? answerText(receipt?.publishedLine) : undefined,
    })
  );
}
