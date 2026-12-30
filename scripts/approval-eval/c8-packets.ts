import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { parseArgs } from "node:util";
import { captureCommand } from "../../skills/owner-proxy/scripts/lib/commands.ts";
import { DISPATCH_QUESTION_SUBJECT } from "../../skills/owner-proxy/scripts/lib/judge-packet.ts";
import type { CaseRow } from "./build-corpus";
import {
  approvalTargetVersion,
  listOf,
  optionsOf,
  outDirectory,
  pool,
  readCorpus,
  recordOf,
} from "./corpus-io";
import { type DispatchReplay, withholdEmbeddedDispatchAsks } from "./judge-replay";
import { recommendedOptions } from "./owner-eval";
import { cachedCliSource, readIssueEvents } from "./owner-evidence";
import { issueOwnerWords, type OwnerWords } from "./owner-history";
import { PrinciplesHistory, principlesAt } from "./owner-principles";
import type { PreparedReplay } from "./production-attempt";
import { renderDocument } from "./render";
import { replayCase } from "./replay";

async function readAt(operation: string, at: string) {
  const url = new URL(operation, "https://example.invalid");
  url.searchParams.set("as_of", at);
  const result = await captureCommand(
    ["dispatch", "api", "--path", `${url.pathname}${url.search}`],
    { timeoutMs: 45_000 }
  );
  if (result.code !== 0) {
    const detail = result.timedOut ? "timed out" : `exit ${result.code}`;
    throw new Error(`The as-of source refused ${url.pathname} at ${at} (${detail})`);
  }
  return JSON.parse(result.stdout.replace(/^Left out at [^\n]+: nothing\r?\n/, ""));
}

export function ownerEvidenceAt(words: readonly OwnerWords[], ask: string, at?: string) {
  return words
    .filter(
      (word) => word.source !== ask && (at === undefined || Date.parse(word.at) < Date.parse(at))
    )
    .map(({ source, text }) => ({ link: source, text }));
}

export async function prepareCase(
  row: CaseRow,
  owner: PreparedReplay["owner"],
  readOwnerWords: (issue: string) => Promise<readonly OwnerWords[]>,
  history: PrinciplesHistory
) {
  const { caseId, issueKey, askId, decisionRequestedAt: at, askCreatedAt, answeredAt } = row;
  if (
    !issueKey ||
    !row.project ||
    !askCreatedAt ||
    !at ||
    !/^[a-f0-9-]{36}$/.test(askId) ||
    !(Date.parse(askCreatedAt) <= Date.parse(at) && Date.parse(at) < Date.parse(answeredAt))
  ) {
    throw new Error(`${caseId}: no dated request for this owner answer`);
  }
  const issueCut = new Date(Date.parse(at) - 1).toISOString();
  const evidenceAt = row.kind === "question" ? issueCut : at;
  const ref = `dispatch://${issueKey}/ask/${askId}`;
  const { ask: raw } = recordOf(await readAt(`/api/v1/asks/${askId}`, at)) ?? {};
  const ask = recordOf(raw);
  if (
    !ask ||
    ask.id !== askId ||
    ask.issue_key !== issueKey ||
    ask.kind !== row.kind ||
    ask.question !== row.question ||
    ask.answer != null
  )
    throw new Error(`${caseId}: the as-of ask does not match the unanswered corpus request`);
  const replayed = await replayCase({ ...row, answeredAt: at }, undefined, (path) =>
    readAt(path, evidenceAt)
  );
  if (!replayed.complete) throw new Error(`${caseId}: incomplete as-of document evidence`);
  const ownerWords = await readOwnerWords(issueKey);
  const issuePath = `/api/v1/issues/${issueKey}`;
  const issue = recordOf(await readAt(issuePath, issueCut));
  if (!issue || typeof issue.title !== "string")
    throw new Error(`${caseId}: unreadable as-of issue`);
  const issueFacts = Object.fromEntries(
    ["title", "status", "parent", "labels", "primary_artifact_id", "resolved_repo"].map((key) => [
      key,
      issue[key],
    ])
  );
  const question = row.question ?? "";
  const options = row.kind === "question" ? optionsOf(ask.options) : row.options;
  const multiple = row.kind === "question" ? ask.multiple === true : row.multiple;
  const offered = options.flatMap(({ label }) => (label ? [label] : []));
  const subject =
    row.kind === "approval"
      ? `Should every document in the approval request be approved? ${row.approval?.documents.map((document) => document.name).join(", ") ?? ""}`
      : DISPATCH_QUESTION_SUBJECT;
  const entries = [
    { source: ref, id: askId, field: "question", text: question },
    ...options.flatMap((option, index) =>
      option.description
        ? [
            {
              source: ref,
              id: option.id ?? `${askId}:option:${index}`,
              field: "option.description",
              text: option.description,
            },
          ]
        : []
    ),
  ].filter(({ text }) => text.length);
  const argument =
    row.kind === "question" && offered.length
      ? [
          question,
          `Offered options (${multiple ? "multiple allowed" : "choose one"})\n${options
            .flatMap(({ label, description }) =>
              label ? [`- ${label}${description ? `: ${description}` : ""}`] : []
            )
            .join("\n")}`,
        ]
          .filter(Boolean)
          .join("\n\n")
      : entries.map(({ text }) => text).join("\n\n");
  const documents = (row.approval?.documents ?? []).map((document) => {
    const version = approvalTargetVersion(document);
    if (!document.artifactId || !document.name || version === null)
      throw new Error(`${caseId}: approval has no pinned document binding`);
    return { artifact_id: document.artifactId, name: document.name, version };
  });
  const evidence = [
    { link: `dispatch://${issueKey}`, text: JSON.stringify(issueFacts) },
    ...replayed.documents.flatMap((document) =>
      document.markdown && document.artifactId && document.version
        ? [
            {
              link: `dispatch://${issueKey}/artifact/${document.artifactId}@v${document.version}`,
              text: withholdEmbeddedDispatchAsks(
                renderDocument(document.markdown, evidenceAt),
                entries.map(({ text }) => text)
              ),
            },
          ]
        : []
    ),
    ...ownerEvidenceAt(ownerWords, ref, at),
  ];
  const support: DispatchReplay["reads"] = [
    { operation: issuePath, at: issueCut, value: issueFacts },
  ];
  const query = subject
    .match(/[a-z][\w-]{3,}/gi)
    ?.slice(0, 6)
    .join(" ");
  if (query) {
    const params = new URLSearchParams({
      q: query,
      project: row.project,
      kind: "ask",
      limit: "20",
    });
    params.sort();
    const operation = `/api/v1/search?${params}`;
    const found = recordOf(await readAt(operation, evidenceAt));
    if (!found || !Array.isArray(found.results))
      throw new Error(`${caseId}: unreadable historical decision search`);
    const results = [];
    for (const hit of listOf(found.results)) {
      const record = recordOf(hit);
      const id = record?.id;
      const preview = recordOf(recordOf(record?.ask)?.answer);
      if (
        typeof id !== "string" ||
        id === askId ||
        preview?.user !== owner.email ||
        typeof preview.at !== "string" ||
        !(Date.parse(preview.at) < Date.parse(at))
      )
        continue;
      const path = `/api/v1/asks/${id}`;
      const value = recordOf(await readAt(path, evidenceAt));
      const prior = recordOf(value?.ask);
      const answer = recordOf(prior?.answer);
      if (
        !prior ||
        !answer ||
        answer.user !== owner.email ||
        answer.act != null ||
        typeof answer.at !== "string" ||
        !(Date.parse(answer.at) < Date.parse(at))
      )
        continue;
      support.push({
        operation: path,
        at: evidenceAt,
        value: { ask: { id, issue_key: prior.issue_key, question: prior.question, answer } },
      });
      results.push({ id, ask: { answer: { user: preview.user } } });
    }
    support.push({ operation, at: evidenceAt, value: { results } });
  }
  const prepared: PreparedReplay = {
    caseId,
    owner,
    principles: principlesAt(history, at)
      .entries.map(({ text }) => text)
      .join("\n"),
    facts: {
      item: {
        item: ref,
        id: askId,
        issue: issueKey,
        project: row.project,
        kind: row.kind === "approval" ? "approvals" : "questions",
        arrived: new Date(row.kind === "question" ? at : askCreatedAt).toISOString(),
        evidence_at: evidenceAt,
        revision:
          row.kind === "approval"
            ? { documents: documents.map(({ artifact_id, version }) => ({ artifact_id, version })) }
            : typeof ask.edited_at === "string"
              ? ask.edited_at
              : null,
        documents,
      },
      facts: {
        subject,
        evidence,
        ...(row.kind === "approval" ? { options: offered, multiple } : {}),
      },
      withheld: entries.map(({ source, id, field }) => ({ source, id, field })),
    },
    argument: { argument, entries },
    dispatch: { askedAt: at, whoami: { email: owner.email, id: owner.email }, reads: support },
  };
  const recommended = row.kind === "question" ? recommendedOptions({ ...row, options, multiple }) : [];
  return {
    prepared,
    label: {
      caseId,
      answeredAt,
      action: row.kind === "approval" ? row.verdict : "answer",
      options: row.selected,
      ...(row.kind === "question" ? { question, offered } : {}),
      words: row.words ?? undefined,
      recommended,
      recommendedWords: options
        .filter(({ label }) => label && recommended.includes(label))
        .map(({ label, description }) => [label, description].filter(Boolean).join(": "))
        .join("\n"),
    },
  };
}

if (import.meta.main) {
  try {
    const { values } = parseArgs({
      args: Bun.argv.slice(2),
      options: {
        corpus: { type: "string" },
        out: { type: "string" },
        "owner-github": { type: "string" },
        principles: { type: "string" },
        roster: { type: "string" },
      },
    });
    if (
      !values.corpus ||
      !values.out ||
      !values["owner-github"] ||
      !values.principles ||
      !values.roster
    ) {
      throw new Error(
        "Use --corpus <corpus output> --out <private directory> --owner-github <login> --principles <history JSON> --roster <case IDs JSON>"
      );
    }
    const out = await outDirectory(values.out);
    const corpus = await readCorpus(values.corpus);
    const owner = { email: corpus.snapshot.person, github: values["owner-github"] };
    const roster: string[] = await Bun.file(values.roster).json();
    const history = PrinciplesHistory.parse(await Bun.file(values.principles).json());
    if (!Array.isArray(roster) || !roster.length || new Set(roster).size !== roster.length)
      throw new Error("Supply a nonempty, distinct roster");
    const source = await cachedCliSource(join(out, "events"));
    const wordsByIssue = new Map<string, Promise<OwnerWords[]>>();
    const readOwnerWords = (issue: string) => {
      let words = wordsByIssue.get(issue);
      if (!words) {
        words = readIssueEvents(source, issue).then((events) =>
          issueOwnerWords(events, owner.email)
        );
        wordsByIssue.set(issue, words);
      }
      return words;
    };
    const result = new Map<string, Awaited<ReturnType<typeof prepareCase>>>();
    await pool(roster, 4, async (id) => {
      const row = corpus.byCaseId.get(id);
      if (!row) throw new Error(`The roster names an unknown case: ${id}`);
      result.set(id, await prepareCase(row, owner, readOwnerWords, history));
    });
    const ordered = roster.map((id) => {
      const entry = result.get(id);
      if (!entry) throw new Error(`No sealed packet for ${id}`);
      return entry;
    });
    await Promise.all([
      writeFile(join(out, "cases.json"), JSON.stringify(ordered.map(({ prepared }) => prepared)), {
        mode: 0o600,
        flag: "wx",
      }),
      writeFile(join(out, "labels.json"), JSON.stringify(ordered.map(({ label }) => label)), {
        mode: 0o600,
        flag: "wx",
      }),
    ]);
    console.log(`${result.size} dated cases sealed with separate scoring labels.`);
  } catch (error) {
    console.error(String(error));
    process.exitCode = 2;
  }
}
