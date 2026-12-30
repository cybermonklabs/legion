import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamQuestion,
  type AgentStreamToolCallView,
  capAgentStreamList,
  capAgentStreamToolText,
} from "@legion/contracts/agent-stream-tools";
import { type DefaultTreeAdapterMap, parse } from "parse5";

const NON_ANSWER_INPUTS: Readonly<Record<string, true>> = {
  button: true,
  file: true,
  hidden: true,
  image: true,
  reset: true,
  submit: true,
};

const CAPTION_TAGS: Readonly<Record<string, true>> = {
  dd: true,
  dt: true,
  h1: true,
  h2: true,
  h3: true,
  h4: true,
  h5: true,
  h6: true,
  li: true,
  p: true,
  pre: true,
};

type Element = DefaultTreeAdapterMap["element"];
type ParentNode = DefaultTreeAdapterMap["parentNode"];
type ChildNode = DefaultTreeAdapterMap["childNode"];

const CONTROL_TEXT_TAGS: Readonly<Record<string, true>> = {
  button: true,
  select: true,
  textarea: true,
};

interface Control {
  readonly element: Element;
  readonly fieldset: Element | undefined;
  readonly key: string | undefined;
  readonly label: Element | undefined;
  readonly name: string;
  readonly select: boolean;
  readonly type: string;
}

type Step = { readonly caption: Element } | { readonly control: Control };

interface Place {
  readonly fieldset: Element | undefined;
  readonly label: Element | undefined;
  readonly select: Element | undefined;
}

interface FormRead {
  readonly groups: ReadonlyMap<string, readonly Control[]>;
  readonly labelled: ReadonlyMap<string, Element>;
  readonly legends: ReadonlyMap<Element, Element>;
  readonly options: ReadonlyMap<Element, readonly Element[]>;
  readonly steps: readonly Step[];
}

interface Texts {
  readonly around: Map<Element, string>;
  readonly whole: Map<Element, string>;
}

function words(value: string | undefined): string {
  return (value ?? "").replace(/\s+/g, " ").trim();
}

function isElement(node: ChildNode | ParentNode): node is Element {
  return "tagName" in node;
}

function attribute(element: Element, name: string): string | undefined {
  return element.attrs.find((each) => each.name === name)?.value;
}

function textOf(root: Element, withoutControls: boolean): string {
  let text = "";
  const stack: (Element | string)[] = [root];
  while (stack.length > 0) {
    const item = stack.pop();
    if (item === undefined) continue;
    if (typeof item === "string") {
      text += item;
      continue;
    }
    const children = item.childNodes;
    for (let index = children.length - 1; index >= 0; index -= 1) {
      const child = children[index];
      if (child === undefined) continue;
      if (child.nodeName === "#text" && "value" in child) stack.push(child.value);
      else if (
        isElement(child) &&
        !(withoutControls && Object.hasOwn(CONTROL_TEXT_TAGS, child.tagName))
      ) {
        stack.push(" ", child, " ");
      }
    }
  }
  return text;
}

function wordsOf(texts: Texts, element: Element, withoutControls: boolean): string {
  const kept = withoutControls ? texts.around : texts.whole;
  const known = kept.get(element);
  if (known !== undefined) return known;
  const text = words(textOf(element, withoutControls));
  kept.set(element, text);
  return text;
}

function controlOf(element: Element, place: Place): Control | undefined {
  const { tagName } = element;
  if (tagName !== "input" && tagName !== "textarea" && tagName !== "select") return undefined;
  const name = words(attribute(element, "name"));
  if (name === "") return undefined;
  const type = (attribute(element, "type") ?? "").toLowerCase();
  if (tagName === "input" && Object.hasOwn(NON_ANSWER_INPUTS, type)) return undefined;
  const group = tagName === "input" && (type === "radio" || type === "checkbox");
  return {
    element,
    fieldset: place.fieldset,
    key: group ? `${type}\0${name}` : undefined,
    label: place.label,
    name,
    select: tagName === "select",
    type,
  };
}

function formRoot(document: ParentNode): ParentNode {
  const stack: ChildNode[] = [];
  const push = (children: readonly ChildNode[]) => {
    for (let index = children.length - 1; index >= 0; index -= 1) {
      const child = children[index];
      if (child !== undefined) stack.push(child);
    }
  };
  push(document.childNodes);
  while (stack.length > 0) {
    const node = stack.pop();
    if (node === undefined || !isElement(node)) continue;
    if (node.tagName === "form") return node;
    push(node.childNodes);
  }
  return document;
}

function readForm(root: ParentNode): FormRead {
  const groups = new Map<string, Control[]>();
  const labelled = new Map<string, Element>();
  const legends = new Map<Element, Element>();
  const options = new Map<Element, Element[]>();
  const steps: Step[] = [];
  const stack: { readonly node: ChildNode; readonly place: Place }[] = [];
  const push = (children: readonly ChildNode[], place: Place) => {
    for (let index = children.length - 1; index >= 0; index -= 1) {
      const child = children[index];
      if (child !== undefined) stack.push({ node: child, place });
    }
  };
  push(root.childNodes, { fieldset: undefined, label: undefined, select: undefined });
  while (stack.length > 0) {
    const next = stack.pop();
    if (next === undefined) continue;
    const { node, place } = next;
    if (!isElement(node)) continue;
    const children = node.childNodes;
    const { tagName } = node;
    if (Object.hasOwn(CAPTION_TAGS, tagName)) {
      steps.push({ caption: node });
    } else if (tagName === "label") {
      const id = attribute(node, "for");
      if (id !== undefined && id !== "" && !labelled.has(id)) labelled.set(id, node);
    } else if (tagName === "fieldset") {
      const legend = children.find(
        (child): child is Element => isElement(child) && child.tagName === "legend"
      );
      if (legend !== undefined) legends.set(node, legend);
    } else if (tagName === "option") {
      if (place.select !== undefined) options.get(place.select)?.push(node);
    } else {
      const control = controlOf(node, place);
      if (control !== undefined) {
        steps.push({ control });
        if (control.select) options.set(node, []);
        const { key } = control;
        if (key !== undefined) {
          const members = groups.get(key);
          if (members === undefined) groups.set(key, [control]);
          else members.push(control);
        }
      }
    }
    push(
      children,
      tagName === "label"
        ? { ...place, label: node }
        : tagName === "fieldset"
          ? { ...place, fieldset: node }
          : tagName === "select"
            ? { ...place, select: node }
            : place
    );
  }
  return { groups, labelled, legends, options, steps };
}

function labelOf(read: FormRead, texts: Texts, control: Control): string {
  const around = control.label === undefined ? "" : wordsOf(texts, control.label, true);
  if (around !== "") return around;
  const id = attribute(control.element, "id");
  const labelled = id === undefined || id === "" ? undefined : read.labelled.get(id);
  if (labelled !== undefined) return wordsOf(texts, labelled, true);
  return words(attribute(control.element, "aria-label") ?? attribute(control.element, "title"));
}

function legendOf(read: FormRead, texts: Texts, control: Control): string {
  const legend = control.fieldset === undefined ? undefined : read.legends.get(control.fieldset);
  return legend === undefined ? "" : wordsOf(texts, legend, false);
}

function choicesOf(read: FormRead, texts: Texts, control: Control): string[] {
  if (control.key !== undefined) {
    return (read.groups.get(control.key) ?? []).map(
      (member) => labelOf(read, texts, member) || words(attribute(member.element, "value"))
    );
  }
  if (!control.select) return [];
  return (read.options.get(control.element) ?? []).map(
    (option) => wordsOf(texts, option, false) || words(attribute(option, "value"))
  );
}

function question(asked: {
  readonly question: string;
  readonly choices: readonly string[];
  readonly multiple: boolean;
}): AgentStreamQuestion {
  const choices = capAgentStreamList(
    asked.choices.filter((choice) => choice !== "").map(capAgentStreamToolText),
    AGENT_STREAM_TOOL_LIMITS.questionChoices
  );
  return {
    choices: choices.items,
    question: capAgentStreamToolText(asked.question),
    ...(asked.multiple && { multiple: true }),
    ...(choices.omitted !== undefined && { omitted: choices.omitted }),
  };
}

function askedOf(
  read: FormRead,
  texts: Texts,
  control: Control,
  caption: Element | undefined
): AgentStreamQuestion {
  const group = control.key !== undefined;
  const choices = choicesOf(read, texts, control);
  const own = group ? "" : labelOf(read, texts, control);
  const lone = group && choices.length === 1 ? (choices[0] ?? "") : "";
  const asked =
    group || control.select
      ? own ||
        legendOf(read, texts, control) ||
        (caption === undefined ? "" : wordsOf(texts, caption, false)) ||
        lone ||
        control.name
      : own || words(control.name.replace(/[_-]+/g, " ")) || control.name;
  return question({
    choices,
    multiple:
      control.type === "checkbox" ||
      (control.select && attribute(control.element, "multiple") !== undefined),
    question: asked,
  });
}

export function askFormViewOf(
  document: ParentNode
): Extract<AgentStreamToolCallView, { kind: "question" }> | undefined {
  const read = readForm(formRoot(document));
  const texts: Texts = { around: new Map(), whole: new Map() };
  const asked = new Set<string>();
  const shown: AgentStreamQuestion[] = [];
  let caption: Element | undefined;
  let count = 0;
  for (const step of read.steps) {
    if ("caption" in step) {
      caption = step.caption;
      continue;
    }
    const { control } = step;
    if (control.select && (read.options.get(control.element)?.length ?? 0) === 0) continue;
    if (control.key !== undefined) {
      if (asked.has(control.key)) continue;
      asked.add(control.key);
    }
    count += 1;
    if (count <= AGENT_STREAM_TOOL_LIMITS.questions) {
      shown.push(askedOf(read, texts, control, caption));
    }
    caption = undefined;
  }
  const [first, ...more] = shown;
  if (first === undefined) return undefined;
  const omitted = count - shown.length;
  return {
    kind: "question",
    question: first,
    ...(more.length > 0 && { more }),
    ...(omitted > 0 && { omitted }),
  };
}

export function askFormView(
  html: string
): Extract<AgentStreamToolCallView, { kind: "question" }> | undefined {
  return askFormViewOf(parse(html));
}
