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

function words(value: string | undefined): string {
  return (value ?? "").replace(/\s+/g, " ").trim();
}

function isElement(node: ChildNode | ParentNode): node is Element {
  return "tagName" in node;
}

function attribute(element: Element, name: string): string | undefined {
  return element.attrs.find((each) => each.name === name)?.value;
}

function* elements(root: ParentNode): Generator<Element> {
  for (const child of root.childNodes) {
    if (!isElement(child)) continue;
    yield child;
    yield* elements(child);
  }
}

function textOf(node: ParentNode, withoutControls = false): string {
  let text = "";
  for (const child of node.childNodes) {
    if (child.nodeName === "#text" && "value" in child) text += child.value;
    else if (
      isElement(child) &&
      !(withoutControls && Object.hasOwn(CONTROL_TEXT_TAGS, child.tagName))
    ) {
      text += ` ${textOf(child, withoutControls)} `;
    }
  }
  return text;
}

function closest(element: Element, tagName: string): Element | undefined {
  for (let node = element.parentNode; node !== null && isElement(node); node = node.parentNode) {
    if (node.tagName === tagName) return node;
  }
  return undefined;
}

function labelOf(control: Element, root: ParentNode): string {
  const wrapping = closest(control, "label");
  const around = wrapping === undefined ? "" : words(textOf(wrapping, true));
  if (around !== "") return around;
  const id = attribute(control, "id");
  if (id !== undefined && id !== "") {
    for (const label of elements(root)) {
      if (label.tagName === "label" && attribute(label, "for") === id) {
        return words(textOf(label, true));
      }
    }
  }
  return words(attribute(control, "aria-label") ?? attribute(control, "title"));
}

function legendOf(control: Element): string {
  const fieldset = closest(control, "fieldset");
  const legend = fieldset?.childNodes.find(
    (child): child is Element => isElement(child) && child.tagName === "legend"
  );
  return legend === undefined ? "" : words(textOf(legend));
}

function isAnswerControl(element: Element): boolean {
  if (words(attribute(element, "name")) === "") return false;
  switch (element.tagName) {
    case "input":
      return !Object.hasOwn(
        NON_ANSWER_INPUTS,
        (attribute(element, "type") ?? "text").toLowerCase()
      );
    case "textarea":
      return true;
    case "select":
      return [...elements(element)].some((child) => child.tagName === "option");
    default:
      return false;
  }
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

export function askFormQuestions(html: string): AgentStreamQuestion[] {
  const document = parse(html);
  const form: ParentNode =
    [...elements(document)].find((element) => element.tagName === "form") ?? document;
  const questions: AgentStreamQuestion[] = [];
  const groups = new Set<string>();
  let caption = "";
  for (const element of elements(form)) {
    if (Object.hasOwn(CAPTION_TAGS, element.tagName)) {
      caption = words(textOf(element));
      continue;
    }
    if (!isAnswerControl(element)) continue;
    const name = words(attribute(element, "name"));
    const type = (attribute(element, "type") ?? "").toLowerCase();
    const group = element.tagName === "input" && (type === "radio" || type === "checkbox");
    if (group) {
      const key = `${type}\0${name}`;
      if (groups.has(key)) continue;
      groups.add(key);
    }
    const select = element.tagName === "select";
    const choices = group
      ? [...elements(form)]
          .filter(
            (input) =>
              input.tagName === "input" &&
              (attribute(input, "type") ?? "").toLowerCase() === type &&
              words(attribute(input, "name")) === name
          )
          .map((input) => labelOf(input, form) || words(attribute(input, "value")))
      : select
        ? [...elements(element)]
            .filter((option) => option.tagName === "option")
            .map((option) => words(textOf(option)) || words(attribute(option, "value")))
        : [];
    const own = group ? "" : labelOf(element, form);
    const lone = group && choices.length === 1 ? (choices[0] ?? "") : "";
    const asked =
      group || select
        ? own || legendOf(element) || caption || lone || name
        : own || words(name.replace(/[_-]+/g, " ")) || name;
    questions.push(
      question({
        choices,
        multiple: type === "checkbox" || (select && attribute(element, "multiple") !== undefined),
        question: asked,
      })
    );
    caption = "";
  }
  return questions;
}

export function askFormView(
  html: string
): Extract<AgentStreamToolCallView, { kind: "question" }> | undefined {
  const [first, ...rest] = askFormQuestions(html);
  if (first === undefined) return undefined;
  const more = capAgentStreamList(rest, AGENT_STREAM_TOOL_LIMITS.questions - 1);
  return {
    kind: "question",
    question: first,
    ...(more.items.length > 0 && { more: more.items }),
    ...(more.omitted !== undefined && { omitted: more.omitted }),
  };
}
