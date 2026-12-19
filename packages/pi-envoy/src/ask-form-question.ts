import { type AgentStreamQuestion, agentStreamQuestion } from "@legion/contracts";
import { type Element, parseHTML } from "@oh-my-pi/pi-utils/dom";

/** Inputs that hold no answer, as Oh My Pi's form parser drops them. */
const NON_ANSWER_INPUTS: Readonly<Record<string, true>> = {
  button: true,
  file: true,
  hidden: true,
  image: true,
  reset: true,
  submit: true,
};

/** Elements whose text is a caption a field after them can take as its question. */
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

function words(value: string | null | undefined): string {
  return (value ?? "").replace(/\s+/g, " ").trim();
}

/** The label a control is given by a `<label>` around it or one that names its id. */
function labelOf(control: Element, root: Element): string {
  const around = words(control.closest("label")?.textContent);
  if (around !== "") return around;
  const id = control.getAttribute("id");
  if (id !== null && id !== "") {
    for (const label of root.querySelectorAll("label")) {
      if (label.getAttribute("for") === id) return words(label.textContent);
    }
  }
  return words(control.getAttribute("aria-label") ?? control.getAttribute("title"));
}

function isAnswerControl(element: Element): boolean {
  const name = words(element.getAttribute("name"));
  if (name === "") return false;
  switch (element.localName) {
    case "input":
      return !Object.hasOwn(
        NON_ANSWER_INPUTS,
        (element.getAttribute("type") ?? "text").toLowerCase()
      );
    case "textarea":
      return true;
    case "select":
      return element.querySelectorAll("option").length > 0;
    default:
      return false;
  }
}

/**
 * Each question of the HTML form an `ask` call's `html` argument holds, in order, as Oh My Pi's
 * own form parser asks it (`fieldQuestions` in the host's `html-form/data.ts`): one for each named
 * field, a radio or checkbox group once by its type and name. A text field is asked by its own
 * label, else its name; a choice by its own label, else the caption right before it with no field
 * between, else its fieldset's legend, else a lone option's label, else its name. A choice's
 * option labels are its choices, and checkboxes and a multiple select are `multiple`.
 */
export function askFormQuestions(html: string): AgentStreamQuestion[] {
  const document = parseHTML(html).document;
  const root = document.querySelector("form") ?? document.documentElement;
  if (root === null) return [];
  const questions: AgentStreamQuestion[] = [];
  const groups = new Set<string>();
  let caption = "";
  for (const element of root.querySelectorAll("*")) {
    if (Object.hasOwn(CAPTION_TAGS, element.localName)) {
      caption = words(element.textContent);
      continue;
    }
    if (!isAnswerControl(element)) continue;
    const name = words(element.getAttribute("name"));
    const type = (element.getAttribute("type") ?? "").toLowerCase();
    const group = element.localName === "input" && (type === "radio" || type === "checkbox");
    if (group) {
      const key = `${type}\0${name}`;
      if (groups.has(key)) continue;
      groups.add(key);
    }
    const select = element.localName === "select";
    const options = group
      ? root
          .querySelectorAll("input")
          .filter(
            (input) =>
              (input.getAttribute("type") ?? "").toLowerCase() === type &&
              words(input.getAttribute("name")) === name
          )
          .map((input) => labelOf(input, root) || words(input.getAttribute("value")))
      : select
        ? element
            .querySelectorAll("option")
            .map((option) => words(option.textContent) || words(option.getAttribute("value")))
        : [];
    const own = group ? "" : labelOf(element, root);
    const legend = words(element.closest("fieldset")?.querySelector("legend")?.textContent);
    const lone = group && options.length === 1 ? (options[0] ?? "") : "";
    const question =
      group || select
        ? own || caption || legend || lone || name
        : own || words(name.replace(/[_-]+/g, " "));
    questions.push(
      agentStreamQuestion({
        choices: options,
        multiple: type === "checkbox" || (select && element.hasAttribute("multiple")) || undefined,
        question,
      })
    );
    caption = "";
  }
  return questions;
}
