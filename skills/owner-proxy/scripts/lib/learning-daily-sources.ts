import { askItem } from "../kinds/dispatch/shape.ts";
import { getOk } from "./commands.ts";
import { PROJECT_KEY, type ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject, isStrings } from "./json.ts";
import { learningDispatchGet } from "./learning-dispatch-create.ts";
import {
  admitsDispatchRepairCorrection,
  dispatchAnswerText,
  dispatchLesson,
  learningAnswer,
} from "./learning-records.ts";
import { learningReviewAskId, reviewAskId } from "./learning-review-ref.ts";
import {
  admitsLearningSample,
  isGeneratedSampleAsk,
  isSelectedSample,
  readLearningSamples,
} from "./learning-samples.ts";

export const uuid = /^[\da-f]{8}(?:-[\da-f]{4}){3}-[\da-f]{12}$/i;
const sourceLink = /^(?:dispatch:\/\/[\w@./#-]+|https:\/\/github\.com\/[\w@./#?=&%-]+)$/;
export const getLearning = (path: string) => getOk(learningDispatchGet, path);

export interface OwnerWords {
  link: string;
  project: string;
  text: string;
  context?: string;
  selected?: string[];
}

export async function ownerWords(
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  from: Date,
  to: Date,
  unavailable: (ref: string, error: unknown) => void,
  pendingOwnAsks: ReadonlySet<string>,
  unreadableAskRoots: ReadonlySet<string>
) {
  const owner = config.owner.email.toLowerCase();
  const inWindow = (at: unknown) =>
    typeof at === "string" && Date.parse(at) >= +from && Date.parse(at) < +to;
  const words = new Map<string, OwnerWords>();
  const writtenAnswers = new Map<number, OwnerWords>();
  const known = new Set(records.map(learningReviewAskId));
  const samples = await readLearningSamples(config, records);
  function excluded(ref: string) {
    const id = reviewAskId(ref.split("#")[0]);
    return (
      (id !== undefined && (known.has(id) || pendingOwnAsks.has(id))) ||
      isGeneratedSampleAsk(samples, ref) ||
      [...unreadableAskRoots].some((root) => ref.startsWith(`${root}/ask/`))
    );
  }
  for (const row of records) {
    if (
      !learningAnswer(row, owner) ||
      !admitsDispatchRepairCorrection(row, records, owner) ||
      !admitsLearningSample(row, samples, records) ||
      !inWindow(row.answered_at ?? row.observed_at) ||
      !row.project ||
      !PROJECT_KEY.test(row.project) ||
      typeof row.link !== "string" ||
      !sourceLink.test(row.link) ||
      typeof row.answer !== "string" ||
      (row.trigger !== "sampled_disagreement" && excluded(row.item ?? row.link))
    )
      continue;
    const decision = {
      link: row.link,
      project: row.project,
      text: row.answer,
      context: row.item,
      selected: isStrings(row.selected) ? row.selected : undefined,
    };
    words.set(row.link, decision);
    const event = Number(row.answer_event_id ?? row.event_id);
    if (row.source === "dispatch" && Number.isSafeInteger(event) && event > 0)
      writtenAnswers.set(event, decision);
  }
  let before: number | undefined;
  for (;;) {
    const params = new URLSearchParams({ sort: "-id", limit: "100" });
    if (before !== undefined) params.set("before", String(before));
    const items = asObject(await getLearning(`/api/v2/events?${params}`))?.items;
    if (!Array.isArray(items)) throw new Error("Dispatch did not return the day's source events");
    let belowWindow = true;
    for (const value of items) {
      const { id, type, actor, project, issue_key, artifact_id, payload, created_at } =
        asObject(value) ?? {};
      if (
        typeof id !== "number" ||
        !Number.isSafeInteger(id) ||
        id < 1 ||
        (before !== undefined && id >= before) ||
        typeof created_at !== "string" ||
        !Number.isFinite(Date.parse(created_at))
      )
        throw new Error("Dispatch returned an invalid source event page");
      before = id;
      belowWindow &&= Date.parse(created_at) < +from;
      const writer = asObject(actor);
      if (
        !inWindow(created_at) ||
        typeof project !== "string" ||
        !PROJECT_KEY.test(project) ||
        writer?.kind !== "user" ||
        writer.proven !== true ||
        writer.act != null ||
        typeof writer.id !== "string" ||
        writer.id.toLowerCase() !== owner
      )
        continue;
      const body = asObject(payload);
      const root =
        typeof issue_key === "string" && /^[A-Z][A-Z0-9]*-\d+$/.test(issue_key)
          ? `dispatch://${issue_key}`
          : typeof artifact_id === "string" && uuid.test(artifact_id)
            ? `dispatch://${project}/artifact/${artifact_id}`
            : undefined;
      if (!root || typeof body?.id !== "string" || !uuid.test(body.id)) continue;
      if (type === "comment.created" && typeof body.body === "string" && body.body.trim()) {
        const ref =
          typeof body.ask_id === "string" && uuid.test(body.ask_id)
            ? `${root}/ask/${body.ask_id}`
            : root;
        if (excluded(ref)) continue;
        const link = `${root}/comment/${body.id}`;
        if (!words.has(link)) words.set(link, { project, link, text: body.body, context: ref });
      }
      if (type !== "ask.answered" || (body.kind !== "question" && body.kind !== "approval"))
        continue;
      const ref = `${root}/ask/${body.id}`;
      if (excluded(ref)) continue;
      const recorded = writtenAnswers.get(id);
      if (recorded) {
        if (typeof body.question === "string" && recorded.project === project)
          recorded.context = body.question;
        continue;
      }
      try {
        const item = askItem({ ...body, project, issue_key, artifact_id }, body.kind);
        const kind = body.kind === "question" ? "questions" : "approvals";
        if (item.item !== ref || isSelectedSample(samples, kind, item.item, item.revision))
          continue;
        const answer = dispatchLesson(
          {
            id,
            at: created_at,
            state: "closed",
            item,
            ownerAnswer: body.answer,
            previousAnswer: body.previous_answer,
          },
          kind,
          owner,
          records
        );
        if (answer && !words.has(answer.link)) {
          const fullText = dispatchAnswerText(asObject(body.answer)?.text);
          words.set(answer.link, {
            link: answer.link,
            project,
            text: fullText ?? answer.answer,
            selected: answer.selected,
            context: typeof body.question === "string" ? body.question : ref,
          });
        }
      } catch (error) {
        unavailable(ref, error);
      }
    }
    if (belowWindow || items.length < 100) return [...words.values()];
  }
}
