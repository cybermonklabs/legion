// closed.ts - the closed vocabulary a counts-only report labels its differences with.
//
// A counts-only report reads stored texts, so nothing it prints may hold a text, an id, a message
// or any word a text supplied. Every name it prints is one of these, and `other` otherwise:
//
//   - an input class: a stored-text class of production.sh, or a source collect-inputs.ts names;
//   - a field: a caller's answer, `read:<policy>`, `fact:<source fact>`, `write:<part>`, `decode`;
//   - a difference label, built from a difference's class only where every part of it is closed:
//       node paragraph→code_block            two node types the editor's schema declares
//       content of bullet_list +list_item    a node type gained (+) or lost (-) under another
//       mark -strong +emphasis               mark names of the schema, lost (-) and gained (+)
//       mark attribute link                  a mark of the schema whose attributes changed
//       attribute code_block.language        a node type and attribute names of the schema
//       refusal none→ErrBlockHTML+ErrSchema  a refusal's kind before→after (closedRefusal)
//       fact field Headings.Start            the field of a source fact that changed (FACT_FIELDS)
//       spelling escape/literal              the kinds of a writing's differing places
//       rule R3, rule R2 U+FFFD, rule R7      the requirement of a kind (b) rule
//       text changed, value changed, ...     the fixed labels of FIXED
//
// A refusal's kind is pmdoc's exported sentinel errors (`ErrSchema`), else the Go type of the
// error (`*pmdoc.MarkNotAllowedError`), else `panic`, else `refusal`; never its message.
import type { Schema } from "prosemirror-model";
import {
  CRLF_POSITIONS,
  crlfClass,
  crlfLabel,
  LONE_CR_CLASS,
  LONE_CR_LABEL,
} from "./crlf-positions.ts";

export const OTHER = "other";

export interface Vocabulary {
  nodes: Set<string>;
  marks: Set<string>;
  attributes: Set<string>;
}

/** Every node type, mark name and attribute name `schema` declares, typed blocks included. */
export function vocabularyOf(schema: Schema): Vocabulary {
  const vocabulary: Vocabulary = { nodes: new Set(), marks: new Set(), attributes: new Set() };
  for (const [name, type] of Object.entries(schema.nodes)) {
    vocabulary.nodes.add(name);
    for (const attribute of Object.keys(type.spec.attrs ?? {})) {
      vocabulary.attributes.add(attribute);
    }
  }
  for (const [name, type] of Object.entries(schema.marks)) {
    vocabulary.marks.add(name);
    for (const attribute of Object.keys(type.spec.attrs ?? {})) {
      vocabulary.attributes.add(attribute);
    }
  }
  return vocabulary;
}

/** The classes compare.ts writes that carry nothing of an input, each with its label. */
const FIXED: Record<string, string> = {
  text: "text changed",
  differs: "tree changed",
  "value differs": "value changed",
  "encoding differs, trees equal": "encoding changed, trees equal",
  "the base writes no display JSON": "no display JSON at the base",
  "the candidate writes no display JSON": "no display JSON at the candidate",
  "the base's writing does not read back": "read-back refused at the base",
  "the candidate's writing does not read back": "read-back refused at the candidate",
  "the base refuses to write": "writing refused at the base",
  "the candidate refuses to write": "writing refused at the candidate",
  "the candidate cannot take the tree": "tree refused at the candidate",
  "refusal ErrRenderTooLarge became none: the candidate's writing fits the document bound":
    "refusal ErrRenderTooLarge→none, writing within the document bound",
  "display: the whole text drawn literal where the base read its blocks alone":
    "display drawn whole as literal text where the base read its blocks alone",
  "mark: a delimiter run beside U+FEFF the candidate reads as flanking and the base as text":
    "delimiter run beside U+FEFF a mark at the candidate, text at the base",
  "node: a fence whose info string holds a character reference, code at the candidate and text at the base":
    "fence with a character reference in its info string, code at the candidate, text at the base",
  ...Object.fromEntries(
    CRLF_POSITIONS.map((position) => [crlfClass(position), crlfLabel(position)])
  ),
  [LONE_CR_CLASS]: LONE_CR_LABEL,
  "broker extract text differs": "broker extract changed",
  "cut split refusal changed": "cut split refusal changed",
  "cut block split changed": "cut block split changed",
  "cut refusal changed": "cut refusal changed",
  "cut text tree changed": "cut text tree changed",
  "cut typed block fields changed": "cut typed block fields changed",
  "cut in-place tree changed": "cut in-place tree changed",
  "cut trailing whitespace-only code lines": "cut trailing whitespace-only code lines",
};

/** The field names of the source facts the dumps write (dump_test.go's api files): the Go
 *  struct fields of pmdoc's and text's fact types, and the keys the api files name. */
const FACT_FIELDS = new Set([
  ...["Headings", "TypedBlocks", "LineStart", "Start", "End", "Within", "ContainerEnd"],
  ...["Path", "Type", "SavedID", "Typed", "From", "To", "Attributes", "name", "value", "kind"],
  ...["ID", "CopiedFrom", "card", "found", "Position", "Done", "Total", "marker", "width"],
  ...["Kind", "Level", "Number", "Other", "checked", "Bytes", "Elements", "Counted", "Block"],
  ...["Offset", "InCode", "Item", "IssueKey", "Project", "Session", "Document", "Pin"],
  ...["offsets", "same_markdown", "ends", "flags", "span_cells", "incremental", "Line", "Answer"],
  ...["24", "80", "280"],
  ...["carried", "state", "origin"],
]);

/** The packages whose Go error types a refusal kind may name. */
const ERROR_PACKAGES = new Set([
  "pmdoc",
  "docs",
  "errors",
  "fmt",
  "json",
  "strconv",
  "text",
  "mentions",
]);
const SENTINEL = /^Err[A-Z][A-Za-z0-9]*$/;
const GO_TYPE = /^\*?([a-z][a-z0-9]*)\.[A-Za-z_][A-Za-z0-9_]*$/;
const SPELLING_PART =
  /^[+-]?(escape|reference|literal|empty-link|whitespace|mixed|rewritten)(\/(escape|reference|literal|empty-link))?$/;

export interface RefusalKindSource {
  classes?: string[];
  types?: string[];
  panic?: boolean;
}

/** A refusal's kind: its sentinel errors joined by `+`; else the first of its Go error types
 *  that is pmdoc's own, else the outermost; else `panic` or `refusal`. Never its message. */
export function closedRefusal(refusal: RefusalKindSource): string {
  if (refusal.panic) return "panic";
  const sentinels = (refusal.classes ?? []).filter((name) => SENTINEL.test(name));
  if (sentinels.length > 0) return sentinels.join("+");
  const types = (refusal.types ?? []).filter((name) => {
    const type = GO_TYPE.exec(name);
    return type !== null && ERROR_PACKAGES.has(type[1] as string);
  });
  return types.find((name) => name.includes("pmdoc.")) ?? types[0] ?? "refusal";
}

/** The requirement a kind (b) rule's class names, as a closed label. */
function ruleLabel(rule: string): string | undefined {
  const requirement = /\bR([1-9])\b/.exec(rule)?.[0];
  if (!requirement) return undefined;
  const check = rule.startsWith("the write's read-back check passes") ? " write-check" : "";
  let variant = "";
  if (requirement === "R2") {
    if (rule.includes("U+FFFD")) variant = " U+FFFD";
    else if (rule.includes("held with _")) variant = " underscore";
  }
  return `rule ${requirement}${variant}${check}`;
}

/** Whether `kind` is a refusal kind closedRefusal writes, or `none`. */
function refusalKind(kind: string): boolean {
  if (kind === "none" || kind === "panic" || kind === "refusal") return true;
  if (kind.split("+").every((part) => SENTINEL.test(part))) return true;
  const type = GO_TYPE.exec(kind);
  return type !== null && ERROR_PACKAGES.has(type[1] as string);
}

/** compare.ts's refusal classes, each with the groups that hold the kind before and after (0
 *  for none). */
const REFUSALS: [RegExp, number, number][] = [
  [/^refusal (\S+) became (\S+)$/, 1, 2],
  [/^the base refuses \((\S+)\), the candidate reads$/, 1, 0],
  [/^the candidate refuses \((\S+)\), the base reads$/, 0, 1],
  [/^the base refuses \((\S+)\)$/, 1, 0],
  [/^the candidate refuses \((\S+)\)$/, 0, 1],
  [/^the base cannot take the tree \((\S+)\)$/, 1, 0],
];

/** The closed label of a difference compare.ts classed as `name` (of kind `kind`), or `other`
 *  where any part of the class is outside the vocabulary. */
export function closedLabel(name: string, kind: string, vocabulary: Vocabulary): string {
  if (kind === "b") return ruleLabel(name) ?? OTHER;
  const fixed = FIXED[name];
  if (fixed !== undefined) return fixed;
  for (const [pattern, before, after] of REFUSALS) {
    const match = pattern.exec(name);
    if (!match) continue;
    const left = before === 0 ? "none" : (match[before] as string);
    const right = after === 0 ? "none" : (match[after] as string);
    return refusalKind(left) && refusalKind(right) ? `refusal ${left}→${right}` : OTHER;
  }
  const node = /^node (\S+)≠(\S+)$/.exec(name);
  if (node) {
    const before = node[1] as string;
    const after = node[2] as string;
    return vocabulary.nodes.has(before) && vocabulary.nodes.has(after)
      ? `node ${before}→${after}`
      : OTHER;
  }
  const marks = /^marks ((?:[-+][^-+\s]+)+)$/.exec(name);
  if (marks) {
    const changes = (marks[1] as string).match(/[-+][^-+\s]+/g) ?? [];
    return changes.every((change) => vocabulary.marks.has(change.slice(1)))
      ? `mark ${changes.join(" ")}`
      : OTHER;
  }
  const markAttribute = /^mark attrs (\S+)$/.exec(name);
  if (markAttribute) {
    const mark = markAttribute[1] as string;
    return vocabulary.marks.has(mark) ? `mark attribute ${mark}` : OTHER;
  }
  const attribute = /^attrs ([^.\s]+)\.(\S+)$/.exec(name);
  if (attribute) {
    const type = attribute[1] as string;
    const names = (attribute[2] as string).split(",");
    return vocabulary.nodes.has(type) && names.every((each) => vocabulary.attributes.has(each))
      ? `attribute ${type}.${names.join(",")}`
      : OTHER;
  }
  const content = /^content of (\S+) ([-+])(\S+)$/.exec(name);
  if (content) {
    const parent = content[1] as string;
    const child = content[3] as string;
    return vocabulary.nodes.has(parent) && vocabulary.nodes.has(child)
      ? `content of ${parent} ${content[2]}${child}`
      : OTHER;
  }
  const fact = /^value differs: (\S+)$/.exec(name);
  if (fact) {
    const path = (fact[1] as string).split(".");
    return path.every((part) => FACT_FIELDS.has(part)) ? `fact field ${path.join(".")}` : OTHER;
  }
  const spelling =
    /^spelling(?: under the pending kind \(a\) rule|, read-backs equal): (\S+)$/.exec(name);
  if (spelling) {
    const parts = (spelling[1] as string).split(",");
    return parts.every((part) => SPELLING_PART.test(part)) ? `spelling ${spelling[1]}` : OTHER;
  }
  return OTHER;
}

/** The stored-text classes of production.sh. */
export const PRODUCTION_CLASSES = [
  "production:document-latest",
  "production:document-approved",
  "production:comment",
  "production:reply",
  "production:message",
  "production:ask",
  "production:priority-description",
];

const INPUT_CLASS =
  /^(corpus|corpus-display|corpus-errors|splices|tests:(go|json|ts)|item-corpus:(openers|tabs|random))$/;
const GENERATED_CLASS = /^(fixture|probe|gen|attention):[a-z0-9:-]+$/;

/** An input class as a counts-only report prints it. */
export function closedInputClass(name: string): string {
  if (PRODUCTION_CLASSES.includes(name)) return name;
  return INPUT_CLASS.test(name) || GENERATED_CLASS.test(name) ? name : OTHER;
}

/** A field as a counts-only report prints it: a name the dumps' own code wrote. */
export function closedField(name: string): string {
  if (/^controlled:(rebuild_tree|rebuild_markdown|approval_carry)$/.test(name)) return name;
  return /^((read|fact|write|edit|cut):[a-z0-9_]+|decode)$/.test(name) ? name : OTHER;
}
