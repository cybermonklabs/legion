// display-read-census.ts - every stored text of production Dispatch, read by Go's display read
// and by the browser's own engine, each reading put in a class.
//
// The pull request this serves moves the reading of stored markdown out of the browser: Go reads
// a stored text for display (pmdoc.ReadForDisplay) and the server sends that tree to a request
// holding `Dispatch-Trees: 1`. The question the census answers is whether that reading says what
// the browser's reading said, over every text Dispatch holds, and above all whether Go's reading
// ever drops text the browser showed.
//
// The recipe is INFRA-172's, recorded in docs/solutions/envoy/a-change-to-how-dispatch-reads-
// stored-markdown-censuses-every-stored-version-and-rewrites-the-hits-before-the-merge-INFRA-172.md:
// a version is read with `GET /api/v1/artifacts/{id}/versions/{n}`, never `/text`, which renders
// the live tree again; each project's issues come from one unpaged `GET /api/v1/issues?project=`,
// because offset paging repeats and skips issues while others write; a network failure or an
// outage (`outage`: a 5xx, a 408 or a 429) is retried; the corpus lives under $TMPDIR and is never
// committed.
//
// ## The two readers
//
// Both readings come from the readers themselves, through the pmdoc differential's own two
// harnesses, so the census never reimplements either:
//
//   - the browser's, `gen/differential.ts`, which runs the fork's headless engine: `--read-only`
//     is the read-only engine, what a reader is shown, and the plain run is the editing engine;
//   - Go's, the `TestDifferentialDump` of `packages/envoy/internal/dispatch/pmdoc`, which dumps
//     `ReadForDisplay(md, DisplayLatest)` and `ReadForDisplay(md, DisplayVersion)` with the block
//     ids dropped (differential_test.go, differential_display_test.go).
//
// A stored text that is shown as it stands now is held to the read-only engine in `DisplayLatest`,
// and a past document version to the editing engine in `DisplayVersion`: the pairing the
// cross-reader gates of `TestDifferentialCompare` hold the head to.
//
// ## The classes
//
// Every text falls in exactly one class. Two trees are compared with the block ids ignored, as the
// differential compares them: a node is its type, its text, its attributes (the block id dropped,
// an attribute whose value is null counting as absent) and its marks (ordered by type and
// attributes, as pmdoc.FromJSON sorts them); a table's short body rows are first padded to the
// header's width, the canonicalisation Parse does and the engine does not. A reading's *visible
// text* is what a reader is shown of it: the text content of the DOM the browser's schema draws of
// the tree in a happy-dom document, as the proof editor's `readDocument` draws a document
// (packages/proof-editor/src/document-reading.ts), each image drawn as its alt in its place, since
// Dispatch shows a picture's alt as its caption beside it. A walk over the `text` nodes would miss
// what the schema draws from an attribute: an `html` node's value, a footnote reference's label.
// A reading's *targets* are, in document order, each link mark's `href` with the visible text of
// the run it covers and where that run starts in the visible text, and each image's `src` with its
// alt and where that alt starts.
//
//   - **the two agree** - the two trees are the same tree.
//   - **format differs** - the trees differ, the visible text is the same character for character
//     and so are the targets: the same words with the same links and pictures, drawn as other
//     blocks or marks.
//   - **a target differs** - the visible text is the same and the targets are not: the reader is
//     sent elsewhere, or by other characters, or shown another picture, though every character is
//     the same. This class must be empty too.
//   - **the browser lost text** - the browser's visible text is Go's with characters deleted (a
//     proper subsequence of it): Go shows everything the browser showed and more. A directive the
//     browser's tokenizer swallows and the display read draws as its literal fence lines lands
//     here.
//   - **Go loses text** - Go's visible text is the browser's with characters deleted: the reader
//     is shown less than the browser showed them. This class must be empty; a text in it is a
//     defect of the pull request.
//   - **the text differs both ways** - neither visible text is a subsequence of the other, so each
//     reader holds text the other does not. A Go loss hides here too, which is why it is reported
//     beside "Go loses text" and must be empty as well.
//   - **the browser cannot read it** - the engine threw on the text, or gave a tree its own schema
//     cannot hold. There is nothing to hold Go to; the throw is the browser's own.
//   - **Go cannot read it** - the display read gave no tree Go's own schema holds, or one the
//     browser's schema cannot hold, so no reader is shown it. ReadForDisplay never refuses, so this
//     stands for a tree `Node.JSON` would not write, or one the browser has no node for, and is a
//     defect too.
//
// A *group* is where the text is stored: a comment's body and an issue message's body, each now or
// before an edit; an ask's question and an option's label or description, each now or before an
// edit; an answer's text, the current one or an earlier one; a resolution's reason; a document's
// approval reason, and every review's reason; an architecture component's prose; an issue's
// reason for touching no component; a priority's description; a check result's observed text; a
// string of a handoff's body; a document's head, its newest version as a reader is shown it now;
// or a document version.
//
// ## What it reads
//
// A unit is one read of one list or one item (every page of it, where it pages). The units run in
// passes, each planned from what the units before it recorded:
//
//   - each project's issues (`project-issues/<KEY>`, which also give each issue's own reason for
//     touching no component), its components' prose (`project-architecture/<KEY>`) and its
//     documents (`project-artifacts/<KEY>`: each approval's reason, every version, and which
//     documents belong to no issue, which were given a review and which issues hold a Verification
//     document); and once a run, every priority's description (`priorities`);
//   - each issue's comments, messages, asks, documents and handoffs' bodies
//     (`issue-comments/<KEY>`, `issue-messages/<KEY>`, `issue-asks/<KEY>`, `issue-artifacts/<KEY>`,
//     `issue-handoffs/<KEY>`); each project document of no issue's comments and asks, which no
//     issue's list holds (`artifact-comments/<id>`, `artifact-asks/<id>`); and the observed text
//     of every check result of each issue holding a Verification document (`issue-results/<KEY>`),
//     read at a cut a minute back, where the route reads nothing from GitHub and writes nothing;
//   - each listed ask's earlier wordings and every answer but its current one (`ask-history/<id>`),
//     every body an edit replaced of each listed comment and message an edit changed
//     (`comment-history/<id>`, `message-history/<id>`), and every review's reason of each document
//     given a review (`artifact-reviews/<id>`), the earlier ones its approval no longer shows;
//   - every version of every document a list named (`version/<id>/<n>`), the newest of each read
//     once more as the document's head (`head/<id>`), which a reader is shown in the latest mode.
//
// DISPLAY_TREE_FIELDS maps every display tree the server's answers carry to the group that reads
// the stored text it is drawn from, or names why the census reads none: a broadcast's body, which
// only the person scope lists; a tree drawn from no stored text, such as a search hit's snippet; a
// copy or a cut of a text the census reads at its source, such as an event's texts; or a field that
// is no display tree. A deleted post's earlier bodies are outside the census too: the history read
// answers each of them empty.
//
// ## Running it
//
//   bun scripts/dispatch/display-read-census.ts                   # read, then class and report
//   bun scripts/dispatch/display-read-census.ts --json            # the same run as one object
//   bun scripts/dispatch/display-read-census.ts --fetch-only      # read production, then stop
//   bun scripts/dispatch/display-read-census.ts --no-fetch        # class the corpus already read
//   bun scripts/dispatch/display-read-census.ts --check-no-stored-text FILE...
//
// `--project KEY`, repeatable, reads those projects alone; `--work DIR` is the scratch directory
// (`$TMPDIR/display-read-census` by default) and `--corpus FILE` the corpus (`corpus.jsonl` in it);
// `--rate N` sends fewer than 5 requests a second.
//
// The corpus doubles as the resume file: each unit is appended as one JSONL line as it lands, and
// a pass that dies after an hour reads again only what it has not read. A unit is done once its
// newest line holds no `error`. A unit the server would not answer is recorded with its error and
// stays to be read, so the next run over the same corpus reads it again; `--fetch-only` exits 1
// and prints `census: <n> units failed` while any unit's newest line failed, and exits 0 once none
// has. INFRA-172's first pass lost 689 requests to an outage and was discarded; this one continues.
//
// A line holds its unit's texts gzipped, as base64 in `texts_gz`, and every other field as plain
// JSON, so `jq -c '{unit, failed: has("error")}'` reads the file as it stands: every version of
// every document is tens of gigabytes of markdown, more than the volume the corpus is written on
// holds. A line written before the texts were gzipped holds them plain, in `texts`, and still
// reads. `corpusLine` writes a line and `corpusRecords` reads one of either form; nothing else
// reads a line's texts.
import {
  appendFileSync,
  closeSync,
  mkdirSync,
  openSync,
  readFileSync,
  readSync,
  rmSync,
  writeSync,
} from "node:fs";
import { dirname, join } from "node:path";
import { StringDecoder } from "node:string_decoder";
import { parseArgs } from "node:util";
import { Window } from "happy-dom";
import { DOMSerializer, type Node as ProseMirrorNode } from "prosemirror-model";
import {
  HANDOFF_BODIES_MAX_IDS,
  POST_HISTORY_PAGE_LIMIT,
} from "../../packages/contracts/src/dispatch-api-constants";
import { outage } from "../../packages/contracts/src/http-status";
import blockManifest from "../../packages/envoy/internal/dispatch/pmdoc/schema/blocks.json" with {
  type: "json",
};
import type { ActiveDispatchConfig } from "../../packages/envoy-client/src/dispatch-config";
import { DISPATCH_TOOL_DEADLINE_MS } from "../../packages/envoy-client/src/dispatch-http";
import {
  sessionConfigFile,
  sessionDispatchSettings,
} from "../../packages/envoy-client/src/session-settings";
import { documentFromJSON } from "../../packages/proof-editor/src/document-json";
import {
  type BlockSchema,
  createHeadlessProof,
} from "../../packages/proof-editor/src/lib-headless";

/** The repository this script stands in, whose pmdoc harnesses it runs. */
const REPO = join(import.meta.dir, "..", "..");
/** The browser's reader, and Go's: the differential's own two harnesses. */
const ENGINE_READER = join(REPO, "packages/envoy/internal/dispatch/pmdoc/gen/differential.ts");
const GO_MODULE = join(REPO, "packages/envoy");
const GO_PACKAGE = "./internal/dispatch/pmdoc";
/** At most this many requests a second leave the census, however many are in flight. */
const DEFAULT_RATE = 5;
/** Requests in flight at once: enough to keep the rate up over a slow answer, no more. */
const IN_FLIGHT = 8;
/** A network failure or an outage is tried this many times before the unit is recorded as failed. */
const ATTEMPTS = 5;
/** The shortest stored paragraph `--check-no-stored-text` judges, in normalised characters: a
 * shorter one ("Done.", "Approve") says nothing about where a file's words came from. */
export const MIN_STORED_PARAGRAPH = 64;

export const GROUPS = [
  "comment",
  "message",
  "ask-question",
  "ask-option-label",
  "ask-option-description",
  "ask-answer",
  "ask-resolution",
  "approval-reason",
  "review-reason",
  "component-prose",
  "components-reason",
  "priority-description",
  "result-observed",
  "handoff-field",
  "document-head",
  "document-version",
] as const;

export type Group = (typeof GROUPS)[number];

export const CLASSES = [
  "the two agree",
  "format differs",
  "a target differs",
  "the browser lost text",
  "Go loses text",
  "the text differs both ways",
  "the browser cannot read it",
  "Go cannot read it",
] as const;

export type TextClass = (typeof CLASSES)[number];

/** A past document version is held to the editing engine in the version mode; every other stored
 * text, a document's head among them, to the read-only engine in the latest mode. */
export function readingMode(group: Group): "latest" | "version" {
  return group === "document-version" ? "version" : "latest";
}

/** Why the census reads no stored text of a display tree the server's answers carry. */
export const BOUNDARIES = [
  /** The text is listed only under the person scope, which a role's credential does not hold. */
  "person scope",
  /** The server draws the tree from a text it makes on the read, which nothing stores. */
  "no stored text",
  /** The tree is drawn from a copy or a cut of a stored text the census reads where it is stored. */
  "a copy of a source the census reads",
  /** The property matches the inventory's pattern and holds no tree at all. */
  "not a display tree",
] as const;

export type Boundary = (typeof BOUNDARIES)[number];

/** Where one display tree stands in the census: the group that reads the stored text the server
 * draws it from, or the boundary it stands outside; each with where the server takes it from. */
export type DisplayTreeField =
  | { readonly group: Group; readonly source: string }
  | { readonly boundary: Boundary; readonly source: string };

/**
 * Every (schema, property) pair of the server's committed OpenAPI document,
 * packages/contracts/schemas/dispatch-openapi.json, whose property matches `(^|_)trees?$`, each
 * placed by the server code that fills it. The census test fails on a pair this table does not
 * map and on a pair the document no longer holds, so a display tree the server gains is placed
 * here before the census is run again.
 */
export const DISPLAY_TREE_FIELDS: Readonly<Record<string, DisplayTreeField>> = {
  "AcceptSuggestionResponse.body_tree": {
    group: "comment",
    source: "the accepted suggestion's comment (acceptedComment embeds shapedComment)",
  },
  "ArchitectureComponentRead.prose_tree": {
    group: "component-prose",
    source: "a component's prose, GET /api/v1/projects/{key}/architecture",
  },
  "ArchitectureTreeNoneRead.reason_tree": {
    group: "components-reason",
    source: "a Not architectural row's reason: its issue's components.reason, in the issue list",
  },
  "ArtifactApprovalWithTrees.reason_tree": {
    group: "approval-reason",
    source: "the reason the document's latest review gave, on each document list",
  },
  "ArtifactReviewRead.reason_tree": {
    group: "review-reason",
    source: "every review's reason, GET /api/v1/artifacts/{id}/reviews",
  },
  "ArtifactText.markdown_tree": {
    group: "document-head",
    source:
      "a document's head, drawn in the latest mode (artifactText): its newest version's stored " +
      "markdown, read as `head/<id>` beside that version; an unsettled head is typing no version " +
      "holds yet",
  },
  "ArtifactVersionText.markdown_tree": {
    group: "document-version",
    source: "a version's stored markdown, GET /api/v1/artifacts/{id}/versions/{n}",
  },
  "AskAnswerWithTrees.selected_trees": {
    boundary: "a copy of a source the census reads",
    source:
      "each label an answer chose: the whole label of an option the ask held when it was answered " +
      "(registerChosenLabels), now or before an edit",
  },
  "AskAnswerWithTrees.text_tree": {
    group: "ask-answer",
    source:
      "an answer's text: the current one on each ask list, the earlier ones in GET /api/v1/asks/{id}",
  },
  "AskEditPreviousWithTrees.question_tree": {
    group: "ask-question",
    source: "the question an edit replaced, GET /api/v1/asks/{id}'s edits",
  },
  "AskOptionWithTrees.description_tree": {
    group: "ask-option-description",
    source:
      "an option's description: on each ask list, and before an edit in GET /api/v1/asks/{id}",
  },
  "AskOptionWithTrees.label_tree": {
    group: "ask-option-label",
    source: "an option's label: on each ask list, and before an edit in GET /api/v1/asks/{id}",
  },
  "AskResolutionWithTrees.reason_tree": {
    group: "ask-resolution",
    source: "why an ask needs no answer, on each ask list",
  },
  "AskThreadRow.question_tree": {
    group: "ask-question",
    source: "a thread page's ask (askThreadRow embeds shapedAsk): the ask's own question",
  },
  "AskWithTrees.question_tree": {
    group: "ask-question",
    source: "an ask's question, on each ask list",
  },
  "BlockPinRead.text_tree": {
    boundary: "a copy of a source the census reads",
    source: "the text a pinned version held of a block: a cut of that version, a post or an ask",
  },
  "BroadcastCreated.body_tree": {
    boundary: "person scope",
    source: "a broadcast's body, stored with no issue key and listed under the person scope alone",
  },
  "BroadcastRead.body_tree": {
    boundary: "person scope",
    source: "a broadcast's body, stored with no issue key and listed under the person scope alone",
  },
  "BroadcastSummary.body_tree": {
    boundary: "person scope",
    source: "a broadcast's body, stored with no issue key and listed under the person scope alone",
  },
  "CheckBlock.text_tree": {
    boundary: "a copy of a source the census reads",
    source: "a check block's content, cut from the Verification document's version",
  },
  "CheckResult.observed_tree": {
    group: "result-observed",
    source: "a check result's observed text, GET /api/v1/issues/{key}/results",
  },
  "CommentWithTrees.body_tree": {
    group: "comment",
    source:
      "a comment's body, on an issue's or a document's comment list; its earlier bodies, GET " +
      "/api/v1/comments/{id}/history",
  },
  "CommentWriteResponse.body_tree": {
    group: "comment",
    source: "a comment write's answer (commentWriteResponse embeds shapedComment)",
  },
  "Decision.text_tree": {
    boundary: "a copy of a source the census reads",
    source: "a decision's blocks, cut from the decisions document's version",
  },
  "Event.trees": {
    boundary: "a copy of a source the census reads",
    source:
      "an event payload's copy of a comment's, a suggestion's or a message's body or of an ask's " +
      "texts (event_trees.go), which differs from its source only by the cut at 32,000 UTF-16 units",
  },
  "GraphExcerptWithTrees.text_tree": {
    boundary: "a copy of a source the census reads",
    source: "an edge's excerpt: the head of a block's or an item's text, or a name",
  },
  "GraphNodeRead.text_tree": {
    boundary: "a copy of a source the census reads",
    source: "a reference read's node: a block's whole current text, cut from its document or post",
  },
  "Handoff.field_trees": {
    group: "handoff-field",
    source: "each string of a handoff's body (shapeHandoffBody)",
  },
  "HandoffBody.field_trees": {
    group: "handoff-field",
    source: "each string of a handoff's body, GET /api/v1/issues/{key}/handoffs/bodies",
  },
  "InboxRow.question_tree": {
    group: "ask-question",
    source: "an Inbox row's ask (inboxAsk embeds shapedAsk): the ask's own question",
  },
  "IssueAskRow.question_tree": {
    group: "ask-question",
    source: "a row of an issue's ask list (issueAskRow embeds shapedAsk)",
  },
  "IssueDetails.components_reason_tree": {
    group: "components-reason",
    source: "the issue's components.reason, in the issue list",
  },
  "IssueOpenAsk.question_tree": {
    group: "ask-question",
    source: "an issue's open ask (issueOpenAsk embeds shapedAsk)",
  },
  "LegionBoardCard.tree": {
    boundary: "not a display tree",
    source: "the name of the card's Legion tree, a string (legion_board.go)",
  },
  "LegionBoardHeader.trees": {
    boundary: "not a display tree",
    source: "how many Legion trees the board holds, an integer (legion_board.go)",
  },
  "MessageReplyResult.body_tree": {
    group: "message",
    source: "a message write's answer (replyRead embeds shapedMessage)",
  },
  "MessageWithTrees.body_tree": {
    group: "message",
    source:
      "an issue message's body, GET /api/v1/issues/{key}/messages; its earlier bodies, GET " +
      "/api/v1/messages/{id}/history",
  },
  "MyAnswerReply.body_tree": {
    group: "comment",
    source: "a reply on an ask, which is a comment on its issue's or its document's comment list",
  },
  "MyAnswerRow.question_tree": {
    group: "ask-question",
    source: "the question of the ask answered: the ask's own question (answers.go)",
  },
  "MyReplyRow.subject_tree": {
    boundary: "a copy of a source the census reads",
    source: "an Inbox thread's subject: its root post's first line (refs.FirstLine)",
  },
  "Priority.description_tree": {
    group: "priority-description",
    source: "a priority's description, GET /api/v1/priorities",
  },
  "PriorityRow.description_tree": {
    group: "priority-description",
    source: "a priority's description, GET /api/v1/priorities",
  },
  "ReferenceLink.name_tree": {
    boundary: "a copy of a source the census reads",
    source:
      "the head of a comment's, an ask's or a message's text as the graph read cuts it; a " +
      "document's name or an issue's title is drawn as its characters, not from this tree",
  },
  "ReferenceTarget.text_tree": {
    boundary: "a copy of a source the census reads",
    source: "a reference's block text, cut from its document, post or ask",
  },
  "ReplyBlockWithTrees.text_tree": {
    boundary: "a copy of a source the census reads",
    source: "the excerpt a reply stored of the block it answers",
  },
  "RequirementCoverage.text_tree": {
    boundary: "a copy of a source the census reads",
    source: "a requirement block's content, cut from the spec's version",
  },
  "SearchResult.snippet_tree": {
    boundary: "no stored text",
    source: "a search hit's snippet, drawn with its match marked (pmdoc.DisplaySnippetJSON)",
  },
};

type DispatchConfig = Pick<ActiveDispatchConfig, "url" | "credential">;

/** One stored text, as the corpus holds it. */
export interface StoredText {
  /** Unique over the run, and the key the readers' outputs are joined on. */
  readonly id: string;
  readonly group: Group;
  readonly markdown: string;
}

/** One version of one document, named by a list the census already read. */
interface VersionRef {
  readonly artifact: string;
  readonly number: number;
}

/** One unit of reading: what it found, so a resumed pass needs none of its requests again. */
export interface UnitRecord {
  readonly unit: string;
  readonly texts: readonly StoredText[];
  /** The issue keys a project's issue list gave. */
  readonly issues?: readonly string[];
  /** The versions a document list named. */
  readonly versions?: readonly VersionRef[];
  /** The documents a project's document list named that belong to no issue, whose comments and
   * asks no issue's list holds. */
  readonly unlinked?: readonly string[];
  /** The documents a document list named that were given a review. */
  readonly reviewed?: readonly string[];
  /** The issues a project's document list named as holding a Verification document. */
  readonly verified?: readonly string[];
  /** The asks an ask list gave. */
  readonly asks?: readonly string[];
  /** The comments and the messages a list gave that an edit changed. */
  readonly editedComments?: readonly string[];
  readonly editedMessages?: readonly string[];
  /** Why the unit holds nothing, for a unit the server would not answer. */
  readonly error?: string;
  /** Requests the unit spent, failed attempts included. */
  readonly requests: number;
  /** When the unit landed, and how long it took, so a report covers a run resumed from a pass
   * that died an hour in rather than only the part this process read. */
  readonly at: number;
  readonly ms: number;
}

/** A ProseMirror node, as both readers write one. */
export interface PmNode {
  readonly type: string;
  readonly text?: string;
  readonly attrs?: Record<string, unknown>;
  readonly marks?: readonly PmMark[];
  readonly content?: readonly PmNode[];
}

export interface PmMark {
  readonly type: string;
  readonly attrs?: Record<string, unknown>;
}

/** What the two readers made of one text. A null tree with no message is a reading neither reader
 * was asked for. */
export interface TextReading {
  /** Go's display read, in the mode the text's group takes. */
  readonly go: PmNode | null;
  /** The browser's reading, from the engine the text's group takes. */
  readonly browser: PmNode | null;
  /** The engine's own throw, when it threw. */
  readonly browserError?: string;
}

/** One stored text, where it is stored and the class the census puts it in. */
export interface ClassedText {
  readonly id: string;
  readonly group: Group;
  readonly class: TextClass;
}

/** One class's count, and how it splits by group. */
export interface ClassCount {
  readonly class: TextClass;
  readonly texts: number;
  readonly groups: Readonly<Partial<Record<Group, number>>>;
}

/** Every number one run counts, as both output modes print them. */
export interface CensusReport {
  readonly texts: number;
  readonly requests: number;
  /** Wall-clock seconds spent reading production, over every pass the corpus holds. */
  readonly readSeconds: number;
  /** Wall-clock seconds spent running the two readers and classing what they read. */
  readonly classSeconds: number;
  readonly failedUnits: number;
  readonly classes: readonly ClassCount[];
  readonly groups: readonly { group: Group; texts: number }[];
  /** The id of every text in a class that must be empty, so each can be read again by hand. */
  readonly defects: readonly ClassedText[];
}

interface RunOptions {
  readonly json: boolean;
  readonly fetch: boolean;
  /** Read production and stop, leaving the classing to a later `--no-fetch` run over the corpus:
   * a pass takes hours, and nothing of the comparison should be able to lose it. */
  readonly fetchOnly: boolean;
  readonly projects: readonly string[];
  readonly corpus: string;
  readonly work: string;
  readonly rate: number;
  readonly checkFiles: readonly string[];
}

// --- the stored texts of one answer -------------------------------------------------------

/** A text the census reads, left out when it is empty: an empty text has no tree to compare. */
function text(id: string, group: Group, markdown: unknown): StoredText[] {
  return typeof markdown === "string" && markdown !== "" ? [{ id, group, markdown }] : [];
}

/** A comment or a message, as a list gives it. */
interface ApiComment {
  readonly id: string;
  readonly body?: string;
  /** When an edit last changed the post, absent or null on a post never edited. */
  readonly edited_at?: string | null;
}

interface ApiMessageThread {
  readonly message?: ApiComment;
  readonly replies?: readonly ApiComment[];
}

interface ApiAskOption {
  /** Absent or null on an option an edit replaced before options carried ids. */
  readonly id?: string | null;
  readonly label?: string;
  readonly description?: string;
}

interface ApiAskAnswer {
  readonly text?: string | null;
  readonly at?: string;
}

interface ApiAsk {
  readonly id: string;
  readonly question?: string;
  readonly options?: readonly ApiAskOption[] | null;
  readonly answer?: ApiAskAnswer | null;
  readonly resolution?: { reason?: string } | null;
}

/** GET /api/v1/asks/{id}: the ask, the content each edit replaced and every answer it was
 * given, each list oldest first. */
interface ApiAskRead {
  readonly ask?: ApiAsk | null;
  readonly edits?:
    | readonly {
        readonly previous?: {
          readonly question?: string;
          readonly options?: readonly ApiAskOption[] | null;
        };
      }[]
    | null;
  readonly answers?: readonly ApiAskAnswer[] | null;
}

interface ApiArtifact {
  readonly id: string;
  /** Null on a project's document that belongs to no issue. */
  readonly issue_key?: string | null;
  /** `doc` is the markdown document; a `file` or an `image` holds bytes no reader parses, and
   * its version route answers those bytes rather than JSON. */
  readonly kind?: string;
  /** `verification` on the document an issue created as verification.md. */
  readonly role?: string;
  readonly versions?: readonly { number: number }[] | null;
  /** A document's approval; `at` is when its latest review was given, null on a document never
   * given one. */
  readonly approval?: { reason?: string | null; at?: string | null } | null;
}

interface ApiIssue {
  readonly key: string;
  readonly components?: {
    readonly mode?: string;
    readonly reason?: string | null;
    readonly inherited_from?: string | null;
  } | null;
}

interface ApiComponentTree {
  readonly components?: readonly { id?: string; prose?: string }[] | null;
}

/** A page of GET /api/v1/comments/{id}/history or /messages/{id}/history: the bodies edits
 * replaced, newest first. */
interface ApiPostHistory {
  readonly entries?: readonly { readonly body?: string; readonly edited_at: string }[] | null;
}

/** GET /api/v1/issues/{key}/results: the Verification document's checks, each with the results
 * recorded against it. */
interface ApiIssueChecks {
  readonly checks?:
    | readonly { readonly results?: readonly { id: string; observed?: string }[] | null }[]
    | null;
}

/** GET /api/v1/issues/{key}/handoffs/bodies: the bodies of the ids asked, in the order asked, and
 * the ids it left for a later request. */
interface ApiHandoffBodies {
  readonly bodies?: readonly { readonly id: string; readonly body?: string | null }[] | null;
  readonly left?: readonly string[] | null;
}

export function commentTexts(comments: readonly ApiComment[]): StoredText[] {
  return comments.flatMap((comment) => text(`comment/${comment.id}`, "comment", comment.body));
}

/** The ids of the posts an edit changed, whose earlier bodies a history unit reads. */
function editedPosts(posts: readonly ApiComment[]): string[] {
  return posts.filter((post) => typeof post.edited_at === "string").map((post) => post.id);
}

function threadMessages(threads: readonly ApiMessageThread[]): ApiComment[] {
  return threads.flatMap((thread) =>
    [thread.message, ...(thread.replies ?? [])].filter((message) => message !== undefined)
  );
}

export function messageTexts(threads: readonly ApiMessageThread[]): StoredText[] {
  return threadMessages(threads).flatMap((message) =>
    text(`message/${message.id}`, "message", message.body)
  );
}

/** Each option's label and description, under `<prefix>/option/<option id, else its index>`. */
function optionTexts(
  prefix: string,
  options: readonly ApiAskOption[] | null | undefined
): StoredText[] {
  return (options ?? []).flatMap((option, index) => {
    const name = option.id ?? String(index);
    return [
      ...text(`${prefix}/option/${name}/label`, "ask-option-label", option.label),
      ...text(`${prefix}/option/${name}/description`, "ask-option-description", option.description),
    ];
  });
}

export function askTexts(asks: readonly ApiAsk[]): StoredText[] {
  return asks.flatMap((ask) => [
    ...text(`ask/${ask.id}/question`, "ask-question", ask.question),
    ...optionTexts(`ask/${ask.id}`, ask.options),
    ...text(`ask/${ask.id}/answer`, "ask-answer", ask.answer?.text),
    ...text(`ask/${ask.id}/resolution`, "ask-resolution", ask.resolution?.reason),
  ]);
}

/**
 * The texts of one ask that no ask list carries (GET /api/v1/asks/{id}): the question and the
 * options each edit replaced, and every answer it was given but its current one, each named by
 * its place in the read's list, oldest first from 0. The current answer is the one askTexts reads
 * from the list as `ask/<id>/answer`, and is the read's answer given at the ask's own answer's
 * time with its text (api's chosen_label_trees_test.go holds the two as one answer), so no answer
 * is read twice.
 */
export function askHistoryTexts(id: string, read: ApiAskRead): StoredText[] {
  const current = read.ask?.answer;
  const isCurrent = (answer: ApiAskAnswer): boolean =>
    current != null &&
    answer.text === current.text &&
    answer.at !== undefined &&
    current.at !== undefined &&
    Date.parse(answer.at) === Date.parse(current.at);
  return [
    ...(read.edits ?? []).flatMap((edit, n) => [
      ...text(`ask/${id}/edit/${n}/question`, "ask-question", edit.previous?.question),
      ...optionTexts(`ask/${id}/edit/${n}`, edit.previous?.options),
    ]),
    ...(read.answers ?? []).flatMap((answer, n) =>
      isCurrent(answer) ? [] : text(`ask/${id}/answers/${n}`, "ask-answer", answer.text)
    ),
  ];
}

/**
 * Every string a handoff's body holds, each read as the server reads it for the handoff's card
 * (api's shapeHandoffBody): each field of a JSON object that is a string, and each string of its
 * `proof` list, named by its JSON Pointer (a `~` in a field's name written `~0`, a `/` written
 * `~1`); and a body that is no JSON object, whole. A value that is no string has no tree.
 */
export function handoffTexts(id: string, body: string | null | undefined): StoredText[] {
  if (typeof body !== "string") return [];
  let fields: unknown;
  try {
    fields = JSON.parse(body);
  } catch {
    fields = undefined;
  }
  if (typeof fields !== "object" || fields === null || Array.isArray(fields)) {
    return text(`handoff/${id}`, "handoff-field", body);
  }
  return Object.entries(fields).flatMap(([name, value]) => {
    const pointer = `handoff/${id}/${name.replaceAll("~", "~0").replaceAll("/", "~1")}`;
    if (name === "proof" && Array.isArray(value)) {
      return value.flatMap((entry, index) => text(`${pointer}/${index}`, "handoff-field", entry));
    }
    return text(pointer, "handoff-field", value);
  });
}

export function approvalTexts(artifacts: readonly ApiArtifact[]): StoredText[] {
  return artifacts
    .filter((artifact) => artifact.kind === "doc")
    .flatMap((artifact) =>
      text(`approval/${artifact.id}`, "approval-reason", artifact.approval?.reason)
    );
}

export function componentTexts(tree: ApiComponentTree, project: string): StoredText[] {
  return (tree.components ?? []).flatMap((component, index) =>
    text(`component/${project}/${component.id ?? index}`, "component-prose", component.prose)
  );
}

export function artifactVersions(artifacts: readonly ApiArtifact[]): VersionRef[] {
  return artifacts
    .filter((artifact) => artifact.kind === "doc")
    .flatMap((artifact) =>
      (artifact.versions ?? []).map((version) => ({
        artifact: artifact.id,
        number: version.number,
      }))
    );
}

/** The documents of a list that were given a review, whose every review's reason a review unit
 * reads: the approval's `at` is the latest review's time, null where none was given. */
function reviewedDocuments(artifacts: readonly ApiArtifact[]): string[] {
  return artifacts
    .filter((artifact) => typeof artifact.approval?.at === "string")
    .map((artifact) => artifact.id);
}

// --- reading production ---------------------------------------------------------------------

/** A token bucket: `rate` requests a second over the whole run, however many run at once. */
export class Rate {
  private next = 0;
  private readonly gap: number;

  constructor(rate: number) {
    this.gap = 1000 / rate;
  }

  async take(): Promise<void> {
    const now = Date.now();
    const at = Math.max(now, this.next);
    this.next = at + this.gap;
    if (at > now) await Bun.sleep(at - now);
  }
}

/** An outage (`outage`: a 5xx, a 408 or a 429) or a network failure is the server's weather and is
 * retried; any other refusal is this run's own answer and is recorded as the unit's error. */
class HttpError extends Error {
  constructor(
    readonly status: number,
    message: string
  ) {
    super(message);
  }
}

/** What one unit spends. Each unit counts its own requests: one counter shared by the eight
 * units in flight would attribute to each of them every request the others made while it ran. */
interface Spend {
  requests: number;
}

/** One read of Dispatch, as JSON: an outage or a failed connection tried again, any other refusal
 * answered. */
export async function get<T>(
  config: DispatchConfig,
  path: string,
  rate: Rate,
  spend: Spend
): Promise<T> {
  let last = "";
  for (let attempt = 1; attempt <= ATTEMPTS; attempt++) {
    await rate.take();
    spend.requests += 1;
    try {
      const url = `${config.url}${path}`;
      // Presented afresh for each attempt, as DispatchClient does: a broker credential proves this
      // process's key per request, and a stale proof is what a retry would otherwise re-send. One
      // deadline bounds both, the one DispatchClient puts on each of its own requests.
      const deadline = AbortSignal.timeout(DISPATCH_TOOL_DEADLINE_MS);
      const response = await fetch(url, {
        headers: await config.credential.headers("GET", url, undefined, deadline),
        signal: deadline,
      });
      if (response.ok) return (await response.json()) as T;
      const body = (await response.text()).slice(0, 200);
      if (!outage(response.status)) {
        throw new HttpError(response.status, `${response.status} ${body}`);
      }
      last = `${response.status} ${body}`;
    } catch (error) {
      if (error instanceof HttpError) throw error;
      last = String(error);
    }
    await Bun.sleep(Math.min(30_000, 500 * 2 ** attempt));
  }
  throw new HttpError(0, `GET ${path}: ${ATTEMPTS} attempts failed: ${last}`);
}

/** Requests this process has sent, for the progress line alone: each unit's own count is what
 * the corpus records and what the report adds up. */
let requests = 0;

/** One read of Dispatch as a unit makes it: the JSON answer to a GET of `path`, an outage tried
 * again (get). A unit is handed it, so a test answers a unit's reads without the network. */
export type Read = <T>(path: string) => Promise<T>;

/** One unit of work: its name, and the reads that fill it. */
export interface Unit {
  readonly unit: string;
  read(get: Read): Promise<Omit<UnitRecord, "unit" | "requests" | "at" | "ms">>;
}

export function projectUnits(project: string): Unit[] {
  const encoded = encodeURIComponent(project);
  return [
    {
      unit: `project-issues/${project}`,
      async read(get) {
        // Deliberately unpaged: without limit or offset the route answers every issue in one
        // array, where offset paging repeats and skips issues while others write (INFRA-172).
        const issues = await get<ApiIssue[]>(`/api/v1/issues?project=${encoded}`);
        return {
          // An issue's reason for touching no component, which its read and the architecture's
          // Not architectural rows draw. An issue that inherits the mode from an ancestor of its
          // project draws that ancestor's reason, which is read under the ancestor's own key.
          texts: issues.flatMap((issue) =>
            issue.components?.mode === "none" && issue.components.inherited_from == null
              ? text(
                  `issue/${issue.key}/components-reason`,
                  "components-reason",
                  issue.components.reason
                )
              : []
          ),
          issues: issues.map((issue) => issue.key),
        };
      },
    },
    {
      unit: `project-architecture/${project}`,
      async read(get) {
        try {
          const tree = await get<ApiComponentTree>(`/api/v1/projects/${encoded}/architecture`);
          return { texts: componentTexts(tree, project) };
        } catch (error) {
          // A project with no architecture source is 404 SOURCE_NOT_FOUND: it stores no component
          // prose, which is nothing read rather than a read that failed.
          if (error instanceof HttpError && error.status === 404) return { texts: [] };
          throw error;
        }
      },
    },
    {
      unit: `project-artifacts/${project}`,
      async read(get) {
        // Every document of the project, an issue's among them; one of no issue is listed here
        // alone, and its comments and asks by no issue's list.
        const artifacts = await get<ApiArtifact[]>(`/api/v1/projects/${encoded}/artifacts`);
        return {
          texts: approvalTexts(artifacts),
          versions: artifactVersions(artifacts),
          unlinked: artifacts
            .filter((artifact) => artifact.issue_key == null)
            .map((artifact) => artifact.id),
          reviewed: reviewedDocuments(artifacts),
          verified: [
            ...new Set(
              artifacts.flatMap((artifact) =>
                artifact.role === "verification" && typeof artifact.issue_key === "string"
                  ? [artifact.issue_key]
                  : []
              )
            ),
          ],
        };
      },
    },
  ];
}

/** Every live priority's description, read once a run: a priority belongs to no project. */
export const prioritiesUnit: Unit = {
  unit: "priorities",
  async read(get) {
    const read = await get<{ priorities?: readonly { id: string; description?: string }[] | null }>(
      "/api/v1/priorities"
    );
    return {
      texts: (read.priorities ?? []).flatMap((priority) =>
        text(`priority/${priority.id}/description`, "priority-description", priority.description)
      ),
    };
  },
};

export function issueUnits(key: string): Unit[] {
  const encoded = encodeURIComponent(key);
  return [
    {
      unit: `issue-comments/${key}`,
      async read(get) {
        // The comments anchored in the issue's documents and the replies on its asks among them.
        const comments =
          (await get<ApiComment[] | null>(`/api/v1/issues/${encoded}/comments`)) ?? [];
        return { texts: commentTexts(comments), editedComments: editedPosts(comments) };
      },
    },
    {
      unit: `issue-messages/${key}`,
      async read(get) {
        const threads =
          (await get<ApiMessageThread[] | null>(`/api/v1/issues/${encoded}/messages`)) ?? [];
        return {
          texts: messageTexts(threads),
          editedMessages: editedPosts(threadMessages(threads)),
        };
      },
    },
    {
      unit: `issue-asks/${key}`,
      async read(get) {
        const asks = (await get<ApiAsk[] | null>(`/api/v1/issues/${encoded}/asks`)) ?? [];
        return { texts: askTexts(asks), asks: asks.map((ask) => ask.id) };
      },
    },
    {
      unit: `issue-artifacts/${key}`,
      async read(get) {
        const artifacts =
          (await get<ApiArtifact[] | null>(`/api/v1/issues/${encoded}/artifacts`)) ?? [];
        return {
          texts: approvalTexts(artifacts),
          versions: artifactVersions(artifacts),
          reviewed: reviewedDocuments(artifacts),
        };
      },
    },
    {
      unit: `issue-handoffs/${key}`,
      async read(get) {
        // The list carries no body. The bodies route answers at most HANDOFF_BODIES_MAX_IDS ids
        // at a time, always the first it is asked, and names in `left` each id whose body would
        // have taken its answer past its size, for the next request.
        const handoffs =
          (await get<{ id: string }[] | null>(`/api/v1/issues/${encoded}/handoffs`)) ?? [];
        let left = handoffs.map((handoff) => handoff.id);
        const texts: StoredText[] = [];
        while (left.length > 0) {
          const asked = left.slice(0, HANDOFF_BODIES_MAX_IDS);
          const answer = await get<ApiHandoffBodies>(
            `/api/v1/issues/${encoded}/handoffs/bodies?ids=${asked.join(",")}`
          );
          const bodies = answer.bodies ?? [];
          if (bodies.length === 0) {
            throw new Error(
              `the handoff bodies of ${key} answered none of the ${asked.length} ids asked`
            );
          }
          texts.push(...bodies.flatMap((body) => handoffTexts(body.id, body.body)));
          left = [...(answer.left ?? []), ...left.slice(asked.length)];
        }
        return { texts };
      },
    },
  ];
}

/** The comments and the asks of a project's document that belongs to no issue. */
export function documentUnits(id: string): Unit[] {
  return [
    {
      unit: `artifact-comments/${id}`,
      async read(get) {
        const comments = (await get<ApiComment[] | null>(`/api/v1/artifacts/${id}/comments`)) ?? [];
        return { texts: commentTexts(comments), editedComments: editedPosts(comments) };
      },
    },
    {
      unit: `artifact-asks/${id}`,
      async read(get) {
        const asks = (await get<ApiAsk[] | null>(`/api/v1/artifacts/${id}/asks`)) ?? [];
        return { texts: askTexts(asks), asks: asks.map((ask) => ask.id) };
      },
    },
  ];
}

/** How far before the read the results read's cut stands: far enough that no skew of this host's
 * clock puts the cut after the database's now, which the route refuses (400 INVALID_AS_OF). */
export const RESULTS_CUT_LAG_MS = 60_000;

/**
 * Every check result's observed text of an issue holding a Verification document, each result
 * recorded against one of the document's checks, from any issue. It is read at a cut: a present
 * read compares every check with GitHub, and a writer's credential stores what it read there, an
 * issue's events among it, where a read at a cut reads nothing from GitHub, writes nothing and
 * derives no result from a check run, which no row stores. A result recorded in the minute before
 * the read is left out. `now` is the clock the cut is taken from.
 */
export function resultsUnit(key: string, now: () => number = Date.now): Unit {
  return {
    unit: `issue-results/${key}`,
    async read(get) {
      const cut = new Date(now() - RESULTS_CUT_LAG_MS).toISOString();
      const read = await get<ApiIssueChecks>(
        `/api/v1/issues/${encodeURIComponent(key)}/results?as_of=${encodeURIComponent(cut)}`
      );
      return {
        texts: (read.checks ?? []).flatMap((check) =>
          (check.results ?? []).flatMap((result) =>
            text(`result/${result.id}`, "result-observed", result.observed)
          )
        ),
      };
    },
  };
}

/** Every review's reason of a document given a review, the earlier ones among them, which its
 * approval no longer shows. */
export function reviewsUnit(id: string): Unit {
  return {
    unit: `artifact-reviews/${id}`,
    async read(get) {
      const reviews =
        (await get<{ id: string; reason?: string | null }[] | null>(
          `/api/v1/artifacts/${id}/reviews`
        )) ?? [];
      return {
        texts: reviews.flatMap((review) =>
          text(`review/${review.id}`, "review-reason", review.reason)
        ),
      };
    },
  };
}

export function askHistoryUnit(id: string): Unit {
  return {
    unit: `ask-history/${id}`,
    async read(get) {
      return { texts: askHistoryTexts(id, await get<ApiAskRead>(`/api/v1/asks/${id}`)) };
    },
  };
}

/**
 * Every body an edit replaced of one comment or message, read page by page, newest first: a
 * full page of POST_HISTORY_PAGE_LIMIT rows may have older rows, which `?before=` its oldest
 * row's time answers. Each is named by its place in that order over every page, from 0.
 */
export function postHistoryUnit(kind: "comment" | "message", id: string): Unit {
  return {
    unit: `${kind}-history/${id}`,
    async read(get) {
      const path = `/api/v1/${kind}s/${id}/history`;
      const bodies: (string | undefined)[] = [];
      let page = await get<ApiPostHistory>(path);
      for (;;) {
        const entries = page.entries ?? [];
        bodies.push(...entries.map((entry) => entry.body));
        if (entries.length < POST_HISTORY_PAGE_LIMIT) break;
        const oldest = entries[entries.length - 1].edited_at;
        page = await get<ApiPostHistory>(`${path}?before=${encodeURIComponent(oldest)}`);
      }
      return { texts: bodies.flatMap((body, n) => text(`${kind}/${id}/history/${n}`, kind, body)) };
    },
  };
}

/**
 * One version's stored markdown, read in the version mode. The newest version of its document is
 * also the document's head, which a reader is shown in the latest mode (api's artifactText), so
 * that version's text is read a second time, as `head/<id>`, in that mode.
 */
export function versionUnit(version: VersionRef, newest: boolean): Unit {
  return {
    unit: `version/${version.artifact}/${version.number}`,
    async read(get) {
      // /versions/{n} is the stored markdown; /text renders the live tree again (INFRA-172).
      const read = await get<{ markdown?: string }>(
        `/api/v1/artifacts/${version.artifact}/versions/${version.number}`
      );
      return {
        texts: [
          ...text(
            `version/${version.artifact}/${version.number}`,
            "document-version",
            read.markdown
          ),
          ...(newest ? text(`head/${version.artifact}`, "document-head", read.markdown) : []),
        ],
      };
    },
  };
}

/** What a unit's record says once its texts are on disk: enough to resume, to plan the units it
 * named and to count the run, and no stored text, which a pass of this size should not hold in
 * memory and never needs twice. */
export type UnitSummary = Omit<UnitRecord, "texts">;

/**
 * Reads a JSONL file one line at a time, holding one line rather than the file: the corpus and
 * each reader's output run to hundreds of megabytes. `T` is the shape this script itself wrote
 * into the file; nothing else writes one, so each line is read as that shape unchecked, and a
 * file that is not this script's own fails where its fields are used.
 */
function* jsonLines<T>(path: string): Generator<T> {
  const handle = openSync(path, "r");
  try {
    const chunk = Buffer.allocUnsafe(1 << 20);
    const decoder = new StringDecoder("utf8");
    let buffer = "";
    while (true) {
      const read = readSync(handle, chunk, 0, chunk.length, null);
      if (read === 0) break;
      buffer += decoder.write(chunk.subarray(0, read));
      let start = 0;
      let newline = buffer.indexOf("\n", start);
      while (newline !== -1) {
        const line = buffer.slice(start, newline);
        if (line.trim() !== "") yield JSON.parse(line) as T;
        start = newline + 1;
        newline = buffer.indexOf("\n", start);
      }
      buffer = buffer.slice(start);
    }
    buffer += decoder.end();
    if (buffer.trim() !== "") yield JSON.parse(buffer) as T;
  } finally {
    closeSync(handle);
  }
}

/** A line of a corpus file: a unit's summary, with its texts gzipped (`texts_gz`, base64 of the
 * gzip of their JSON), or plain (`texts`) on a line written before the census gzipped them. A
 * unit with no texts holds neither. */
type CorpusLine = UnitSummary & {
  readonly texts?: readonly StoredText[];
  readonly texts_gz?: string;
};

/** The corpus line that records `unit`, its newline included: every field plain JSON but the
 * texts, gzipped into `texts_gz` where the unit has any, for the reason the opening comment
 * gives. */
export function corpusLine(unit: UnitRecord): string {
  const { texts, ...summary } = unit;
  if (texts.length === 0) return `${JSON.stringify(summary)}\n`;
  const gzipped = Bun.gzipSync(JSON.stringify(texts));
  const line: CorpusLine = {
    ...summary,
    texts_gz: Buffer.from(gzipped.buffer, gzipped.byteOffset, gzipped.byteLength).toString(
      "base64"
    ),
  };
  return `${JSON.stringify(line)}\n`;
}

/** One line of a corpus file as the census reads it back: what the resume keeps of its unit,
 * which holds neither form of the texts, and the texts, unpacked only when asked for. */
export interface CorpusRecord {
  readonly summary: UnitSummary;
  texts(): readonly StoredText[];
}

/** How many bytes of texts the reader unpacks between two full collections (unpackTexts). */
const UNPACKED_PER_COLLECTION = 64 << 20;
let unpackedSinceCollection = 0;

/**
 * A line's gzipped texts, unpacked. Bun's collector does not count the strings made from an
 * unpacked buffer, so a pass over a whole corpus kept them: measured over a 2.5 GB corpus of
 * 233,774 lines (6.4 GB of markdown) on 2026-12-04, its memory grew past 1.5 GB by the 130,000th
 * line and a census pass reached 5.3 GB before the pod's memory guard stopped it, where the
 * same reader with a full collection after each 64 MiB unpacked stayed under 330 MB to the end.
 */
function unpackTexts(gzipped: string): StoredText[] {
  const unpacked = Bun.gunzipSync(Buffer.from(gzipped, "base64"));
  const texts = JSON.parse(new TextDecoder().decode(unpacked)) as StoredText[];
  unpackedSinceCollection += unpacked.byteLength;
  if (unpackedSinceCollection >= UNPACKED_PER_COLLECTION) {
    unpackedSinceCollection = 0;
    Bun.gc(true);
  }
  return texts;
}

/** Every line of a corpus file, in the order it was written: the one reader of a unit's texts,
 * gzipped or, on a line written before the census gzipped them, plain. */
export function* corpusRecords(path: string): Generator<CorpusRecord> {
  for (const line of jsonLines<CorpusLine>(path)) {
    const { texts, texts_gz: gzipped, ...summary } = line;
    yield {
      summary,
      texts: () => (gzipped === undefined ? (texts ?? []) : unpackTexts(gzipped)),
    };
  }
}

/** Every stored text of a corpus file, in the order it was read, each text once. */
export function* storedTexts(path: string): Generator<StoredText> {
  const seen = new Set<string>();
  for (const record of corpusRecords(path)) {
    for (const stored of record.texts()) {
      if (seen.has(stored.id)) continue;
      seen.add(stored.id);
      yield stored;
    }
  }
}

/** The corpus file, which is the resume file: one unit a line, appended as it lands. A unit is
 * done once its newest line holds no `error`; a unit whose newest line failed is read again. */
export class Corpus {
  /** Every line's summary, in the order the lines were written, failed attempts included: what
   * the report counts the run's requests and time over. */
  readonly records: UnitSummary[] = [];
  /** Each unit's newest line, which says whether the unit is done. */
  readonly newest = new Map<string, UnitSummary>();

  constructor(readonly path: string) {
    mkdirSync(dirname(path), { recursive: true });
    try {
      for (const record of corpusRecords(path)) this.keep(record.summary);
    } catch (error) {
      // A corpus not written yet is an empty one; anything else is the operator's to see.
      if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
    }
  }

  record(unit: UnitRecord): void {
    const { texts: _texts, ...summary } = unit;
    this.keep(summary);
    appendFileSync(this.path, corpusLine(unit));
  }

  /** The units of `units` still to read: each with no line yet, and each whose newest line
   * failed. */
  pending(units: readonly Unit[]): Unit[] {
    return units.filter((unit) => {
      const newest = this.newest.get(unit.unit);
      return newest === undefined || newest.error !== undefined;
    });
  }

  /** How many units' newest line failed. */
  failed(): number {
    return [...this.newest.values()].filter((unit) => unit.error !== undefined).length;
  }

  private keep(summary: UnitSummary): void {
    this.records.push(summary);
    this.newest.set(summary.unit, summary);
  }
}

/** Runs every unit of `units` the corpus has still to read, `IN_FLIGHT` at a time at the run's
 * rate. */
async function readUnits(
  config: DispatchConfig,
  corpus: Corpus,
  units: readonly Unit[],
  rate: Rate,
  label: string
): Promise<void> {
  const pending = corpus.pending(units);
  console.error(`${label}: ${pending.length} of ${units.length} units left to read`);
  let next = 0;
  let done = 0;
  const started = Date.now();
  const reader = async (): Promise<void> => {
    while (next < pending.length) {
      const unit = pending[next++];
      const spend: Spend = { requests: 0 };
      const opened = Date.now();
      try {
        const read = await unit.read(<T>(path: string) => get<T>(config, path, rate, spend));
        corpus.record({
          unit: unit.unit,
          requests: spend.requests,
          at: Date.now(),
          ms: Date.now() - opened,
          ...read,
        });
      } catch (error) {
        corpus.record({
          unit: unit.unit,
          texts: [],
          requests: spend.requests,
          at: Date.now(),
          ms: Date.now() - opened,
          error: String(error),
        });
      }
      done += 1;
      requests += spend.requests;
      if (done % 250 === 0 || done === pending.length) {
        const seconds = (Date.now() - started) / 1000;
        const left = ((pending.length - done) * seconds) / done;
        console.error(
          `${label}: ${done}/${pending.length} units, ${requests} requests, ` +
            `${seconds.toFixed(0)}s elapsed, ~${left.toFixed(0)}s left`
        );
      }
    }
  };
  await Promise.all(Array.from({ length: Math.min(IN_FLIGHT, pending.length) }, reader));
}

/** The ids one field of the units' records names, each once, in the order the units hold them. */
function recorded(
  units: readonly UnitSummary[],
  field: "unlinked" | "reviewed" | "verified" | "asks" | "editedComments" | "editedMessages"
): string[] {
  return [...new Set(units.flatMap((unit) => unit[field] ?? []))];
}

/** The units the project units' records name: every unit of each issue of `projects`, the comment
 * and ask units of each document of no issue, and the results unit of each issue holding a
 * Verification document. */
export function unitsNamedByProjects(
  units: readonly UnitSummary[],
  projects: readonly string[]
): Unit[] {
  const issues = projects.flatMap(
    (project) => units.find((unit) => unit.unit === `project-issues/${project}`)?.issues ?? []
  );
  return [
    ...issues.flatMap((key) => issueUnits(key)),
    ...recorded(units, "unlinked").flatMap((id) => documentUnits(id)),
    ...recorded(units, "verified").map((key) => resultsUnit(key)),
  ];
}

/** The units the issue and document lists' records name: the history of each ask listed and of
 * each comment and message an edit changed, and the reviews of each document given one. */
export function unitsNamedByLists(units: readonly UnitSummary[]): Unit[] {
  return [
    ...recorded(units, "asks").map((id) => askHistoryUnit(id)),
    ...recorded(units, "editedComments").map((id) => postHistoryUnit("comment", id)),
    ...recorded(units, "editedMessages").map((id) => postHistoryUnit("message", id)),
    ...recorded(units, "reviewed").map((id) => reviewsUnit(id)),
  ];
}

function recordedVersions(corpus: Corpus): VersionRef[] {
  const seen = new Set<string>();
  const all: VersionRef[] = [];
  for (const unit of corpus.newest.values()) {
    for (const version of unit.versions ?? []) {
      const key = `${version.artifact}/${version.number}`;
      if (seen.has(key)) continue;
      seen.add(key);
      all.push(version);
    }
  }
  return all;
}

/**
 * The order a pass should read versions in: every document's newest version, then every
 * document's next newest, and so on. A pass cut short has then read the version of each document
 * a reader is shown now rather than the whole history of the first few documents, and one
 * document of 4,802 versions cannot eat the pass. INFRA-172's recipe counts the latest version of
 * every document first for the same reason.
 */
export function versionOrder(versions: readonly VersionRef[]): VersionRef[] {
  const byArtifact = new Map<string, number[]>();
  for (const version of versions) {
    const numbers = byArtifact.get(version.artifact);
    if (numbers === undefined) byArtifact.set(version.artifact, [version.number]);
    else numbers.push(version.number);
  }
  const queues = [...byArtifact].map(([artifact, numbers]) => ({
    artifact,
    numbers: [...numbers].sort((left, right) => right - left),
  }));
  const rounds = Math.max(0, ...queues.map((queue) => queue.numbers.length));
  const ordered: VersionRef[] = [];
  for (let round = 0; round < rounds; round++) {
    for (const queue of queues) {
      const number = queue.numbers[round];
      if (number !== undefined) ordered.push({ artifact: queue.artifact, number });
    }
  }
  return ordered;
}

/** Reads the corpus in its four passes, each planned from the corpus as the pass before it left
 * it: so a resumed run plans every later unit from the units an earlier run read. */
async function readCorpus(
  config: DispatchConfig,
  corpus: Corpus,
  projects: readonly string[],
  rate: Rate
): Promise<void> {
  await readUnits(
    config,
    corpus,
    [...projects.flatMap((project) => projectUnits(project)), prioritiesUnit],
    rate,
    "projects"
  );
  await readUnits(
    config,
    corpus,
    unitsNamedByProjects([...corpus.newest.values()], projects),
    rate,
    "issues and documents"
  );
  await readUnits(
    config,
    corpus,
    unitsNamedByLists([...corpus.newest.values()]),
    rate,
    "histories and reviews"
  );
  const versions = recordedVersions(corpus);
  const newest = new Map<string, number>();
  for (const version of versions) {
    newest.set(version.artifact, Math.max(newest.get(version.artifact) ?? 0, version.number));
  }
  await readUnits(
    config,
    corpus,
    versionOrder(versions).map((version) =>
      versionUnit(version, newest.get(version.artifact) === version.number)
    ),
    rate,
    "versions"
  );
}

// --- comparing the two readings ---------------------------------------------------------------

const BLOCK_ID = "blockId";

/** An attribute set with the block id and every null dropped, keys in order; undefined where
 * nothing is left, so a node carrying only a block id compares as one carrying none. */
function canonicalAttrs(
  attrs: Record<string, unknown> | undefined
): Record<string, unknown> | undefined {
  if (attrs === undefined) return undefined;
  const keys = Object.keys(attrs)
    .filter((key) => key !== BLOCK_ID && attrs[key] !== null && attrs[key] !== undefined)
    .sort();
  if (keys.length === 0) return undefined;
  const out: Record<string, unknown> = {};
  for (const key of keys) out[key] = attrs[key];
  return out;
}

function canonicalMarks(marks: readonly PmMark[] | undefined): PmMark[] | undefined {
  if (marks === undefined || marks.length === 0) return undefined;
  const canonical = marks.map((mark) => ({
    type: mark.type,
    ...(canonicalAttrs(mark.attrs) === undefined ? {} : { attrs: canonicalAttrs(mark.attrs) }),
  }));
  // pmdoc.FromJSON sorts a node's marks before it compares them, so both sides are sorted here.
  canonical.sort((left, right) => JSON.stringify(left).localeCompare(JSON.stringify(right)));
  return canonical;
}

/** Gives every short body row of every table the cells Parse pads it with, each taking its header
 * cell's alignment: the canonicalisation pmdoc does to the engine's reading before comparing
 * (differential_test.go's padShortRows). A row holding no cell stays empty. */
export function padShortRows(node: PmNode): PmNode {
  const content = node.content?.map(padShortRows);
  if (node.type !== "table" || content === undefined || content.length === 0) {
    return content === undefined ? node : { ...node, content };
  }
  const header = content[0];
  const width = header.content?.length ?? 0;
  const rows = content.map((row, index) => {
    const cells = row.content ?? [];
    if (index === 0 || cells.length === 0 || cells.length >= width) return row;
    const padded = [...cells];
    while (padded.length < width) {
      padded.push({
        type: "table_cell",
        attrs: {
          alignment: header.content?.[padded.length]?.attrs?.alignment ?? null,
          colspan: 1,
          colwidth: null,
          rowspan: 1,
        },
        content: [{ type: "paragraph" }],
      });
    }
    return { ...row, content: padded };
  });
  return { ...node, content: rows };
}

function canonicalNode(node: PmNode): unknown {
  const attrs = canonicalAttrs(node.attrs);
  const marks = canonicalMarks(node.marks);
  return {
    type: node.type,
    ...(node.text === undefined || node.text === "" ? {} : { text: node.text }),
    ...(attrs === undefined ? {} : { attrs }),
    ...(marks === undefined ? {} : { marks }),
    ...(node.content === undefined || node.content.length === 0
      ? {}
      : { content: node.content.map(canonicalNode) }),
  };
}

/** The tree as the comparison sees it: block ids dropped, null attributes dropped, marks sorted,
 * short table rows padded. */
export function canonicalTree(node: PmNode): string {
  return JSON.stringify(canonicalNode(padShortRows(node)));
}

/** The typed blocks of the manifest the browser's engine is built with (gen/differential.ts):
 * JSON widens each attribute's kind to a string where BlockSchema names the kinds it takes. */
const BLOCK_SCHEMA = blockManifest as unknown as BlockSchema;
/** The browser's schema: the proof editor's, with those typed blocks. The editing engine and the
 * read-only engine share it. */
const BROWSER_SCHEMA = (await createHeadlessProof({ blockSchema: BLOCK_SCHEMA })).schema;

/** The attribute that names the target a drawn link or image stands for. */
const TARGET = "data-census-target";
const ELEMENT_NODE = 1;
const TEXT_NODE = 3;
const CDATA_SECTION_NODE = 4;

/** A link a reader follows, or a picture a reader is shown, with the visible text it stands on and
 * where that text starts in the visible text. */
type Target =
  | { readonly href: string; readonly start: number; readonly text: string }
  | { readonly src: string; readonly start: number; readonly alt: string };

/** What a reader is shown of one tree: its visible text, and its targets in document order. */
interface Shown {
  readonly text: string;
  readonly targets: readonly Target[];
}

/** The window the trees are drawn in, made on the first drawing, so a run that only reads
 * production draws nothing. */
let drawingWindow: Window | undefined;

/**
 * What a reader is shown of `tree`, null where the browser's schema cannot hold it: the text
 * content of the DOM that `DOMSerializer.fromSchema` draws of it, as the proof editor's
 * `readDocument` draws a document (packages/proof-editor/src/document-reading.ts), and the targets
 * in that text. The tree is rebuilt as the browser rebuilds a tree the server sent, through the
 * proof editor's `documentFromJSON`, which refuses a node or a mark type the schema does not
 * carry. `Schema.nodeFromJSON` would refuse every picture with no title, whose `title` both
 * readers write null where the schema declares a string
 * (packages/proof-editor/src/document-json.ts). The schema's drawing is kept but for two changes,
 * which add no character the schema does not draw but the caption: an image is drawn as a span of
 * its alt, since Dispatch shows that alt as the picture's caption beside it while an `<img>` holds
 * no text, and a link mark's element is drawn inside a span, so that the walk knows where each
 * target's text starts and ends.
 */
function shown(tree: PmNode): Shown | null {
  let doc: ProseMirrorNode;
  try {
    doc = documentFromJSON(BROWSER_SCHEMA, tree);
  } catch {
    return null;
  }
  drawingWindow ??= new Window();
  // happy-dom's document is a DOM document under happy-dom's own types.
  const document = drawingWindow.document as unknown as Document;
  const drawn: ({ readonly href: string } | { readonly src: string; readonly alt: string })[] = [];
  const schemaDrawing = DOMSerializer.fromSchema(BROWSER_SCHEMA);
  const serializer = new DOMSerializer(
    {
      ...schemaDrawing.nodes,
      image: (node) => {
        const alt = typeof node.attrs.alt === "string" ? node.attrs.alt : "";
        const index = drawn.push({ src: String(node.attrs.src), alt }) - 1;
        return ["span", { [TARGET]: String(index) }, alt];
      },
    },
    {
      ...schemaDrawing.marks,
      link: (mark, inline) => {
        const index = drawn.push({ href: String(mark.attrs.href) }) - 1;
        return ["span", { [TARGET]: String(index) }, schemaDrawing.marks.link(mark, inline)];
      },
    }
  );
  const root = document.createElement("div");
  // The commonmark preset's inline `html` node draws its element from `globalThis.document`
  // rather than from the document the serializer hands its `toDOM`, so the drawing's document is
  // the global one while it draws, and what was there before is put back.
  const held = Object.getOwnPropertyDescriptor(globalThis, "document");
  Object.defineProperty(globalThis, "document", {
    configurable: true,
    writable: true,
    value: document,
  });
  try {
    root.appendChild(serializer.serializeFragment(doc.content, { document }));
  } finally {
    if (held === undefined) Reflect.deleteProperty(globalThis, "document");
    else Object.defineProperty(globalThis, "document", held);
  }
  // The root's text content, walked node by node so that each target's place in it is known.
  const parts: string[] = [];
  let length = 0;
  const places: { index: number; start: number; end: number }[] = [];
  const walk = (element: Element): void => {
    const tag = element.getAttribute(TARGET);
    const place = tag === null ? undefined : { index: Number(tag), start: length, end: length };
    if (place !== undefined) places.push(place);
    for (const child of element.childNodes) {
      if (child.nodeType === TEXT_NODE || child.nodeType === CDATA_SECTION_NODE) {
        const data = child.textContent ?? "";
        parts.push(data);
        length += data.length;
      } else if (child.nodeType === ELEMENT_NODE) {
        // A node of the element type is an element.
        walk(child as Element);
      }
    }
    if (place !== undefined) place.end = length;
  };
  walk(root);
  const text = parts.join("");
  return {
    text,
    targets: places.map(({ index, start, end }): Target => {
      const target = drawn[index];
      return "href" in target
        ? { href: target.href, start, text: text.slice(start, end) }
        : { src: target.src, start, alt: target.alt };
    }),
  };
}

/** What a reader is shown of `tree`, without the blocks, marks and targets it is shown in; null
 * where the browser's schema cannot hold it. */
export function visibleText(tree: PmNode): string | null {
  return shown(tree)?.text ?? null;
}

/** Whether `part` is `whole` with characters deleted, equality included: one pass over each, and
 * no allocation, over texts that run to megabytes. `whole` walks by code point and `part` is
 * matched at the same width, so a surrogate pair is one character on both sides. */
export function isSubsequence(part: string, whole: string): boolean {
  let index = 0;
  for (const character of whole) {
    if (index >= part.length) return true;
    if (part.startsWith(character, index)) index += character.length;
  }
  return index >= part.length;
}

export function classify(reading: TextReading): TextClass {
  // The browser's tree is judged first, and a tree the browser's schema cannot hold is no reading.
  if (reading.browser === null) return "the browser cannot read it";
  const browser = shown(reading.browser);
  if (browser === null) return "the browser cannot read it";
  if (reading.go === null) return "Go cannot read it";
  const go = shown(reading.go);
  if (go === null) return "Go cannot read it";
  if (canonicalTree(reading.go) === canonicalTree(reading.browser)) return "the two agree";
  if (go.text === browser.text) {
    // Over the same visible text, the same entries mean the same characters carry the same
    // targets.
    return JSON.stringify(go.targets) === JSON.stringify(browser.targets)
      ? "format differs"
      : "a target differs";
  }
  if (isSubsequence(browser.text, go.text)) return "the browser lost text";
  if (isSubsequence(go.text, browser.text)) return "Go loses text";
  return "the text differs both ways";
}

// --- the readers' own harnesses ----------------------------------------------------------------

async function run(
  command: readonly string[],
  cwd: string,
  log: string,
  environment: Readonly<Record<string, string>> = {}
): Promise<void> {
  const handle = openSync(log, "w");
  try {
    const child = Bun.spawn([...command], {
      cwd,
      stdout: handle,
      stderr: handle,
      env: { ...process.env, ...environment },
    });
    const code = await child.exited;
    if (code !== 0) {
      throw new Error(`${command.join(" ")} exited ${code}; see ${log}`);
    }
  } finally {
    closeSync(handle);
  }
}
/** Where one stored text stands, without its markdown: all the join needs, and small enough that
 * a hundred thousand of them fit in memory where the texts themselves do not. */
interface TextPlace {
  readonly id: string;
  readonly group: Group;
}

/** Every text of a corpus, in order, by id and group alone. */
function textPlaces(corpus: string): TextPlace[] {
  const places: TextPlace[] = [];
  for (const stored of storedTexts(corpus)) places.push({ id: stored.id, group: stored.group });
  return places;
}

/** One shard of a batch: where its three readings are written, and the texts they follow. */
interface Shard {
  readonly dir: string;
  readonly places: TextPlace[];
}

/** How much markdown one shard of the reader corpus holds. The browser's reader takes its whole
 * input file into one string, which a corpus of gigabytes cannot be, and the dump test's output
 * runs to about ten times the markdown it reads, which this disk cannot hold for the whole
 * corpus; a shard is read, classed and deleted before the next is read. */
const SHARD_BYTES = 64 << 20;

/**
 * Writes the texts `wanted` names as the readers take them - one `{id, md}` a line, in the
 * corpus's own order, which all three readers' outputs then follow line for line - in shards of
 * at most SHARD_BYTES of markdown.
 */
function writeShards(batch: string, corpus: string, wanted: ReadonlySet<string>): Shard[] {
  const shards: Shard[] = [];
  let handle: number | undefined;
  let bytes = 0;
  try {
    for (const stored of storedTexts(corpus)) {
      if (!wanted.has(stored.id)) continue;
      if (handle === undefined || bytes >= SHARD_BYTES) {
        if (handle !== undefined) closeSync(handle);
        const dir = join(batch, `shard-${String(shards.length).padStart(3, "0")}`);
        mkdirSync(dir, { recursive: true });
        shards.push({ dir, places: [] });
        handle = openSync(join(dir, "reader-corpus.jsonl"), "w");
        bytes = 0;
      }
      const line = `${JSON.stringify({ id: stored.id, md: stored.markdown })}\n`;
      const length = Buffer.byteLength(line);
      // On a full disk writeSync writes what fits and returns the short count instead of throwing.
      if (writeSync(handle, line) !== length) throw new Error("short write to a shard");
      bytes += length;
      shards[shards.length - 1].places.push({ id: stored.id, group: stored.group });
    }
  } finally {
    if (handle !== undefined) closeSync(handle);
  }
  return shards;
}

/** One line of an engine's output: the reading of the `md` field, `{pm}` or `{err}`, under the
 * name the plain run writes and the name `--read-only` writes. */
interface EngineLine {
  readonly id: string;
  readonly md?: { pm?: PmNode; err?: string } | null;
  readonly md_readonly?: { pm?: PmNode; err?: string } | null;
}

/** One line of the dump test: the display read's two readings, each with its block ids dropped,
 * absent where Node.JSON would not write the tree. */
interface DumpLine {
  readonly id: string;
  readonly display?: PmNode;
  readonly display_version?: PmNode;
}

function engineReading(reading: EngineLine["md"]): PmNode | { error: string } {
  if (reading === null || reading === undefined) return { error: "no reading" };
  if (reading.err !== undefined) return { error: reading.err };
  return reading.pm ?? { error: "no reading" };
}

/**
 * Classes each text of `places` from the three readings one batch directory holds, read in step
 * with it, one line each at a time, so a batch of tens of thousands of documents holds one pair
 * of trees rather than all of them. `visit` is given each text's two readings as they are
 * classed. It runs no reader itself: `classifyCorpus` runs them, and a batch already read can be
 * classed again from its files alone.
 */
export function classifyBatch(
  places: readonly TextPlace[],
  batch: string,
  visit?: (stored: TextPlace, reading: TextReading) => void
): ClassedText[] {
  const editingLines = jsonLines<EngineLine>(join(batch, "engine.jsonl"));
  const readOnlyLines = jsonLines<EngineLine>(join(batch, "engine-readonly.jsonl"));
  const dumpLines = jsonLines<DumpLine>(join(batch, "go-dump.jsonl"));
  const classed: ClassedText[] = [];
  // The three readers are closed whatever happens, because a shard's directory is deleted the
  // moment it is classed and a file a generator still holds open keeps its blocks: a generator
  // driven with next() and never exhausted never runs its own finally, so twenty classed shards
  // held sixteen gigabytes of deleted output open and filled this pod's disk.
  try {
    for (const stored of places) {
      const edit = editingLines.next().value;
      const shown = readOnlyLines.next().value;
      const go = dumpLines.next().value;
      if (edit?.id !== stored.id || shown?.id !== stored.id || go?.id !== stored.id) {
        throw new Error(`the readers do not follow the corpus at ${stored.id}`);
      }
      const version = readingMode(stored.group) === "version";
      const browser = engineReading(version ? edit.md : shown.md_readonly);
      const tree = version ? go.display_version : go.display;
      const reading: TextReading = {
        go: tree ?? null,
        browser: "error" in browser ? null : browser,
        ...("error" in browser ? { browserError: browser.error } : {}),
      };
      visit?.(stored, reading);
      classed.push({ ...stored, class: classify(reading) });
    }
  } finally {
    editingLines.return(undefined);
    readOnlyLines.return(undefined);
    dumpLines.return(undefined);
  }
  return classed;
}

/** The class each text was put in by a pass before this one. Classing is the long half of a run -
 * hours over a hundred thousand texts on two cores - and a corpus read again has only grown, so a
 * text already decided is not decided twice. Delete the file to decide them all again, which is
 * what a change to either reader, or to the classes, calls for. */
function readVerdicts(path: string): Map<string, TextClass> {
  const verdicts = new Map<string, TextClass>();
  try {
    for (const verdict of jsonLines<ClassedText>(path)) verdicts.set(verdict.id, verdict.class);
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
  }
  return verdicts;
}

/**
 * Classes every text of the corpus, running both engines and Go's display read over the texts no
 * pass has classed yet. Those are read in shards: each shard's readings are written under the
 * batch's own directory, classed, appended to the verdicts and deleted before the next shard is
 * read, so the disk holds one shard's readings and a run that dies loses at most one shard.
 */
export async function classifyCorpus(corpus: string, work: string): Promise<ClassedText[]> {
  const verdictsPath = join(work, "verdicts.jsonl");
  const verdicts = readVerdicts(verdictsPath);
  const places = textPlaces(corpus);
  const pending = places.filter((place) => !verdicts.has(place.id));
  console.error(
    `readers: ${places.length} texts, ${verdicts.size} already classed, ${pending.length} to read`
  );
  if (pending.length > 0) {
    const batch = join(work, `batch-${new Date().toISOString().replace(/[:.]/gu, "-")}`);
    const shards = writeShards(batch, corpus, new Set(pending.map((place) => place.id)));
    console.error(`readers: ${pending.length} texts in ${shards.length} shards under ${batch}`);
    for (const [index, shard] of shards.entries()) {
      const readerCorpus = join(shard.dir, "reader-corpus.jsonl");
      const editing = join(shard.dir, "engine.jsonl");
      await run(
        ["bun", ENGINE_READER, readerCorpus, editing, "md"],
        REPO,
        join(shard.dir, "engine.log")
      );
      await run(
        [
          "bun",
          ENGINE_READER,
          "--read-only",
          readerCorpus,
          join(shard.dir, "engine-readonly.jsonl"),
          "md",
        ],
        REPO,
        join(shard.dir, "engine-readonly.log")
      );
      // The display read is only reachable from inside its own module, so it is run through the
      // differential's dump test, which writes ReadForDisplay's two readings with the block ids
      // dropped. It is one package, never ./... : packages/daemon holds a test that pushes this
      // pod's workspace.
      await run(
        ["go", "test", GO_PACKAGE, "-run", "^TestDifferentialDump$", "-count=1", "-timeout", "0"],
        GO_MODULE,
        join(shard.dir, "go.log"),
        {
          PMDOC_DIFF_CORPUS: readerCorpus,
          PMDOC_DIFF_ENGINE: editing,
          PMDOC_DIFF_OUT: join(shard.dir, "go-dump.jsonl"),
        }
      );
      const read = classifyBatch(shard.places, shard.dir);
      appendFileSync(verdictsPath, read.map((one) => `${JSON.stringify(one)}\n`).join(""));
      for (const one of read) verdicts.set(one.id, one.class);
      rmSync(shard.dir, { recursive: true, force: true });
      console.error(
        `readers: shard ${index + 1} of ${shards.length}, ${read.length} texts classed`
      );
    }
  }
  return places.map((place) => ({
    ...place,
    // Every text is either in the verdicts already or in a shard just classed.
    class: verdicts.get(place.id) as TextClass,
  }));
}

// --- the report ---------------------------------------------------------------------------------

/** Each class's count and its split by group, in the order the classes are declared, so a run
 * with nothing in a class still prints that class as zero. `spent` is every record of the
 * corpus in the order it was written, so the requests and the time count every attempt, and a
 * unit counts as failed only where its newest record failed. */
export function censusReport(
  classed: readonly { id: string; group: Group; class: TextClass }[],
  spent: readonly UnitSummary[],
  classSeconds: number
): CensusReport {
  const newest = new Map(spent.map((unit) => [unit.unit, unit]));
  const classes = CLASSES.map((name) => {
    const rows = classed.filter((row) => row.class === name);
    const groups: Partial<Record<Group, number>> = {};
    for (const row of rows) groups[row.group] = (groups[row.group] ?? 0) + 1;
    return { class: name, texts: rows.length, groups };
  });
  const empty: readonly TextClass[] = [
    "Go loses text",
    "the text differs both ways",
    "a target differs",
    "Go cannot read it",
  ];
  const ends = spent.map((unit) => unit.at);
  return {
    texts: classed.length,
    requests: spent.reduce((total, unit) => total + unit.requests, 0),
    readSeconds:
      spent.length === 0
        ? 0
        : (Math.max(...ends) - Math.min(...spent.map((unit) => unit.at - unit.ms))) / 1000,
    classSeconds,
    failedUnits: [...newest.values()].filter((unit) => unit.error !== undefined).length,
    classes,
    groups: GROUPS.map((group) => ({
      group,
      texts: classed.filter((row) => row.group === group).length,
    })),
    defects: classed.filter((row) => empty.includes(row.class)),
  };
}

function printReport(report: CensusReport): void {
  console.log(
    `texts: ${report.texts}  requests: ${report.requests}  ` +
      `reading: ${report.readSeconds.toFixed(0)}s  classing: ${report.classSeconds.toFixed(0)}s  ` +
      `units the server would not answer: ${report.failedUnits}`
  );
  console.log("Classes");
  console.table(
    report.classes.map((count) => ({
      class: count.class,
      texts: count.texts,
      ...count.groups,
    }))
  );
  console.log("Groups");
  console.table(report.groups);
  console.log("Texts in a class that must be empty");
  console.table(report.defects);
}

// --- the guard: no stored text in the repository -------------------------------------------------

/** A paragraph as the guard compares it: every run of whitespace one space, the ends trimmed. A
 * file that re-wrapped a stored paragraph still holds it. */
export function normalizeParagraph(paragraph: string): string {
  return paragraph.replace(/\s+/gu, " ").trim();
}

export function paragraphs(markdown: string): string[] {
  return markdown
    .split(/\n[ \t]*\n/u)
    .map(normalizeParagraph)
    .filter((paragraph) => paragraph.length >= MIN_STORED_PARAGRAPH);
}

/** Where one stored paragraph came from. The paragraph itself is not kept: for a corpus of this
 * size that would be the whole of production's prose in memory, and the head it is indexed by
 * already names it. */
export interface StoredParagraph {
  readonly id: string;
  readonly group: Group;
}

/**
 * Every stored paragraph by its first MIN_STORED_PARAGRAPH characters, so one file is searched in
 * one pass over its own characters rather than once for each of a hundred thousand paragraphs.
 * That head is what a file is held to: that many characters of production's prose, run together,
 * is a quotation however the file goes on after them.
 */
export function storedParagraphs(texts: Iterable<StoredText>): Map<string, StoredParagraph[]> {
  const index = new Map<string, StoredParagraph[]>();
  for (const stored of texts) {
    for (const paragraph of paragraphs(stored.markdown)) {
      const head = paragraph.slice(0, MIN_STORED_PARAGRAPH);
      const holders = index.get(head);
      if (holders === undefined) index.set(head, [{ id: stored.id, group: stored.group }]);
      else if (!holders.some((holder) => holder.id === stored.id)) {
        holders.push({ id: stored.id, group: stored.group });
      }
    }
  }
  return index;
}

export interface StoredTextHit {
  readonly path: string;
  /** The stored text the paragraph came from. */
  readonly id: string;
  readonly group: Group;
  /** Where in the file the match begins, in normalised characters. */
  readonly offset: number;
}

/** Every stored paragraph the file opens, wherever it stands: each window of the file's
 * normalised text is looked up, so a paragraph quoted inside a longer one is found too. */
export function storedTextIn(
  path: string,
  content: string,
  index: ReadonlyMap<string, readonly StoredParagraph[]>
): StoredTextHit[] {
  const normalized = normalizeParagraph(content);
  const hits: StoredTextHit[] = [];
  const seen = new Set<string>();
  for (let offset = 0; offset + MIN_STORED_PARAGRAPH <= normalized.length; offset++) {
    const holders = index.get(normalized.slice(offset, offset + MIN_STORED_PARAGRAPH));
    if (holders === undefined) continue;
    for (const stored of holders) {
      if (seen.has(stored.id)) continue;
      seen.add(stored.id);
      hits.push({ path, id: stored.id, group: stored.group, offset });
    }
  }
  return hits;
}

function checkNoStoredText(files: readonly string[], corpus: string): number {
  const index = storedParagraphs(storedTexts(corpus));
  const hits = files.flatMap((path) => storedTextIn(path, readFileSync(path, "utf8"), index));
  for (const hit of hits) {
    console.error(
      `${hit.path}: holds a paragraph of the stored text ${hit.id} (${hit.group}), ` +
        `at character ${hit.offset} of the file's text`
    );
  }
  console.log(
    `--check-no-stored-text: ${files.length} file${files.length === 1 ? "" : "s"} against ` +
      `${index.size} stored paragraphs ` +
      `of at least ${MIN_STORED_PARAGRAPH} characters, from ${corpus}: ` +
      `${hits.length === 0 ? "no stored text" : `${hits.length} hits`}`
  );
  return hits.length === 0 ? 0 : 1;
}

// --- the run ---------------------------------------------------------------------------------

function parseArguments(argv: readonly string[]): RunOptions {
  const { values } = parseArgs({
    args: [...argv],
    options: {
      project: { type: "string", multiple: true },
      corpus: { type: "string" },
      work: { type: "string" },
      rate: { type: "string" },
      json: { type: "boolean" },
      "no-fetch": { type: "boolean" },
      "fetch-only": { type: "boolean" },
      "check-no-stored-text": { type: "string", multiple: true },
    },
    strict: true,
  });
  const work = values.work ?? join(process.env.TMPDIR ?? "/tmp", "display-read-census");
  const rate = values.rate === undefined ? DEFAULT_RATE : Number(values.rate);
  if (!Number.isFinite(rate) || rate <= 0 || rate > DEFAULT_RATE) {
    throw new Error(
      `--rate must be a positive number of requests a second, at most ${DEFAULT_RATE}`
    );
  }
  const checkFiles = values["check-no-stored-text"] ?? [];
  if (checkFiles.includes("")) throw new Error("--check-no-stored-text requires a file path");
  return {
    json: values.json === true,
    fetch: values["no-fetch"] !== true && checkFiles.length === 0,
    fetchOnly: values["fetch-only"] === true,
    projects: values.project ?? [],
    corpus: values.corpus ?? join(work, "corpus.jsonl"),
    work,
    rate,
    checkFiles,
  };
}

async function dispatchConfig(): Promise<DispatchConfig> {
  const { dispatch: resolution, warnings } = await sessionDispatchSettings(
    sessionConfigFile("command", process.env),
    process.env,
    { cwd: process.cwd() }
  );
  // A checkout's OpenCode-era file, which is not read, is said on every run while it is there.
  for (const warning of warnings) console.error(`dispatch: ${warning}`);
  if (!resolution.enabled) {
    throw new Error(
      resolution.error === null
        ? `Dispatch is not configured: ${resolution.notice}`
        : `dispatch config: ${resolution.error}`
    );
  }
  return resolution;
}

async function main(options: RunOptions): Promise<number> {
  mkdirSync(options.work, { recursive: true });
  const corpus = new Corpus(options.corpus);
  if (options.checkFiles.length > 0) {
    return checkNoStoredText(options.checkFiles, options.corpus);
  }
  if (options.fetch) {
    const config = await dispatchConfig();
    const rate = new Rate(options.rate);
    const projects =
      options.projects.length > 0
        ? options.projects
        : (await get<{ key: string }[]>(config, "/api/v1/projects", rate, { requests: 0 })).map(
            (project) => project.key
          );
    console.error(`census: ${projects.length} projects into ${options.corpus}`);
    await readCorpus(config, corpus, projects, rate);
  }
  if (options.fetchOnly) {
    console.error(
      `census: ${corpus.newest.size} units, ` +
        `${corpus.records.reduce((total, unit) => total + unit.requests, 0)} requests, in ${options.corpus}`
    );
    // A unit the server would not answer stays to be read: the same run over the same corpus
    // reads each again, and the fetch is whole only once none is left.
    const failed = corpus.failed();
    if (failed === 0) return 0;
    console.error(`census: ${failed} units failed`);
    return 1;
  }
  const started = Date.now();
  const classed = await classifyCorpus(options.corpus, options.work);
  const report = censusReport(classed, corpus.records, (Date.now() - started) / 1000);
  // One object and nothing else on stdout under --json, so a program can read the whole of it.
  if (options.json) console.log(JSON.stringify(report));
  else printReport(report);
  return 0;
}

if (import.meta.main) process.exit(await main(parseArguments(Bun.argv.slice(2))));
