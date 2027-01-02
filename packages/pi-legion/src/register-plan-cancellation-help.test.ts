import { afterAll, expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";

const ROOT = path.resolve(import.meta.dir, "../../..");
const GUIDE = "docs/site/src/content/docs/legion/troubleshooting.md";
const BUILD_DISPATCH_CLI = "packages/envoy-client/scripts/build-dispatch-cli.sh";

const scratch: string[] = [];
afterAll(() => {
  for (const dir of scratch.splice(0)) rmSync(dir, { recursive: true, force: true });
});

function scratchDir(prefix: string): string {
  const dir = mkdtempSync(path.join(tmpdir(), prefix));
  scratch.push(dir);
  return dir;
}

type Fact = {
  fact: string;
  says: RegExp[];
  saysNot?: RegExp[];
  contradicts: RegExp[];
  follows?: Fact;
};

const NEGATION =
  /\b(not|never|cannot|can't|no longer|need not|needs? no|does not|do not|don't|doesn't|isn't|aren't)\b/;

const HOLDER: Fact = {
  fact: "only the holder can amend the selected task plan",
  says: [/\b(only|must)\b/, /\b(own|owns|hold|holds)\b/, /\b(you|architect)\b/, /\bplan\b/],
  saysNot: [/\b(experiment|group)\b/],
  contradicts: [
    NEGATION,
    /\bany\b|\bnon-?(holders?|owners?)\b/,
    /\b(barred|banned|forbidden|prohibited|blocked|excluded|denied|disallowed)\b/,
    /\b(another|other) (issue|issue's|issues)\b/,
    /\b(ask|asks|asking|let|lets|delegate|delegates|delegating|allow|allows|permit|permits)\b/,
    /\bonly one of\b/,
    /\b(every|each|all) (agents?|architects?|workers?|sessions?)\b|\bevery(one|body)\b/,
    /\b(an)?other (agents?|architects?|engineers?|workers?|sessions?|teams?|person|people)\b/,
    /\b(too|as well|also)\b/,
    /\b(workers?|testers?|reviewers?|implementers?|operators?|controllers?)\b.*\b(can|may)\b.*\b(amend|register|do this|do it)\b/,
  ],
};
const ID_AND_REASON: Fact = {
  fact: "each cancellation gives the task ID and the reason",
  says: [
    /\bcancellations?\b/,
    /\bids? and (the )?reasons?\b|\{task, reason\}: the ids?\b.*\band the reasons?\b/,
  ],
  contradicts: [
    NEGATION,
    /\b(without|omit|omits|omitted|leave|leaves|left|blank|empty|skip|skips|optional|optionally|either)\b|\b(up to you|your choice|if you like|if you want|if you have one|if any|if needed)\b/,
    /\b(where the|instead of|in place of|swap|swaps|swapped)\b/,
    /\b(ids?|reasons?)\b.*\b(in|into|under|to) (the )?(transfers|archives)\b/,
    /\bno (task )?ids?\b|\bno reasons?\b|\b(ids?|reasons?) alone\b|\b(only|just) (the |a |its )?(task )?(ids?|reasons?)\b|\b(ids?|reasons?) (is|are) enough\b/,
    /\bids?\b.*\bor\b.*\breasons?\b|\breasons?\b.*\bor\b.*\bids?\b/,
    /\bids?\b.*\b(in|into|as|under|for) (the |its |a )?(reason|repository|tag|commit|binding)\b/,
    /\breasons?\b.*\b(in|into|as|under|for) (the |its |a )?(task|id)\b/,
    /\b(reason|repository|tag|commit|binding)( field)? (holds|takes|gets|carries|is|contains|names)\b.*\bids?\b/,
    /\btask( field)? (holds|takes|gets|carries|is|contains|names)\b.*\breasons?\b/,
    /\bworkflow task key\b.*\bcancellations?\b|\bcancellations?\b.*\bworkflow task key\b/,
  ],
};
const ZERO_TASKS: Fact = {
  fact: "the amended plan can have zero tasks",
  says: [/\b(version|plan)\b.*\b(can|may) (have|hold|list|contain) (no|zero) tasks\b/],
  contradicts: [
    NEGATION,
    /\b(refuses?|refused|rejects?|rejected|drafts?|drafted|only|errors?|fails?|invalid)\b|\bat least one\b|\bone or more\b|\bmust (keep|have|hold|contain|list)\b/,
  ],
};
const ARCHIVE_NEEDED: Fact = {
  fact: "cancelling unmerged work needs an archive",
  says: [
    /\barchives?\b/,
    /\bunmerged\b/,
    /\bcancel(s|led|ling|lation|lations)?\b/,
    /\b(needs?|requires?|must|give)\b/,
  ],
  saysNot: [/\b(may|can|removed|transfers?)\b/],
  contradicts: [
    NEGATION,
    /\b(without|optional|optionally|unless|except|only|later|afterwards)\b|\bno archive\b/,
    /\b(discard|discards|discarded|discarding|delete|deletes|deleted|deleting|deletion|drop|drops|dropped|dropping|prune|prunes|pruned|pruning|expire|expires|expired|overwrite|overwrites|overwritten|overwriting|remove|removes|removed|removing|removal|replace|replaces|replaced|replacing|destroy|destroys|destroyed|destroying|erase|erases|erased|erasing|temporary|gone|lost)\b|\bclean(s|ed|ing)? up\b|\bthrow(n|s|ing)? away\b/,
    /^(?=.*\barchives?\b)(?=.*\b(needs?|requires?)\b)(?=.*\b(removed (task|work)|transfers?|transferred|passed on)\b)/,
  ],
};
const REMOTE_TAG: Fact = {
  fact: "the archive is a remote tag that reaches the archive's commit",
  says: [
    /\b(remote tag|tag on the remote|tag must be on the remote)\b/,
    /\breach(es)? the archive's commit\b/,
    /\b(is|must|needs?|requires?|verifies)\b/,
  ],
  contradicts: [
    NEGATION,
    /\b(local|unpushed|lightweight|sibling|parent|base|first|older|earlier|later|different|another|other|branch|branches|reported)\b|\bno tag\b|\bany (tag|commit|revision)\b/,
    /\breach(es)? (?!the archive's commit\b)/,
    /\b(refuses?|refused|rejects?|rejected|declines?|declined|insufficient|invalid|optional|optionally|fails?|failed|errors?)\b|\b(not enough|turns? down|wrong|bad|incorrect)\b/,
    /\b(machine|clone|workspace|working copy)\b/,
    /\b(only|when|if|unless|or|either|instead)\b/,
  ],
};
const WORKFLOW_KEY: Fact = {
  fact: "the archive's task field holds the workflow task key",
  says: [/\barchives?\b/, /\bworkflow task key (in|as) (the )?(archive's |archives\[\]\.)?task\b/],
  contradicts: [
    NEGATION,
    /\bworkflow task key\b.*\b(in|into|as|under) (the )?(archive's |archives\[\]\.)?(repository|tag|commit|reason|binding)\b/,
    /\b(repository|tag|commit|reason|binding)( field)? (holds|takes|gets|carries|is|contains|names)\b.*\bworkflow task key\b/,
    /\b(set|put|give|use|write|fill)\b.*\b(repository|tag|commit|reason|binding)( field)?\b.*\b(to|as|with)\b.*\bworkflow task key\b/,
    /\btask( field)? (holds|takes|gets|carries|is|contains|names)\b(?!.*\bworkflow task key\b)/,
    /\bauthored\b.*\barchives?\b|\barchives?\b.*\bauthored\b/,
    /\bsame (task )?(id|key)\b/,
  ],
};
const PULL_REQUEST_HEAD_REACH: Fact = {
  fact: "the archive tag reaches the head of each undelivered pull request of the task, with or without a report",
  says: [
    /\btag\b.*\breach(es)?\b.*\bhead of (each|every) undelivered pull request\b/,
    /\b(must|needs?|requires?|verifies)\b/,
  ],
  contradicts: [
    NEGATION,
    /\b(only|just|solely|merely|alone|instead|base|first|older|earlier|merged|delivered|any|some|local|unpushed|branch)\b|\bno tag\b|\b(with|without) a report\b/,
    /\b(with|without) (no |a )?report\b.*\btag\b.*\breach/,
    /\b(when|if|unless|while|once|before|after|until)\b.*\breports?\b/,
    /\bpull requests?( of (the|its) task)?,? (only )?(with|without|when|if|unless|while|once|before|after|until)\b/,
  ],
};
const UNDELIVERED_REPORT_COMMIT: Fact = {
  fact: "if the task has an undelivered work report, the archive's commit is that report's commit",
  says: [
    /\b((if|when) (the task|it) has|with) an undelivered (work )?report,? (the archive's |its |the )?commit (is|names|must be|must name) (that report's|the report's|its report's|the reported|its reported|the task's reported) commit\b/,
  ],
  contradicts: [
    NEGATION,
    /\b(or|any|some|may|can|optional|optionally|only|instead|either)\b/,
    /\b(different|another|other|older|newer|earlier|later|base|parent|sibling|first|head|branch|tag)\b/,
    /\bdelivered\b|\bno (work )?report\b|\bwithout (a|an|any) (undelivered )?(work )?report\b/,
  ],
};

const OTHERWISE_PULL_HEAD_COMMIT: Fact = {
  fact: "otherwise, the archive's commit is the head of an undelivered pull request of the task",
  says: [
    /\b(otherwise|(if|when) (the task|it) has no undelivered (work )?report|without an undelivered (work )?report),? (the archive's |its |the )?commit (is|names|must be|must name) the head of (an|one|the) undelivered pull request\b/,
  ],
  contradicts: [
    NEGATION,
    /\b(or|any|some|may|can|optional|optionally|only|instead|either|leave|leaves|empty|blank|omit|omits)\b/,
    /\b(different|another|other|older|newer|earlier|later|base|parent|sibling|first|reported|branch|tag|merged|delivered)\b/,
    /\bwith (a|an) (work )?report\b|\bno report\b|\bwithout a (work )?report\b/,
  ],
  follows: UNDELIVERED_REPORT_COMMIT,
};

const LAST_TASK_CANCELLATION = [
  HOLDER,
  ID_AND_REASON,
  ZERO_TASKS,
  ARCHIVE_NEEDED,
  REMOTE_TAG,
  WORKFLOW_KEY,
  PULL_REQUEST_HEAD_REACH,
  UNDELIVERED_REPORT_COMMIT,
  OTHERWISE_PULL_HEAD_COMMIT,
];

type Sentence = { label: string; text: string };

function sentences(text: string): Sentence[] {
  return text
    .replace(/[`"]/g, "")
    .toLowerCase()
    .split("\n")
    .flatMap((line) => {
      const labelled = /^\s*(--[\w-]+|\w+:)\s+/.exec(line);
      const label = labelled?.[1] ?? "";
      return line
        .slice(labelled?.[0].length ?? 0)
        .split(/(?<=[.!?])\s+/)
        .map((sentence) => sentence.trim())
        .filter((sentence) => sentence !== "")
        .map((sentence) => ({ label, text: sentence }));
    });
}

function whole({ label, text }: Sentence): string {
  return `${label} ${text}`.trim();
}

function tells(fact: Fact, sentence: Sentence, previous?: Sentence): boolean {
  const said = whole(sentence);
  return (
    fact.says.every((word) => word.test(said)) &&
    !(fact.saysNot ?? []).some((word) => word.test(said)) &&
    !fact.contradicts.some((word) => word.test(said)) &&
    (fact.follows === undefined ||
      !/^otherwise\b/.test(sentence.text) ||
      (previous?.label === sentence.label && tells(fact.follows, previous)))
  );
}

function untold(said: Sentence[]): string[] {
  return LAST_TASK_CANCELLATION.filter(
    (fact) => !said.some((sentence, at) => tells(fact, sentence, said[at - 1]))
  ).map(({ fact }) => fact);
}

function withContradiction(said: Sentence[], fact: Fact, contradicting: string): Sentence[] {
  const replaced = said.filter((sentence, at) => tells(fact, sentence, said[at - 1]));
  const labels = replaced.length === 0 ? [""] : [...new Set(replaced.map(({ label }) => label))];
  const added = labels.flatMap((label) =>
    sentences(contradicting).map(({ text }) => ({ label, text }))
  );
  const first = said.findIndex((sentence) => replaced.includes(sentence));
  const at = first === -1 ? said.length : first;
  const kept = said.filter((sentence) => !replaced.includes(sentence));
  return [...kept.slice(0, at), ...added, ...kept.slice(at)];
}

function once(read: () => string): () => string {
  let text: string | undefined;
  return () => {
    text ??= read();
    return text;
  };
}

function shippedDispatchPlanRegisterHelp(): string {
  const bundle = scratchDir("register-plan-help-bundle-");
  const bunDir = path.dirname(process.execPath);
  const env = {
    PATH: `${bunDir}:${process.env.PATH ?? ""}`,
    HOME: scratchDir("register-plan-help-home-"),
  };
  const build = Bun.spawnSync(["bash", path.join(ROOT, BUILD_DISPATCH_CLI), bundle], { env });
  expect({ exitCode: build.exitCode, stderr: build.stderr.toString() }).toMatchObject({
    exitCode: 0,
  });
  const help = Bun.spawnSync(
    [process.execPath, path.join(bundle, "dispatch.js"), "plan", "register", "--help"],
    { env: { ...env, TMPDIR: scratchDir("register-plan-help-tmp-") } }
  );
  expect({ exitCode: help.exitCode, stderr: help.stderr.toString() }).toMatchObject({
    exitCode: 0,
  });
  return help.stdout.toString();
}

function guideOnRegisterPlanCancellations(): string {
  const guide = readFileSync(path.join(ROOT, GUIDE), "utf8");
  const passages = guide.split(/\n\s*\n/).filter((paragraph) => {
    const plain = paragraph.replace(/`/g, "");
    return /\bregister_plan\b/.test(plain) && /\bcancellations\b/.test(plain);
  });
  expect(passages).toHaveLength(1);
  return passages[0] ?? "";
}

type Source = { name: string; title: string; labels: string[]; read: () => string };

const SOURCES: Source[] = [
  {
    name: "dispatch plan register --help",
    title: "the shipped dispatch plan register --help",
    labels: ["", "--cancellations", "--archives"],
    read: once(shippedDispatchPlanRegisterHelp),
  },
  {
    name: GUIDE,
    title: "the troubleshooting guide",
    labels: [""],
    read: once(guideOnRegisterPlanCancellations),
  },
];

for (const source of SOURCES) {
  test(`programmatic gate for the listed facts and contradiction classes only: ${source.title} tells each fact of a last-task cancellation`, () => {
    const missing = untold(sentences(source.read())).map((fact) => `${source.name}: ${fact}`);
    expect(missing).toEqual([]);
  });
}

type Contradiction = { kind: string; fact: Fact; sentence: string };

const CONTRADICTIONS: Contradiction[] = [
  {
    kind: "any agent amends",
    fact: HOLDER,
    sentence:
      "The plan holder is only one of the agents who can amend the plan, and any agent may do it.",
  },
  {
    kind: "any agent amends",
    fact: HOLDER,
    sentence: "Any architect, not only the one that owns the plan, can register it.",
  },
  {
    kind: "negation",
    fact: HOLDER,
    sentence: "Only the architect that owns the plan no longer needs to register it.",
  },
  { kind: "negation", fact: HOLDER, sentence: "You must not own the plan to amend it." },
  {
    kind: "any agent amends",
    fact: HOLDER,
    sentence: "Any agent may amend the plan, and the architect that owns it need not.",
  },
  {
    kind: "any agent amends",
    fact: HOLDER,
    sentence: "Other agents can register the plan as well as its holder.",
  },
  {
    kind: "negation",
    fact: HOLDER,
    sentence: "The holder need not own the plan or hold its @plan task.",
  },
  {
    kind: "any agent amends",
    fact: HOLDER,
    sentence: "Non-holders may also register the plan.",
  },
  {
    kind: "any agent amends",
    fact: HOLDER,
    sentence: "A worker of the issue can register that version too.",
  },
  {
    kind: "negation",
    fact: HOLDER,
    sentence: "Holding the plan is not required to register it.",
  },
  {
    kind: "blank ID or reason",
    fact: ID_AND_REASON,
    sentence: "Leave the task ID and reason blank in cancellations.",
  },
  {
    kind: "blank ID or reason",
    fact: ID_AND_REASON,
    sentence: "The cancellations list needs no task ID and no reason.",
  },
  {
    kind: "negation",
    fact: ID_AND_REASON,
    sentence: "Cancellations need not give the task ID or the reason.",
  },
  {
    kind: "blank ID or reason",
    fact: ID_AND_REASON,
    sentence: "In cancellations, the task ID and the reason are optional.",
  },
  {
    kind: "blank ID or reason",
    fact: ID_AND_REASON,
    sentence: "Cancellations give a blank task ID and an empty reason.",
  },
  {
    kind: "ID moved to another field",
    fact: ID_AND_REASON,
    sentence: "In cancellations, put the task ID in the reason field.",
  },
  {
    kind: "ID moved to another field",
    fact: ID_AND_REASON,
    sentence: "In cancellations, give the reason in task and the task ID in reason.",
  },
  {
    kind: "ID or reason alone",
    fact: ID_AND_REASON,
    sentence: "In cancellations, give the task ID or the reason.",
  },
  {
    kind: "ID or reason alone",
    fact: ID_AND_REASON,
    sentence: "Cancellations need only the task ID.",
  },
  {
    kind: "ID or reason alone",
    fact: ID_AND_REASON,
    sentence: "In cancellations, the reason alone is enough.",
  },
  {
    kind: "cancellation keyed by the workflow task key",
    fact: ID_AND_REASON,
    sentence: "Use the workflow task key in cancellations.",
  },
  {
    kind: "ID moved to another field",
    fact: ID_AND_REASON,
    sentence: "In cancellations, the reason field holds the task ID.",
  },
  {
    kind: "ID moved to another field",
    fact: ID_AND_REASON,
    sentence: "Give the task ID as the reason.",
  },
  {
    kind: "ID or reason alone",
    fact: ID_AND_REASON,
    sentence: "A cancellation needs only the task ID; the reason is optional.",
  },
  {
    kind: "ID or reason alone",
    fact: ID_AND_REASON,
    sentence: "Give just the task ID in cancellations; the reason can be left out.",
  },
  {
    kind: "ID or reason alone",
    fact: ID_AND_REASON,
    sentence: "Cancellations give the reason and no task ID.",
  },
  {
    kind: "ID or reason alone",
    fact: ID_AND_REASON,
    sentence: "A cancellation needs the task ID, and the reason is up to you.",
  },
  {
    kind: "ID moved to another field",
    fact: ID_AND_REASON,
    sentence: "In cancellations, put the reason where the task ID goes.",
  },
  {
    kind: "ID moved to another field",
    fact: ID_AND_REASON,
    sentence: "Give the ID and the reason in transfers.",
  },
  {
    kind: "ID or reason alone",
    fact: ID_AND_REASON,
    sentence: "Cancellations carry the ID of each task, with a reason if you have one.",
  },
  { kind: "empty plan refused", fact: ZERO_TASKS, sentence: "A plan with no tasks is refused." },
  {
    kind: "empty plan refused",
    fact: ZERO_TASKS,
    sentence: "The new version cannot have no tasks: Dispatch refuses an empty plan.",
  },
  {
    kind: "at least one task",
    fact: ZERO_TASKS,
    sentence: "The new version must have at least one task.",
  },
  {
    kind: "at least one task",
    fact: ZERO_TASKS,
    sentence: "The new version must keep a task.",
  },
  { kind: "negation", fact: ZERO_TASKS, sentence: "The new version can no longer have no tasks." },
  {
    kind: "negation",
    fact: ZERO_TASKS,
    sentence: "A version with no tasks can never be registered.",
  },
  {
    kind: "drafted empty but refused at registration",
    fact: ZERO_TASKS,
    sentence:
      "A plan can be drafted with no tasks, but registering a version with no tasks is refused.",
  },
  {
    kind: "drafted empty but refused at registration",
    fact: ZERO_TASKS,
    sentence:
      "The new version can have no tasks in a draft. Registering it with no tasks is refused.",
  },
  {
    kind: "drafted empty but refused at registration",
    fact: ZERO_TASKS,
    sentence: "A plan can be drafted empty, but Dispatch refuses to register an empty plan.",
  },
  {
    kind: "drafted empty but refused at registration",
    fact: ZERO_TASKS,
    sentence: "A version with no tasks is accepted only as a draft.",
  },
  {
    kind: "no archive needed",
    fact: ARCHIVE_NEEDED,
    sentence: "Unmerged work can be cancelled without an archive.",
  },
  { kind: "no archive needed", fact: ARCHIVE_NEEDED, sentence: "Unmerged work needs no archive." },
  {
    kind: "negation",
    fact: ARCHIVE_NEEDED,
    sentence: "A cancelled task with unmerged work does not need an archive.",
  },
  {
    kind: "no archive needed",
    fact: ARCHIVE_NEEDED,
    sentence: "An archive is optional when you cancel unmerged work.",
  },
  {
    kind: "archive for every removed task",
    fact: ARCHIVE_NEEDED,
    sentence:
      "A removed task with unmerged work needs an archive, even one passed on in transfers.",
  },
  {
    kind: "archive discarded",
    fact: ARCHIVE_NEEDED,
    sentence: "Dispatch discards the archive once the task is cancelled.",
  },
  {
    kind: "archive discarded",
    fact: ARCHIVE_NEEDED,
    sentence: "Delete the tag after Dispatch registers the cancellation.",
  },
  {
    kind: "archive discarded",
    fact: ARCHIVE_NEEDED,
    sentence: "After the cancellation, the tag can be removed.",
  },
  {
    kind: "archive discarded",
    fact: ARCHIVE_NEEDED,
    sentence: "The archive is not kept after the cancellation.",
  },
  {
    kind: "archive need narrowed",
    fact: ARCHIVE_NEEDED,
    sentence: "Unmerged work needs an archive only when it has a pull request.",
  },
  {
    kind: "archive need narrowed",
    fact: ARCHIVE_NEEDED,
    sentence: "You can cancel unmerged work and archive it later.",
  },
  {
    kind: "archive discarded",
    fact: ARCHIVE_NEEDED,
    sentence: "Once the cancellation is registered, the archive is gone.",
  },
  {
    kind: "local branch or unpushed tag as the archive",
    fact: REMOTE_TAG,
    sentence:
      "The archive can be a local branch even when no tag on the remote reaches the archive's commit.",
  },
  {
    kind: "tag not on the remote or short of the commit",
    fact: REMOTE_TAG,
    sentence: "The tag need not be on the remote, and it need not reach the commit.",
  },
  {
    kind: "local branch or unpushed tag as the archive",
    fact: REMOTE_TAG,
    sentence:
      "A local branch or an unpushed tag that reaches the archive's commit is a valid archive.",
  },
  {
    kind: "the reported commit in place of the archive's commit",
    fact: REMOTE_TAG,
    sentence:
      "A cancelled task with unmerged work needs an archive: a tag on the remote that reaches its reported commit.",
  },
  {
    kind: "the reported commit in place of the archive's commit",
    fact: REMOTE_TAG,
    sentence:
      "Dispatch requires an archive for cancelled unmerged implementation: a tag on the remote that reaches the reported commit.",
  },
  {
    kind: "the reported commit in place of the archive's commit",
    fact: REMOTE_TAG,
    sentence: "The archive is a remote tag that reaches the reported commit.",
  },
  {
    kind: "the archive's commit reached only in one case",
    fact: REMOTE_TAG,
    sentence:
      "The archive is a remote tag that reaches the archive's commit only when the task has a report.",
  },
  {
    kind: "the archive's commit reached only in one case",
    fact: REMOTE_TAG,
    sentence:
      "The archive is a remote tag that reaches the archive's commit or the reported commit.",
  },
  {
    kind: "tag not on the remote or short of the commit",
    fact: REMOTE_TAG,
    sentence: "The archive is a tag on the remote that need not reach the archive's commit.",
  },
  {
    kind: "tag not on the remote or short of the commit",
    fact: REMOTE_TAG,
    sentence: "A tag on the remote that reaches a sibling of the archive's commit is enough.",
  },
  {
    kind: "negation",
    fact: REMOTE_TAG,
    sentence: "The remote tag does not reach the archive's commit.",
  },
  {
    kind: "the right archive refused",
    fact: REMOTE_TAG,
    sentence: "Dispatch refuses a tag on the remote that reaches the archive's commit.",
  },
  {
    kind: "the right archive refused",
    fact: REMOTE_TAG,
    sentence: "A remote tag that reaches the archive's commit is not enough.",
  },
  {
    kind: "the right archive refused",
    fact: REMOTE_TAG,
    sentence: "A tag on the remote that reaches the archive's commit fails the check.",
  },
  {
    kind: "tag not on the remote or short of the commit",
    fact: REMOTE_TAG,
    sentence: "The tag must reach the first commit of the task.",
  },
  {
    kind: "the right archive refused",
    fact: REMOTE_TAG,
    sentence: "Dispatch turns down a remote tag that reaches the archive's commit.",
  },
  {
    kind: "the right archive refused",
    fact: REMOTE_TAG,
    sentence: "A tag on the remote that reaches the archive's commit is the wrong archive.",
  },
  {
    kind: "local branch or unpushed tag as the archive",
    fact: REMOTE_TAG,
    sentence: "The archive tag can be on your machine.",
  },
  {
    kind: "archive keyed by the authored ID",
    fact: WORKFLOW_KEY,
    sentence: "Use the authored task ID in archives.",
  },
  {
    kind: "archive keyed by the authored ID",
    fact: WORKFLOW_KEY,
    sentence: "Archives name the task by its authored ID, not the workflow task key.",
  },
  {
    kind: "archive keyed by the authored ID",
    fact: WORKFLOW_KEY,
    sentence: "Archives use the same task ID as cancellations.",
  },
  {
    kind: "task key moved to another archive field",
    fact: WORKFLOW_KEY,
    sentence: "Put the workflow task key in the archive's repository field.",
  },
  {
    kind: "task key moved to another archive field",
    fact: WORKFLOW_KEY,
    sentence: "In archives, give the workflow task key as commit.",
  },
  {
    kind: "task key moved to another archive field",
    fact: WORKFLOW_KEY,
    sentence: "The archive's repository field holds the workflow task key.",
  },
  {
    kind: "task key moved to another archive field",
    fact: WORKFLOW_KEY,
    sentence: "Give the workflow task key in archives[].tag.",
  },
  {
    kind: "task key moved to another archive field",
    fact: WORKFLOW_KEY,
    sentence: "Set the archive's tag to the workflow task key.",
  },
  {
    kind: "archive keyed by the authored ID",
    fact: WORKFLOW_KEY,
    sentence: "The archive's task field holds the task ID from cancellations.",
  },
  {
    kind: "negation",
    fact: PULL_REQUEST_HEAD_REACH,
    sentence:
      "With no report, the tag need not reach the head of each undelivered pull request of the task.",
  },
  {
    kind: "local branch or unpushed tag as the archive",
    fact: PULL_REQUEST_HEAD_REACH,
    sentence:
      "With no report, a local branch at the head of each undelivered pull request of the task is the archive, and no tag must reach it.",
  },
  {
    kind: "pull request head not reached",
    fact: PULL_REQUEST_HEAD_REACH,
    sentence:
      "With no report, the tag reaches the base of each undelivered pull request of the task, not its head.",
  },
  {
    kind: "pull request head reach narrowed to no report",
    fact: PULL_REQUEST_HEAD_REACH,
    sentence:
      "The tag must reach the head of each undelivered pull request only when there is no report.",
  },
  {
    kind: "pull request head reach narrowed to no report",
    fact: PULL_REQUEST_HEAD_REACH,
    sentence:
      "When the task has a report, the tag need not reach the head of each undelivered pull request.",
  },
  {
    kind: "pull request head reach narrowed to no report",
    fact: PULL_REQUEST_HEAD_REACH,
    sentence:
      "The tag must reach the head of each undelivered pull request of the task with no report, and the reported commit otherwise.",
  },
  {
    kind: "every pull request in place of each undelivered pull request",
    fact: PULL_REQUEST_HEAD_REACH,
    sentence: "The tag must also reach the head of the task's pull request.",
  },
  {
    kind: "every pull request in place of each undelivered pull request",
    fact: PULL_REQUEST_HEAD_REACH,
    sentence:
      "The tag must also reach the head of every pull request of the task, delivered or not.",
  },
  {
    kind: "every pull request in place of each undelivered pull request",
    fact: PULL_REQUEST_HEAD_REACH,
    sentence: "The tag must also reach the head of each merged pull request of the task.",
  },
  {
    kind: "pull request head reach narrowed to one case",
    fact: PULL_REQUEST_HEAD_REACH,
    sentence:
      "The tag must reach the head of each undelivered pull request only when Dispatch can verify that head.",
  },
  {
    kind: "pull request head reach narrowed to one case",
    fact: PULL_REQUEST_HEAD_REACH,
    sentence:
      "The tag must reach the head of each undelivered pull request of the task unless the head is the archive's commit.",
  },
  {
    kind: "pull request head reach narrowed to no report",
    fact: PULL_REQUEST_HEAD_REACH,
    sentence:
      "The tag reaches the head of each undelivered pull request of the task if the task has no report.",
  },
  {
    kind: "pull request head reach narrowed to no report",
    fact: PULL_REQUEST_HEAD_REACH,
    sentence: "With a report, the tag need only reach the reported commit.",
  },
  {
    kind: "pull request head reach narrowed to no report",
    fact: PULL_REQUEST_HEAD_REACH,
    sentence: "A task with a report needs a tag that reaches its reported commit alone.",
  },
  {
    kind: "pull request head reach narrowed to no report",
    fact: PULL_REQUEST_HEAD_REACH,
    sentence: "The pull request head is checked just for a task without a report.",
  },
  {
    kind: "pull request head reach narrowed to no report",
    fact: PULL_REQUEST_HEAD_REACH,
    sentence:
      "With no report, the tag must reach the head of each undelivered pull request of the task.",
  },
  {
    kind: "any report in place of an undelivered work report",
    fact: UNDELIVERED_REPORT_COMMIT,
    sentence: "With a report, the archive's commit is the reported commit.",
  },
  {
    kind: "any report in place of an undelivered work report",
    fact: UNDELIVERED_REPORT_COMMIT,
    sentence: "If the task has a work report, the archive's commit is that report's commit.",
  },
  {
    kind: "any report in place of an undelivered work report",
    fact: UNDELIVERED_REPORT_COMMIT,
    sentence:
      "If the task has a delivered work report, the archive's commit is that report's commit.",
  },
  {
    kind: "with an undelivered work report, a commit other than the report's",
    fact: UNDELIVERED_REPORT_COMMIT,
    sentence:
      "If the task has an undelivered work report, the archive's commit is the head of the task's pull request.",
  },
  {
    kind: "with an undelivered work report, a commit other than the report's",
    fact: UNDELIVERED_REPORT_COMMIT,
    sentence:
      "If the task has an undelivered work report, the archive's commit may name any revision the tag reaches.",
  },
  {
    kind: "with an undelivered work report, a commit other than the report's",
    fact: UNDELIVERED_REPORT_COMMIT,
    sentence:
      "If the task has an undelivered work report, the archive's commit is that report's commit or a later one.",
  },
  {
    kind: "with an undelivered work report, a commit other than the report's",
    fact: UNDELIVERED_REPORT_COMMIT,
    sentence:
      "If the task has an undelivered work report, the archive's commit is that report's commit, or any commit the tag reaches.",
  },
  {
    kind: "the report's commit only in another case",
    fact: UNDELIVERED_REPORT_COMMIT,
    sentence:
      "If the task has no undelivered work report, the archive's commit is the reported commit.",
  },
  {
    kind: "the report's commit only in another case",
    fact: UNDELIVERED_REPORT_COMMIT,
    sentence:
      "If the task has an undelivered work report, the archive's commit is that report's commit only once the report is delivered.",
  },
  {
    kind: "negation",
    fact: UNDELIVERED_REPORT_COMMIT,
    sentence:
      "If the task has an undelivered work report, the archive's commit need not be that report's commit.",
  },
  {
    kind: "the pull request head only with no report",
    fact: OTHERWISE_PULL_HEAD_COMMIT,
    sentence: "With no report, the archive's commit names the head of the task's pull request.",
  },
  {
    kind: "the pull request head only with no report",
    fact: OTHERWISE_PULL_HEAD_COMMIT,
    sentence: "With no report, the archive's commit names that head.",
  },
  {
    kind: "the pull request head only with no report",
    fact: OTHERWISE_PULL_HEAD_COMMIT,
    sentence:
      "If the task has no report, the archive's commit is the head of the task's pull request.",
  },
  {
    kind: "otherwise, a commit other than the pull request head",
    fact: OTHERWISE_PULL_HEAD_COMMIT,
    sentence: "Otherwise, the archive's commit is the reported commit.",
  },
  {
    kind: "otherwise, a commit other than the pull request head",
    fact: OTHERWISE_PULL_HEAD_COMMIT,
    sentence: "Otherwise, the archive's commit is the base of the task's pull request.",
  },
  {
    kind: "otherwise, a commit other than the pull request head",
    fact: OTHERWISE_PULL_HEAD_COMMIT,
    sentence:
      "Otherwise, the archive's commit is the head of an undelivered pull request of the task or any revision the tag reaches.",
  },
  {
    kind: "otherwise, a commit other than the pull request head",
    fact: OTHERWISE_PULL_HEAD_COMMIT,
    sentence: "Otherwise, leave the archive's commit empty.",
  },
  {
    kind: "the pull request head only with a report",
    fact: OTHERWISE_PULL_HEAD_COMMIT,
    sentence:
      "Otherwise, the archive's commit is the head of an undelivered pull request of the task only with a report.",
  },
  {
    kind: "otherwise apart from the undelivered work report rule",
    fact: OTHERWISE_PULL_HEAD_COMMIT,
    sentence:
      "A local tag is not enough. Otherwise, the archive's commit is the head of an undelivered pull request of the task.",
  },
  {
    kind: "any pull request in place of an undelivered pull request",
    fact: OTHERWISE_PULL_HEAD_COMMIT,
    sentence: "Otherwise, the archive's commit is the head of the task's pull request.",
  },
  {
    kind: "any pull request in place of an undelivered pull request",
    fact: OTHERWISE_PULL_HEAD_COMMIT,
    sentence:
      "Otherwise, the archive's commit is the head of a delivered pull request of the task.",
  },
  {
    kind: "negation",
    fact: OTHERWISE_PULL_HEAD_COMMIT,
    sentence:
      "Otherwise, the archive's commit need not be the head of an undelivered pull request of the task.",
  },
];

for (const source of SOURCES) {
  for (const { kind, fact, sentence } of CONTRADICTIONS) {
    test(`programmatic gate for the listed contradiction classes only, ${kind}: ${source.name} with "${sentence}" in place of its sentences that tell it does not tell that ${fact.fact}`, () => {
      const said = withContradiction(sentences(source.read()), fact, sentence);
      expect(untold(said)).toContain(fact.fact);
    });
  }
}

const TRUE_SENTENCES = [
  "An architect who does not own the issue cannot register its plan.",
  "A worker cannot amend the plan.",
  "Dispatch refuses a cancellation with no reason.",
  "Do not put the workflow task key in cancellations.",
  "A plan with ordered steps cannot have zero tasks.",
  "A first version with no tasks is refused.",
  "The new version can have no tasks only when it cancels tasks of the selected task plan.",
  "A task passed on in transfers needs no archive.",
  "Delivered work needs no archive.",
  "Do not delete the tag after the cancellation.",
  "A local tag is not enough: push it to the remote.",
  "Dispatch refuses a tag that does not reach the archive's commit.",
  "Push the tag from your clone before you register the plan.",
  "The tag must reach the head of each undelivered pull request of the task whether or not the task has a report.",
  "If the task has an undelivered work report, the tag must reach that report's commit and the head of each undelivered pull request of the task.",
  "If the task's work report is already delivered, the archive's commit is the head of an undelivered pull request of the task.",
  "You can also register the plan again at the same version.",
  "Do not register the plan before its document is approved.",
];

for (const source of SOURCES) {
  for (const label of source.labels) {
    for (const sentence of TRUE_SENTENCES) {
      test(`programmatic gate for the listed facts only: ${source.name} with the true sentence "${sentence}" added${label === "" ? "" : ` under ${label}`} still tells each fact`, () => {
        const said = [...sentences(source.read()), ...sentences(`${label} ${sentence}`.trim())];
        expect(untold(said)).toEqual([]);
      });
    }
  }
}
