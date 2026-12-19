import { expect, test } from "bun:test";
import { DOMSerializer, type Mark, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type EditorState, TextSelection, type Transaction } from "@milkdown/kit/prose/state";
import { canJoin, canSplit } from "@milkdown/kit/prose/transform";
import type { DecorationSet, EditorView } from "@milkdown/kit/prose/view";
import type { RenderSpecWithAttrs } from "../src/display-decorations";
import type {
  EditorReferences,
  OfferedReference,
  ProofEditorHandle,
  ReferenceCandidate,
  ReferenceTarget,
} from "../src/lib";
import { referenceDecorationsPlugin } from "../src/reference-decorations";
import { drawReferenceTitle, serializeWithTitles } from "../src/reference-titles";
import { withMarksEditor } from "./marks-editor";
import { seeded } from "./seeded";
import { endOfParagraph, withTwoEditors } from "./two-editors";

/** A stand-in for the host's reader: a `dispatch://` address, an `http(s)://` address, an issue
 *  key or a `#id` (`#` and its whole run of id characters), each keyed by its own text, as the
 *  host keys a candidate by the words the author wrote. */
function readReferences(text: string): ReferenceCandidate[] {
  return Array.from(
    text.matchAll(/dispatch:\/\/[^\s<`]+|https?:\/\/[^\s<`]+|\b[A-Z]+-\d+\b|#[A-Za-z0-9_-]+/g),
    (match) => ({
      end: match.index + match[0].length,
      key: match[0],
      start: match.index,
    })
  );
}

/** An issue as the host answers one: drawn as its status mark and its key, with its key, its
 *  status's words and its title as its accessible name. */
const CORE_1: ReferenceTarget = {
  href: "dispatch://CORE-1",
  label: "CORE-1, In progress, Fix the thing",
  status: "in_progress",
  title: "CORE-1",
};
const Q2: ReferenceTarget = { href: "dispatch://CORE-1/ask/q2-uuid", title: "Which way?" };

/** What the editor draws for `CORE_1`: the mark, which holds no words, then a space and the key. */
const CORE_1_DRAWN = { href: "dispatch://CORE-1", text: " CORE-1" };

/** A stand-in for the host's status mark: an element of the view's document naming the status it
 *  marks, with no words of its own, as the host's mark has none. One identity, as the host's. */
function statusMark(document: Document, status: string): Element {
  const mark = document.createElement("i");
  mark.dataset.statusMark = status;
  return mark;
}

/** The host's side of the titles: what it last handed the editor, every text the editor read
 *  through it, and every set of references the editor offered, each split into the keys its
 *  plain candidates name and the keys its mentions name. */
interface TestHost {
  readonly references: EditorReferences;
  /** Each block of text the editor read, in order, so a test says what an edit read again. */
  readonly reads: string[];
  readonly reported: string[][];
  readonly mentioned: string[][];
}

/** A host whose `scan` and `onKeys` keep one identity each, as a host that memoizes them does,
 *  so a fresh set of targets alone never makes the editor read the document again. */
function hostReferences(): TestHost {
  const reads: string[] = [];
  const reported: string[][] = [];
  const mentioned: string[][] = [];
  return {
    mentioned,
    references: {
      mentions: new Map(),
      onKeys: (keys: readonly OfferedReference[]) => {
        reported.push(keys.filter((offered) => !offered.mention).map((offered) => offered.key));
        mentioned.push(keys.filter((offered) => offered.mention).map((offered) => offered.key));
      },
      scan: (text) => {
        reads.push(text);
        return readReferences(text);
      },
      statusMark,
      targets: new Map(),
    },
    reads,
    reported,
  };
}

/** Hands the editor what the host has resolved, as a host pushing a fresh value with the same
 *  reader does: one `EditorReferences` carries the whole of both maps and replaces the last one.
 *  `resolved` answers the plain candidates, and `mentions` what a mention of a key draws. */
function resolve(
  handle: { setReferences(references: EditorReferences | null): void },
  host: TestHost,
  resolved: Record<string, ReferenceTarget | null>,
  mentions: Record<string, ReferenceTarget | null> = {}
): void {
  handle.setReferences({
    ...host.references,
    mentions: new Map(Object.entries(mentions)),
    targets: new Map(Object.entries(resolved)),
  });
}

function titles(view: EditorView): Array<{ href: string | undefined; text: string }> {
  return Array.from(view.dom.querySelectorAll<HTMLElement>("a.dispatch-reference"), (link) => ({
    href: link.dataset.dispatchHref,
    text: link.textContent ?? "",
  }));
}

function hidden(view: EditorView): string[] {
  return Array.from(
    view.dom.querySelectorAll(".dispatch-reference-text"),
    (span) => span.textContent ?? ""
  );
}

/** Focuses or blurs the editor as the browser does: ProseMirror offers the event to every
 *  plugin's handler first. happy-dom delivers no synthetic focus event to ProseMirror's listener,
 *  so the test makes the call itself. */
function setFocus(view: EditorView, focused: boolean): void {
  const event = new window.FocusEvent(focused ? "focus" : "blur");
  view.someProp("handleDOMEvents", (handlers) => {
    handlers[focused ? "focus" : "blur"]?.(view, event);
  });
}

function select(view: EditorView, from: number, to = from): void {
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
}

/** One candidate the plugin holds, as a test compares two sets of them: its range, its key,
 *  whether it is a mention, and the marks its title is drawn inside. */
interface HeldCandidate {
  readonly from: number;
  readonly to: number;
  readonly key: string;
  readonly mention: boolean;
  readonly marks: readonly unknown[];
}

/** The candidates the plugin holds for the editor's document, in document order. `$prose` gives
 *  out the plugin's key, which every editor's copy of the plugin shares. */
function heldCandidates(view: EditorView): HeldCandidate[] {
  const held = referenceDecorationsPlugin.key()?.getState(view.state) as
    | { readonly candidates: DecorationSet }
    | undefined;
  if (held === undefined) throw new Error("the editor holds no reference candidates");
  return held.candidates
    .find()
    .map((candidate) => ({
      from: candidate.from,
      key: candidate.spec.key,
      marks: candidate.spec.marks.map((mark: Mark) => mark.toJSON()),
      mention: candidate.spec.mention,
      to: candidate.to,
    }))
    .sort((left, right) => left.from - right.from);
}

function heldKeys(view: EditorView): string[] {
  return heldCandidates(view).map((candidate) => candidate.key);
}

/** Expects the candidates the plugin carried through the changes since it last read the whole
 *  document to be those a fresh read of it finds. The same reader under a new identity is a new
 *  reader to the plugin (`EditorReferences.scan`), so the plugin reads every text block again in
 *  place of what it carried, and carries that read from here on. */
function expectCarriedAsRead(
  handle: ProofEditorHandle,
  references: EditorReferences,
  message?: string
): void {
  const carried = heldCandidates(handle.view);
  handle.setReferences({ ...references, scan: (text) => references.scan(text) });
  expect(carried, message).toEqual(heldCandidates(handle.view));
}

/** Each text block of `doc`, with the position before it. */
function textBlocks(doc: ProseMirrorNode): Array<{ node: ProseMirrorNode; pos: number }> {
  const blocks: Array<{ node: ProseMirrorNode; pos: number }> = [];
  doc.descendants((node, pos) => {
    if (node.isTextblock) blocks.push({ node, pos });
    return !node.isTextblock;
  });
  return blocks;
}

/** Each position between two blocks that a join makes one block of: two text blocks, two list
 *  items, two lists. */
function joinPoints(doc: ProseMirrorNode): number[] {
  const points: number[] = [];
  doc.descendants((node, pos) => {
    if (node.isInline) return false;
    if (canJoin(doc, pos)) points.push(pos);
    return !node.isTextblock;
  });
  return points;
}

/** The document the generated changes start from: a block of each kind the reader reads, each
 *  holding references of each kind it finds, beside a code span, a code block and a link whose
 *  words are their author's, which hold none. */
const GENERATED_START = [
  "# Plan for CORE-1 and #q2",
  "Intro cites CORE-2, #q3 and dispatch://CORE-4/spec here.",
  "- First item names AB-12 twice: AB-12",
  "- Second names [dispatch://CORE-5](dispatch://CORE-5), [my words](dispatch://CORE-6) and `CORE-7`",
  "> Quoted CORE-8 beside [@dana](dispatch://person/dana)",
  "```\nCORE-9 in code\n```",
  "Last block cites XY-3 and #end.",
].join("\n\n");

/** What a generated change types: words that make a key, lengthen one, cut one apart, or hold
 *  none. */
const TYPED = ["CORE-", "7", " ", "x", "#q", " CORE-42 ", "dispatch://CORE-3/spec", "-", "AB-1"];

/** The marks a generated change adds: two that only change the marks a title is drawn inside,
 *  and two that mask the words they cover. */
const ADDED_MARKS = ["strong", "emphasis", "inlineCode", "link"] as const;

interface GeneratedChange {
  /** What the change does, for the message of a failure. */
  readonly change: string;
  readonly transaction: Transaction;
}

/** One change to `state`'s document that `next` picks: a block that holds references added,
 *  words typed into a block, words deleted inside one block or across two, a block split, two
 *  blocks joined, a top-level block deleted, or a mark added over some words. */
function randomChange(state: EditorState, next: (count: number) => number): GeneratedChange {
  const { doc, schema, tr } = state;
  const blocks = textBlocks(doc);
  const index = next(blocks.length);
  const { node, pos } = blocks[index];
  const end = pos + 1 + node.content.size;
  const at = pos + 1 + next(node.content.size + 1);
  const typing = (): GeneratedChange => {
    const words = TYPED[next(TYPED.length)];
    return { change: `types "${words}" at ${at}`, transaction: tr.insertText(words, at) };
  };
  switch (next(7)) {
    case 0: {
      const before = doc.resolve(0).posAtIndex(next(doc.childCount + 1));
      const words = `Added CORE-${10 + next(90)} and #a${next(10)}`;
      return {
        change: `adds the block "${words}" at ${before}`,
        transaction: tr.insert(before, schema.nodes.paragraph.create(null, schema.text(words))),
      };
    }
    case 1:
      return typing();
    case 2: {
      // To a point a few characters on in the same block, or into the next block, which leaves
      // one block of what the deletion keeps of both.
      const other = blocks[index + next(Math.min(2, blocks.length - index))];
      const to =
        other === blocks[index]
          ? Math.min(end, at + 1 + next(8))
          : other.pos + 1 + next(other.node.content.size + 1);
      return { change: `deletes from ${at} to ${to}`, transaction: tr.delete(at, to) };
    }
    case 3:
      return canSplit(doc, at)
        ? { change: `splits the block at ${at}`, transaction: tr.split(at) }
        : typing();
    case 4: {
      const joins = joinPoints(doc);
      if (joins.length === 0) return typing();
      const join = joins[next(joins.length)];
      return { change: `joins the blocks at ${join}`, transaction: tr.join(join) };
    }
    case 5: {
      if (doc.childCount === 1) return typing();
      const child = next(doc.childCount);
      const from = doc.resolve(0).posAtIndex(child);
      return {
        change: `deletes top-level block ${child}`,
        transaction: tr.delete(from, from + doc.child(child).nodeSize),
      };
    }
    default: {
      const name = ADDED_MARKS[next(ADDED_MARKS.length)];
      const to = Math.min(end, at + 1 + next(10));
      const mark =
        name === "link"
          ? schema.marks.link.create({ href: "dispatch://CORE-9" })
          : schema.marks[name].create();
      return { change: `adds ${name} from ${at} to ${to}`, transaction: tr.addMark(at, to, mark) };
    }
  }
}

test("a resolved candidate is drawn as its title and an unresolved one as its stored text", async () => {
  const host = hostReferences();
  await withMarksEditor("See CORE-1, CORE-2 and #q2 here.", ({ handle, view }) => {
    handle.setReferences(host.references);
    expect(host.reported).toEqual([["#q2", "CORE-1", "CORE-2"]]);
    expect(titles(view)).toEqual([]);

    resolve(handle, host, { "#q2": Q2, "CORE-1": CORE_1, "CORE-2": null });

    expect(titles(view)).toEqual([
      CORE_1_DRAWN,
      { href: "dispatch://CORE-1/ask/q2-uuid", text: "Which way?" },
    ]);
    // CORE-2 resolved to nothing, so the words the author wrote still stand.
    expect(hidden(view)).toEqual(["CORE-1", "#q2"]);
    expect(view.dom.textContent).toContain("CORE-2");
    // An issue is drawn as the host's mark of its status, then its key, and named by the host's
    // label; a target that names no status draws no mark and keeps its words as its name.
    const [issue, question] = Array.from(view.dom.querySelectorAll("a.dispatch-reference"));
    expect(issue?.firstElementChild?.getAttribute("data-status-mark")).toBe("in_progress");
    expect(issue?.firstChild).toBe(issue?.firstElementChild ?? null);
    expect(issue?.getAttribute("aria-label")).toBe("CORE-1, In progress, Fix the thing");
    expect(issue?.querySelector("strong")).toBeNull();
    expect(question?.querySelector("[data-status-mark]")).toBeNull();
    expect(question?.hasAttribute("aria-label")).toBe(false);
  });
});

// The host reads an issue's status again when it changes and hands the editor the new answer,
// so the drawn title takes the new mark and the new name in place.
test("a target's new status redraws its mark and its name", async () => {
  const host = hostReferences();
  await withMarksEditor("See CORE-1 here.", ({ handle, view }) => {
    handle.setReferences(host.references);
    resolve(handle, host, { "CORE-1": CORE_1 });
    const drawn = () => {
      const title = view.dom.querySelector("a.dispatch-reference");
      return {
        label: title?.getAttribute("aria-label"),
        marks: Array.from(title?.querySelectorAll("[data-status-mark]") ?? [], (mark) =>
          mark.getAttribute("data-status-mark")
        ),
        text: title?.textContent,
      };
    };
    expect(drawn()).toEqual({
      label: "CORE-1, In progress, Fix the thing",
      marks: ["in_progress"],
      text: " CORE-1",
    });

    resolve(handle, host, {
      "CORE-1": { ...CORE_1, label: "CORE-1, Done, Fix the thing", status: "done" },
    });
    expect(drawn()).toEqual({
      label: "CORE-1, Done, Fix the thing",
      marks: ["done"],
      text: " CORE-1",
    });
  });
});

test("a title that stands for fewer characters than its candidate hides only those", async () => {
  const host = hostReferences();
  await withMarksEditor("See #q2- now.", ({ handle, view }) => {
    handle.setReferences(host.references);
    // The host's question is q2, so its title stands for `#q2` and the `-` is the author's.
    resolve(handle, host, { "#q2-": { ...Q2, length: 3 } });

    expect(titles(view)).toEqual([{ href: "dispatch://CORE-1/ask/q2-uuid", text: "Which way?" }]);
    expect(hidden(view)).toEqual(["#q2"]);
    expect(view.dom.textContent).toContain("-");

    // "See #q2- now." opens its paragraph at 0: `#q2` is 5 to 8 and the `-` 8 to 9. A caret
    // after the `-` touches no title; one at the title's end does.
    setFocus(view, true);
    select(view, 9);
    expect(hidden(view)).toEqual(["#q2"]);
    select(view, 8);
    expect(titles(view)).toEqual([]);
  });
});

// What the clamp in `drawnEnd` stops. The host resolves a key from the text the editor reported,
// and its answer arrives a render later; a target naming more characters than the candidate
// holds must hide none of the words beside it, and the caret that reveals the stored text must
// land on the same range the title was drawn over, or the text stays hidden while it is typed in.
test("a title that names more characters than its candidate holds is drawn no further than it", async () => {
  const host = hostReferences();
  await withMarksEditor("See #q2 now.", ({ handle, view }) => {
    handle.setReferences(host.references);
    resolve(handle, host, { "#q2": { ...Q2, length: 9 } });

    expect(titles(view)).toEqual([{ href: "dispatch://CORE-1/ask/q2-uuid", text: "Which way?" }]);
    expect(hidden(view)).toEqual(["#q2"]);
    expect(view.dom.textContent).toContain("now.");

    // `#q2` is 5 to 8: a caret at its end reveals it, which it cannot do unless the drawn range
    // ends there too.
    setFocus(view, true);
    select(view, 8);
    expect(titles(view)).toEqual([]);
    expect(hidden(view)).toEqual([]);
  });
});

test("the stored text shows while the focused editor's selection touches the reference", async () => {
  const host = hostReferences();
  await withMarksEditor("See CORE-1 here.", ({ handle, view }) => {
    handle.setReferences(host.references);
    resolve(handle, host, { "CORE-1": CORE_1 });
    // "See CORE-1 here." opens its paragraph at 0: its text starts at 1, so CORE-1 is 5 to 11.
    const drawn = [CORE_1_DRAWN];

    select(view, 7);
    expect(titles(view)).toEqual(drawn);

    setFocus(view, true);
    expect(titles(view)).toEqual([]);
    expect(hidden(view)).toEqual([]);

    for (const caret of [5, 11]) {
      select(view, caret);
      expect({ caret, titles: titles(view) }).toEqual({ caret, titles: [] });
    }
    select(view, 2, 6);
    expect(titles(view)).toEqual([]);

    select(view, 13);
    expect(titles(view)).toEqual(drawn);

    select(view, 7);
    setFocus(view, false);
    expect(titles(view)).toEqual(drawn);
  });
});

test("a link whose text is its own address is drawn with its target's title", async () => {
  const host = hostReferences();
  // The autolink shape a document stores: the link's text is its destination.
  await withMarksEditor(
    "See [dispatch://CORE-1/spec](dispatch://CORE-1/spec) here.",
    ({ handle, view }) => {
      handle.setReferences(host.references);
      expect(host.reported).toEqual([["dispatch://CORE-1/spec"]]);
      const spec: ReferenceTarget = { href: "dispatch://CORE-1/spec", title: "spec.md" };
      resolve(handle, host, { "dispatch://CORE-1/spec": spec });

      expect(titles(view)).toEqual([{ href: "dispatch://CORE-1/spec", text: "spec.md" }]);
      expect(hidden(view)).toEqual(["dispatch://CORE-1/spec"]);
      // The title stands beside the anchor, never inside it: a link in a link is no link.
      expect(view.dom.querySelector("a a")).toBeNull();
    }
  );
});

// The same rule a rendered body reads (`@legion/contracts`'s `wordsAreAddress`): a Markdown
// autolink of a bare `www.` address gives its link an `http://` destination its words do not
// write, and those words are still its own address.
test("a link whose words are its own address but for the scheme is drawn with its title", async () => {
  const host = hostReferences();
  const page = "http://www.dispatch.test/issues/CORE-1";
  await withMarksEditor(
    "See [www.dispatch.test/issues/CORE-1](http://www.dispatch.test/issues/CORE-1) here.",
    ({ handle, view }) => {
      handle.setReferences(host.references);
      expect(host.reported).toEqual([[page]]);
      resolve(handle, host, { [page]: CORE_1 });

      expect(titles(view)).toEqual([CORE_1_DRAWN]);
      expect(hidden(view)).toEqual(["www.dispatch.test/issues/CORE-1"]);
    }
  );
});

test("a link whose text its author wrote keeps those words", async () => {
  const host = hostReferences();
  await withMarksEditor("See [the decision](dispatch://CORE-1/spec) here.", ({ handle, view }) => {
    handle.setReferences(host.references);
    expect(host.reported).toEqual([]);
    resolve(handle, host, {
      "dispatch://CORE-1/spec": { href: "dispatch://CORE-1/spec", title: "spec.md" },
      "the decision": { href: "dispatch://CORE-1/spec", title: "spec.md" },
    });

    expect(titles(view)).toEqual([]);
    expect(view.dom.textContent).toContain("the decision");
  });
});

// A mention is a link whose words start with `@`: the plugin offers its address to the host as a
// mention (`OfferedReference.mention`), and draws the host's answer for it in `mentions` - the
// party's current name, so a party renamed since reads as it is called now. The same address
// written as its own link's words is offered as a plain candidate too, and each is drawn by its
// own answer, never by the other's. A link whose words its author wrote another way is never
// offered, whatever it links to.
test("a link whose words are a mention is offered as a mention of its address", async () => {
  const host = hostReferences();
  const agent = "dispatch://agent/s1";
  await withMarksEditor(
    `Ask [@Old name](${agent}), [${agent}](${agent}) and [Old name](${agent}) here.`,
    ({ handle, view }) => {
      handle.setReferences(host.references);
      expect(host.reported).toEqual([[agent]]);
      expect(host.mentioned).toEqual([[agent]]);
      resolve(
        handle,
        host,
        { [agent]: { href: agent, title: "New name" } },
        { [agent]: { href: agent, title: "@New name" } }
      );

      expect(titles(view)).toEqual([
        { href: agent, text: "@New name" },
        { href: agent, text: "New name" },
      ]);
      expect(hidden(view)).toEqual(["@Old name", agent]);
      expect(view.dom.textContent).toContain("and Old name here.");
      expect(view.dom.querySelector("a a")).toBeNull();

      // A host that answers the address alone draws no mention over its writer's words.
      resolve(handle, host, { [agent]: { href: agent, title: "New name" } });
      expect(titles(view)).toEqual([{ href: agent, text: "New name" }]);
      expect(view.dom.textContent).toContain("@Old name");
    }
  );
});

// The formatting rule every reader of a record applies (`@legion/contracts`'s
// `dispatch-mentions.ts`), in its three cases. First: a mention's `@` is words its writer wrote,
// never code, so a party's link with code anywhere in its words keeps them - all of them code,
// code that opens them, or code after the sign.
test("a party's link with code anywhere in its words is offered as no mention", async () => {
  const host = hostReferences();
  const agent = "dispatch://agent/s1";
  await withMarksEditor(
    `Ask [\`@x\`](${agent}), [\`@y\` too](${agent}) and [@z \`now\`](${agent}) here.`,
    ({ handle, view }) => {
      handle.setReferences(host.references);
      expect(host.mentioned).toEqual([]);
      resolve(handle, host, {}, { [agent]: { href: agent, title: "@New name" } });

      expect(titles(view)).toEqual([]);
      expect(view.dom.textContent).toContain("Ask @x, @y too and @z now here.");
    }
  );
});

// Second: emphasis, strong or strikethrough over all of a link's words is the same document as
// that formatting around the link, so the link is still a mention, and its title is drawn in
// that formatting - written inside the brackets, around the link, or around the sentence.
test("a party's link whose words are all under one formatting is a mention drawn in it", async () => {
  const host = hostReferences();
  const agent = "dispatch://agent/s1";
  await withMarksEditor(
    `Ask [**@Old**](${agent}), *[@Old](${agent})* and ~~cc [@Old](${agent}) now~~ here.`,
    ({ handle, view }) => {
      handle.setReferences(host.references);
      expect(host.mentioned).toEqual([[agent]]);
      resolve(handle, host, {}, { [agent]: { href: agent, title: "@New name" } });

      expect(titles(view).map((title) => title.text)).toEqual([
        "@New name",
        "@New name",
        "@New name",
      ]);
      expect(hidden(view)).toEqual(["@Old", "@Old", "@Old"]);
      expect(view.dom.querySelector("strong a.dispatch-reference")).not.toBeNull();
      expect(view.dom.querySelector("em a.dispatch-reference")).not.toBeNull();
      expect(view.dom.querySelector("del a.dispatch-reference")).not.toBeNull();
    }
  );
});

// Third: formatting over some of a link's words is the author formatting the words, which are
// then theirs, whichever of them it covers.
test("a party's link whose words are formatted in part is offered as no mention", async () => {
  const host = hostReferences();
  const agent = "dispatch://agent/s1";
  await withMarksEditor(
    `Ask [@Old **name**](${agent}), [*@Old* name](${agent}) and [@Old ~~name~~](${agent}) here.`,
    ({ handle, view }) => {
      handle.setReferences(host.references);
      expect(host.mentioned).toEqual([]);
      resolve(handle, host, {}, { [agent]: { href: agent, title: "@New name" } });

      expect(titles(view)).toEqual([]);
      expect(view.dom.textContent).toContain("Ask @Old name, @Old name and @Old name here.");
    }
  );
});

// A hard break among a link's words cuts them as formatting over a part of them does. The break
// holds no mark, so the link is a run of text on each side of it, which the editor reads as the
// one link it is, as every reader of the record does: the words are the author's, and only the
// plain mention beside it is drawn.
test("a party's link whose words a hard break cuts is offered as no mention", async () => {
  const host = hostReferences();
  const agent = "dispatch://agent/s1";
  await withMarksEditor(
    `Ask [@Old\\\nname](${agent}) and [@Old](${agent}) here.`,
    ({ handle, view }) => {
      handle.setReferences(host.references);
      expect(host.mentioned).toEqual([[agent]]);
      resolve(handle, host, {}, { [agent]: { href: agent, title: "@New name" } });

      expect(titles(view).map((title) => title.text)).toEqual(["@New name"]);
      expect(hidden(view)).toEqual(["@Old"]);
      expect(view.dom.querySelector("br")).not.toBeNull();
    }
  );
});

// A target that opens no page - a person, whom no page shows - is drawn by its title as words,
// not as a link a click or the hover card would follow.
test("a target with no address is drawn as words and no link", async () => {
  const host = hostReferences();
  await withMarksEditor("Ask dispatch://person/dana here.", ({ handle, view }) => {
    handle.setReferences(host.references);
    resolve(handle, host, { "dispatch://person/dana": { title: "dana" } });

    expect(titles(view)).toEqual([]);
    const drawn = view.dom.querySelector("span.dispatch-reference");
    expect(drawn?.textContent).toBe("dana");
    expect(drawn?.hasAttribute("data-dispatch-href")).toBe(false);
    expect(drawn?.getAttribute("role")).toBeNull();
    expect(hidden(view)).toEqual(["dispatch://person/dana"]);
  });
});

test("code spans, code blocks and a link's own words are never candidates", async () => {
  const host = hostReferences();
  await withMarksEditor(
    ["In `CORE-1` and [my words](dispatch://CORE-2) and #q2.", "", "```", "CORE-3 #q4", "```"].join(
      "\n"
    ),
    ({ handle, view }) => {
      handle.setReferences(host.references);
      expect(host.reported).toEqual([["#q2"]]);

      resolve(handle, host, {
        "#q2": Q2,
        "CORE-1": CORE_1,
        "CORE-2": CORE_1,
        "CORE-3": CORE_1,
      });

      expect(titles(view)).toEqual([{ href: "dispatch://CORE-1/ask/q2-uuid", text: "Which way?" }]);
      expect(hidden(view)).toEqual(["#q2"]);
      expect(view.dom.textContent).toContain("my words");
      expect(view.dom.textContent).toContain("CORE-1");
      expect(view.dom.textContent).toContain("CORE-3 #q4");
    }
  );
});

test("drawing titles changes neither the document nor its Markdown", async () => {
  const host = hostReferences();
  const markdown = "See CORE-1 and #q2 and dispatch://CORE-1/spec here.";
  await withMarksEditor(markdown, ({ handle, view }) => {
    const { doc } = view.state;
    const stored = handle.getMarkdown();

    handle.setReferences(host.references);
    resolve(handle, host, {
      "#q2": Q2,
      "CORE-1": CORE_1,
      "dispatch://CORE-1/spec": { href: "dispatch://CORE-1/spec", title: "spec.md" },
    });
    setFocus(view, true);
    select(view, 5);
    select(view, 20);
    setFocus(view, false);
    // A click on a title follows the host's link and leaves the document alone.
    const title = view.dom.querySelector<HTMLElement>("a.dispatch-reference");
    title?.dispatchEvent(new window.MouseEvent("mousedown", { bubbles: true, cancelable: true }));
    title?.dispatchEvent(new window.MouseEvent("click", { bubbles: true, cancelable: true }));

    expect(titles(view)).toHaveLength(3);
    expect(view.state.doc).toBe(doc);
    expect(handle.getMarkdown()).toBe(stored);
  });
});

test("an edit re-reads the text it touched and nothing else", async () => {
  const host = hostReferences();
  await withMarksEditor("See CORE-1 here.\n\nSecond paragraph", ({ handle, view }) => {
    handle.setReferences(host.references);
    expect(host.reads).toEqual(["See CORE-1 here.", "Second paragraph"]);
    resolve(handle, host, { "CORE-1": CORE_1, "CORE-2": null });
    select(view, 14);
    expect(host.reads).toHaveLength(2);

    host.reads.length = 0;
    view.dispatch(view.state.tr.insertText(" CORE-2", 35));
    expect(host.reads).toEqual(["Second paragraph CORE-2"]);
    expect(host.reported.at(-1)).toEqual(["CORE-1", "CORE-2"]);

    // Typing before the reference moves its title along.
    view.dispatch(view.state.tr.insertText("Now ", 1));
    expect(titles(view)).toEqual([CORE_1_DRAWN]);
    expect(hidden(view)).toEqual(["CORE-1"]);

    // Breaking the key apart makes it no candidate.
    view.dispatch(view.state.tr.insertText(" ", 13));
    expect(host.reported.at(-1)).toEqual(["CORE-2"]);
    expect(titles(view)).toEqual([]);
  });
});

// y-prosemirror applies a peer's change as one step that replaces the whole document, so only the
// comparison of the documents before and after says which block the peer typed in: the reader
// reads that block again, and carries every other block's candidates where they were.
test("a peer's typing re-reads only the block it typed in", async () => {
  const host = hostReferences();
  const blocks = Array.from({ length: 40 }, (_, index) => `Block ${index} cites CORE-${index}.`);
  await withTwoEditors(blocks.join("\n\n"), ({ alice, bob, bobHandle, sync }) => {
    sync();
    bobHandle.setReferences(host.references);
    expect(host.reads).toEqual(blocks);

    host.reads.length = 0;
    // The peer types a digit after block 12's key, which makes it another key.
    alice.dispatch(alice.state.tr.insertText("7", endOfParagraph(alice.state.doc, 12) - 1));
    sync();

    expect(host.reads).toEqual(["Block 12 cites CORE-127."]);
    expect(heldKeys(bob)).toContain("CORE-127");
    expect(heldKeys(bob)).not.toContain("CORE-12");
    expectCarriedAsRead(bobHandle, host.references);
  });
});

// A join, a split and a mark each change what a block's words read as, and after each the plugin
// holds what a fresh read of the whole document finds.
test("a join, a split and a mark leave the candidates a fresh read finds", async () => {
  const host = hostReferences();
  await withMarksEditor(
    "Ends with CORE\n\n-12 starts here.\n\nSplit CORE-34 here.\n\nBold CORE-5 and #q6.",
    ({ handle, view }) => {
      handle.setReferences(host.references);
      expect(heldKeys(view)).toEqual(["CORE-34", "CORE-5", "#q6"]);

      // Joining the first two blocks makes one key of the words on either side of the join.
      view.dispatch(view.state.tr.join(view.state.doc.child(0).nodeSize));
      expect(heldKeys(view)).toEqual(["CORE-12", "CORE-34", "CORE-5", "#q6"]);
      expectCarriedAsRead(handle, host.references);

      // Splitting `CORE-34` after its 3 leaves `CORE-3` before the split and no key after it.
      view.dispatch(view.state.tr.split(endOfParagraph(view.state.doc, 1) - "4 here.".length));
      expect(heldKeys(view)).toEqual(["CORE-12", "CORE-3", "CORE-5", "#q6"]);
      expectCarriedAsRead(handle, host.references);

      // Bold over `CORE-5` changes no key, only the marks its title is drawn inside.
      const from = endOfParagraph(view.state.doc, 3) - "CORE-5 and #q6.".length;
      const strong = view.state.schema.marks.strong.create();
      view.dispatch(view.state.tr.addMark(from, from + "CORE-5".length, strong));
      expect(heldCandidates(view)[2]).toMatchObject({ key: "CORE-5", marks: [strong.toJSON()] });
      expectCarriedAsRead(handle, host.references);
    }
  );
});

/** The seeds of the generated runs, one row each. */
const SEEDS = [1, 2, 3, 4, 5, 6];
/** The changes each generated run makes. */
const STEPS = 20;

// Each change of a generated run is made by one of two editors that share one Yjs document, picked
// at random, so it is that editor's own and reaches the other as y-prosemirror's one step over the
// whole document. After every change both editors hold what a fresh read finds, and a failure
// names the seed, the step and the change.
for (const seed of SEEDS) {
  test(`generated changes, local and a peer's, leave the candidates a fresh read finds (seed ${seed})`, async () => {
    const host = hostReferences();
    const next = seeded(seed);
    await withTwoEditors(GENERATED_START, ({ aliceHandle, bobHandle, sync }) => {
      sync();
      const editors = [
        { handle: aliceHandle, name: "alice" },
        { handle: bobHandle, name: "bob" },
      ];
      for (const { handle } of editors) {
        handle.setReferences(host.references);
        expect(heldKeys(handle.view)).toEqual([
          "CORE-1",
          "#q2",
          "CORE-2",
          "#q3",
          "dispatch://CORE-4/spec",
          "AB-12",
          "AB-12",
          "dispatch://CORE-5",
          "CORE-8",
          "dispatch://person/dana",
          "XY-3",
          "#end",
        ]);
      }
      for (let step = 1; step <= STEPS; step += 1) {
        const actor = editors[next(editors.length)];
        const { change, transaction } = randomChange(actor.handle.view.state, next);
        actor.handle.view.dispatch(transaction);
        sync();
        for (const editor of editors) {
          expectCarriedAsRead(
            editor.handle,
            host.references,
            `seed ${seed}, step ${step}: ${editor.name} after ${actor.name} ${change} (${editor === actor ? "its own" : "a peer's"} change)`
          );
        }
      }
    });
  });
}

/** The elements a text's formatting draws (its marks' tags), and the blocks it opens. */
const MARK_TAGS = new Set(["a", "code", "del", "em", "s", "strong"]);
const BLOCK_TAGS = new Set([
  "blockquote",
  "h1",
  "h2",
  "h3",
  "h4",
  "h5",
  "h6",
  "li",
  "ol",
  "p",
  "ul",
]);

/** What a reader sees of the text `root` draws, in order: each block it opens, each run of words
 *  with the formatting it stands in, and each title as its element is drawn, with the formatting
 *  around it. The stored words a title hides are not seen, and neither is what ProseMirror adds of
 *  its own (a widget's `contenteditable` and class, a block's trailing break), so the editor's DOM
 *  and a text drawn before it compare though the two nest their elements differently. */
function seenText(root: Node): string[] {
  const seen: string[] = [];
  let run: { formatting: string; words: string } | undefined;
  const endRun = (): void => {
    if (run !== undefined) seen.push(`${run.formatting}|${run.words}`);
    run = undefined;
  };
  const walk = (node: Node, marks: readonly string[]): void => {
    if (node.nodeType === node.TEXT_NODE) {
      const words = node.textContent ?? "";
      const formatting = marks.join(">");
      if (words === "") return;
      if (run?.formatting === formatting) run.words += words;
      else {
        endRun();
        run = { formatting, words };
      }
      return;
    }
    if (node.nodeType !== node.ELEMENT_NODE) return;
    const element = node as Element;
    if (element.classList.contains("dispatch-reference-text")) return;
    if (element.classList.contains("dispatch-reference")) {
      endRun();
      const title = element.cloneNode(true) as Element;
      title.removeAttribute("contenteditable");
      title.classList.remove("ProseMirror-widget");
      seen.push(`${marks.join(">")}|title ${title.outerHTML}`);
      return;
    }
    const tag = element.tagName.toLowerCase();
    if (BLOCK_TAGS.has(tag)) {
      endRun();
      seen.push(`<${tag}>`);
      for (const child of element.childNodes) walk(child, []);
      endRun();
      return;
    }
    const inside = MARK_TAGS.has(tag) ? [...marks, tag] : marks;
    for (const child of element.childNodes) walk(child, inside);
  };
  for (const child of root.childNodes) walk(child, []);
  endRun();
  return seen;
}

// A host that holds a text's titles before its editor is built draws the text with them
// (`serializeWithTitles`, `drawReferenceTitle`), so the text must read as the editor will draw it
// once it is built: the same titles at the same places, inside the same formatting, each the same
// element, and the same words around them, or the line rewraps when the editor takes over.
test("a text drawn with its titles before its editor is built reads as the editor draws it", async () => {
  const host = hostReferences();
  const markdown = [
    "# Plan for CORE-1",
    "",
    "See **CORE-1 and #q2** here, dispatch://CORE-1/spec and CORE-2.",
    "",
    "[my words](dispatch://CORE-2) then dispatch://person/dana here.",
    "",
    "[dispatch://CORE-1/spec](dispatch://CORE-1/spec) then CORE-1 here.",
  ].join("\n");
  const resolved: Record<string, ReferenceTarget | null> = {
    "#q2": Q2,
    "CORE-1": CORE_1,
    "CORE-2": null,
    "dispatch://CORE-1/spec": { href: "dispatch://CORE-1/spec", title: "spec.md" },
    "dispatch://person/dana": { title: "dana" },
  };
  await withMarksEditor(markdown, ({ handle, view }) => {
    handle.setReferences(host.references);
    resolve(handle, host, resolved);
    const document = view.dom.ownerDocument;
    const serializer = DOMSerializer.fromSchema(view.state.schema);
    const drawn = serializeWithTitles(
      view.state.doc,
      serializer,
      DOMSerializer.renderSpec as RenderSpecWithAttrs,
      {
        mentions: new Map(),
        scan: readReferences,
        statusMark,
        targets: new Map(Object.entries(resolved)),
      },
      document,
      (target) => drawReferenceTitle(document, target, statusMark)
    );

    const editor = seenText(view.dom);
    // The heading's issue, the issue and the ask in bold, the document and the person, and the
    // linked document before the issue written bare in the last paragraph: seven titles, so the
    // comparison below compares titles, in their order, and CORE-2 stays its words.
    expect(editor.filter((part) => part.includes("|title "))).toHaveLength(7);
    expect(editor).toContain(
      `strong|title ${drawReferenceTitle(document, Q2, statusMark).outerHTML}`
    );
    expect(seenText(drawn)).toEqual(editor);
    // The same stored words are hidden under the titles.
    expect(
      Array.from(drawn.querySelectorAll(".dispatch-reference-text"), (span) => span.textContent)
    ).toEqual(hidden(view));
    // The text drawn with no titles reads otherwise, so the comparison can fail.
    expect(seenText(serializer.serializeFragment(view.state.doc.content))).not.toEqual(editor);
  });
});

test("the editor's stylesheet draws a title on one line, cut with an ellipsis", async () => {
  const stylesheet = await Bun.file(new URL("../src/lib.css", import.meta.url)).text();
  const rule = /\.dispatch-reference \{([^}]*)\}/.exec(stylesheet)?.[1];
  const hiddenRule = /\.dispatch-reference-text \{([^}]*)\}/.exec(stylesheet)?.[1];

  expect(rule).toBeDefined();
  for (const declaration of ["white-space: nowrap", "overflow: hidden", "text-overflow: ellipsis"])
    expect(rule).toContain(declaration);
  // The stored text is hidden rather than removed: it stays in the document under its title.
  expect(hiddenRule).toContain("display: none");
});
