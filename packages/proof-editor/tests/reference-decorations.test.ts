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
import { press, withMarksEditor } from "./marks-editor";
import { seeded } from "./seeded";
import { endOfParagraph, withTwoEditors } from "./two-editors";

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

const CORE_1: ReferenceTarget = {
  href: "dispatch://CORE-1",
  label: "CORE-1, In progress, Fix the thing",
  status: "in_progress",
  title: "CORE-1",
};
const Q2: ReferenceTarget = { href: "dispatch://CORE-1/ask/q2-uuid", title: "Which way?" };

const CORE_1_DRAWN = { href: "dispatch://CORE-1", text: " CORE-1" };

function statusMark(document: Document, status: string): Element {
  const mark = document.createElement("i");
  mark.dataset.statusMark = status;
  return mark;
}

interface TestHost {
  readonly references: EditorReferences;
  readonly reported: string[][];
  readonly mentioned: string[][];
}

function hostReferences(): TestHost {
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
      scan: readReferences,
      statusMark,
      targets: new Map(),
    },
    reported,
  };
}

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
  return Array.from(
    view.dom.querySelectorAll<HTMLElement>(".dispatch-reference[data-dispatch-href]"),
    (title) => {
      expect(title.closest("a")).not.toBeNull();
      return { href: title.dataset.dispatchHref, text: title.textContent ?? "" };
    }
  );
}

function hidden(view: EditorView): string[] {
  return Array.from(
    view.dom.querySelectorAll(".dispatch-reference-text"),
    (span) => span.textContent ?? ""
  );
}

test("a visible bare key gains a Tab stop when its live editor becomes read-only", async () => {
  const host = hostReferences();
  await withMarksEditor("See CORE-1", ({ handle, view }) => {
    resolve(handle, host, {
      "CORE-1": { ...CORE_1, path: "/issues/CORE-1" },
    });
    const anchor = () => view.dom.querySelector<HTMLAnchorElement>("a.dispatch-reference");
    expect(anchor()?.getAttribute("href")).toBe("/issues/CORE-1");
    expect(anchor()?.tabIndex).toBe(-1);
    handle.setAccess("read");
    expect(anchor()?.tabIndex).toBe(0);
    handle.setAccess("edit");
    expect(anchor()?.tabIndex).toBe(-1);
  });
});

function setFocus(view: EditorView, focused: boolean): void {
  const event = new window.FocusEvent(focused ? "focus" : "blur");
  view.someProp("handleDOMEvents", (handlers) => {
    handlers[focused ? "focus" : "blur"]?.(view, event);
  });
}

function select(view: EditorView, from: number, to = from): void {
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
}

interface HeldCandidate {
  readonly from: number;
  readonly to: number;
  readonly key: string;
  readonly mention: boolean;
  readonly marks: readonly unknown[];
}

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

function expectCarriedAsRead(
  handle: ProofEditorHandle,
  references: EditorReferences,
  message?: string
): void {
  const carried = heldCandidates(handle.view);
  handle.setReferences({ ...references, scan: (text) => references.scan(text) });
  expect(carried, message).toEqual(heldCandidates(handle.view));
}

function textBlocks(doc: ProseMirrorNode): Array<{ node: ProseMirrorNode; pos: number }> {
  const blocks: Array<{ node: ProseMirrorNode; pos: number }> = [];
  doc.descendants((node, pos) => {
    if (node.isTextblock) blocks.push({ node, pos });
    return !node.isTextblock;
  });
  return blocks;
}

function joinPoints(doc: ProseMirrorNode): number[] {
  const points: number[] = [];
  doc.descendants((node, pos) => {
    if (node.isInline) return false;
    if (canJoin(doc, pos)) points.push(pos);
    return !node.isTextblock;
  });
  return points;
}

const GENERATED_START = [
  "# Plan for CORE-1 and #q2",
  "Intro cites CORE-2, #q3 and dispatch://CORE-4/spec here.",
  "- First item names AB-12 twice: AB-12",
  "- Second names [dispatch://CORE-5](dispatch://CORE-5), [my words](dispatch://CORE-6) and `CORE-7`",
  "> Quoted CORE-8 beside [@dana](dispatch://person/dana)",
  "```\nCORE-9 in code\n```",
  "Last block cites XY-3 and #end.",
].join("\n\n");

const TYPED = ["CORE-", "7", " ", "x", "#q", " CORE-42 ", "dispatch://CORE-3/spec", "-", "AB-1"];

const ADDED_MARKS = ["strong", "emphasis", "inlineCode", "link"] as const;

interface GeneratedChange {
  readonly change: string;
  readonly transaction: Transaction;
}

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
    expect(hidden(view)).toEqual(["CORE-1", "#q2"]);
    expect(view.dom.textContent).toContain("CORE-2");
    const [issue, question] = Array.from(view.dom.querySelectorAll("a.dispatch-reference"));
    expect(issue?.firstElementChild?.getAttribute("data-status-mark")).toBe("in_progress");
    expect(issue?.firstChild).toBe(issue?.firstElementChild ?? null);
    expect(issue?.getAttribute("aria-label")).toBe("CORE-1, In progress, Fix the thing");
    expect(issue?.querySelector("strong")).toBeNull();
    expect(question?.querySelector("[data-status-mark]")).toBeNull();
    expect(question?.hasAttribute("aria-label")).toBe(false);
  });
});

test("row keys cycle past a resolved reference and can activate it", async () => {
  const host = hostReferences();
  const opened: string[] = [];
  await withMarksEditor(
    "See CORE-1 or [the field guide](https://example.com/guide).",
    ({ handle, view }) => {
      handle.setReferences(host.references);
      resolve(handle, host, { "CORE-1": { ...CORE_1, path: "/issues/CORE-1" } });
      view.focus();
      press(view, "Escape", {});
      press(view, "f", {});
      const title = view.dom.querySelector("a.dispatch-reference");
      const guide = view.dom.querySelector('a[href="https://example.com/guide"]');
      const focusedHref = () => view.dom.ownerDocument.activeElement?.getAttribute("href");
      expect(focusedHref()).toBe("/issues/CORE-1");
      const key = (target: Element | null, value: string) =>
        target?.dispatchEvent(
          new window.KeyboardEvent("keydown", { key: value, bubbles: true, cancelable: true })
        );
      key(title, "f");
      expect(focusedHref()).toBe("https://example.com/guide");
      key(guide, "f");
      expect(focusedHref()).toBe("/issues/CORE-1");
      key(title, "Escape");
      expect(view.dom.ownerDocument.activeElement === view.dom).toBe(true);
      press(view, "f", {});
      key(title, "Enter");
      expect(opened).toEqual(["dispatch://CORE-1"]);
    },
    { outlineRows: true, openLink: (target) => void opened.push(target) }
  );
});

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
    resolve(handle, host, { "#q2-": { ...Q2, length: 3 } });

    expect(titles(view)).toEqual([{ href: "dispatch://CORE-1/ask/q2-uuid", text: "Which way?" }]);
    expect(hidden(view)).toEqual(["#q2"]);
    expect(view.dom.textContent).toContain("-");

    setFocus(view, true);
    select(view, 9);
    expect(hidden(view)).toEqual(["#q2"]);
    select(view, 8);
    expect(titles(view)).toEqual([]);
  });
});

test("a title that names more characters than its candidate holds is drawn no further than it", async () => {
  const host = hostReferences();
  await withMarksEditor("See #q2 now.", ({ handle, view }) => {
    handle.setReferences(host.references);
    resolve(handle, host, { "#q2": { ...Q2, length: 9 } });

    expect(titles(view)).toEqual([{ href: "dispatch://CORE-1/ask/q2-uuid", text: "Which way?" }]);
    expect(hidden(view)).toEqual(["#q2"]);
    expect(view.dom.textContent).toContain("now.");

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
  await withMarksEditor(
    "See [dispatch://CORE-1/spec](dispatch://CORE-1/spec) here.",
    ({ handle, view }) => {
      handle.setReferences(host.references);
      expect(host.reported).toEqual([["dispatch://CORE-1/spec"]]);
      const spec: ReferenceTarget = { href: "dispatch://CORE-1/spec", title: "spec.md" };
      resolve(handle, host, { "dispatch://CORE-1/spec": spec });

      expect(titles(view)).toEqual([{ href: "dispatch://CORE-1/spec", text: "spec.md" }]);
      expect(hidden(view)).toEqual(["dispatch://CORE-1/spec"]);
      expect(view.dom.querySelector("a a")).toBeNull();
    }
  );
});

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

      resolve(handle, host, { [agent]: { href: agent, title: "New name" } });
      expect(titles(view)).toEqual([{ href: agent, text: "New name" }]);
      expect(view.dom.textContent).toContain("@Old name");
    }
  );
});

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
      expect(view.dom.querySelector("a strong .dispatch-reference")).not.toBeNull();
      expect(view.dom.querySelector("a em .dispatch-reference")).not.toBeNull();
      expect(view.dom.querySelector("a del .dispatch-reference")).not.toBeNull();
    }
  );
});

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
    const title = view.dom.querySelector<HTMLElement>("a.dispatch-reference");
    title?.dispatchEvent(new window.MouseEvent("mousedown", { bubbles: true, cancelable: true }));
    title?.dispatchEvent(new window.MouseEvent("click", { bubbles: true, cancelable: true }));

    expect(titles(view)).toHaveLength(3);
    expect(view.state.doc).toBe(doc);
    expect(handle.getMarkdown()).toBe(stored);
  });
});

test("a join, a split and a mark leave the candidates a fresh read finds", async () => {
  const host = hostReferences();
  await withMarksEditor(
    "Ends with CORE\n\n-12 starts here.\n\nSplit CORE-34 here.\n\nBold CORE-5 and #q6.",
    ({ handle, view }) => {
      handle.setReferences(host.references);
      expect(heldKeys(view)).toEqual(["CORE-34", "CORE-5", "#q6"]);

      view.dispatch(view.state.tr.join(view.state.doc.child(0).nodeSize));
      expect(heldKeys(view)).toEqual(["CORE-12", "CORE-34", "CORE-5", "#q6"]);
      expectCarriedAsRead(handle, host.references);

      view.dispatch(view.state.tr.split(endOfParagraph(view.state.doc, 1) - "4 here.".length));
      expect(heldKeys(view)).toEqual(["CORE-12", "CORE-3", "CORE-5", "#q6"]);
      expectCarriedAsRead(handle, host.references);

      const from = endOfParagraph(view.state.doc, 3) - "CORE-5 and #q6.".length;
      const strong = view.state.schema.marks.strong.create();
      view.dispatch(view.state.tr.addMark(from, from + "CORE-5".length, strong));
      expect(heldCandidates(view)[2]).toMatchObject({ key: "CORE-5", marks: [strong.toJSON()] });
      expectCarriedAsRead(handle, host.references);
    }
  );
});

const SEEDS = [1, 2, 3, 4, 5, 6];
const STEPS = 20;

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
      title.removeAttribute("tabindex");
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
    "#q2": { ...Q2, path: "/issues/CORE-1/asks/q2-uuid" },
    "CORE-1": CORE_1,
    "CORE-2": null,
    "dispatch://CORE-1/spec": {
      href: "dispatch://CORE-1/spec",
      path: "/issues/CORE-1/spec",
      title: "spec.md",
    },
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
      (target, inLink) => drawReferenceTitle(document, target, statusMark, inLink)
    );

    const editor = seenText(view.dom);
    expect(editor.filter((part) => part.includes("|title "))).toHaveLength(7);
    for (const rendering of [view.dom, drawn]) {
      const title = rendering.querySelector(
        'strong a[data-dispatch-href="dispatch://CORE-1/ask/q2-uuid"]'
      );
      expect(title?.textContent).toBe("Which way?");
      expect(title?.getAttribute("href")).toBe("/issues/CORE-1/asks/q2-uuid");
      expect(rendering.querySelector("a a")).toBeNull();
    }
    expect(seenText(drawn)).toEqual(editor);
    expect(
      Array.from(drawn.querySelectorAll(".dispatch-reference-text"), (span) => span.textContent)
    ).toEqual(hidden(view));
    expect(seenText(serializer.serializeFragment(view.state.doc.content))).not.toEqual(editor);
  });
});
