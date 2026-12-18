import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamQuestion,
  capAgentStreamList,
  capAgentStreamText,
} from "@legion/contracts";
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
 * The first question of the HTML form an `ask` call's `html` argument holds, as Oh My Pi's own
 * form parser asks it (`fieldQuestions` in the host's `html-form/data.ts`): the field's own label,
 * else the caption right before it, else its fieldset's legend, else a lone option's label, else
 * its name; with a radio or checkbox group's or a select's option labels as its choices, the
 * count of those past the cap, and `multiple` for checkboxes and a multiple select.
 * Undefined for a form with no named field.
 */
export function askFormQuestion(html: string): AgentStreamQuestion | undefined {
  const document = parseHTML(html).document;
  const root = document.querySelector("form") ?? document.documentElement;
  if (root === null) return undefined;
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
    const options = group
      ? root
          .querySelectorAll("input")
          .filter(
            (input) =>
              (input.getAttribute("type") ?? "").toLowerCase() === type &&
              words(input.getAttribute("name")) === name
          )
          .map((input) => labelOf(input, root) || words(input.getAttribute("value")))
      : element.localName === "select"
        ? element
            .querySelectorAll("option")
            .map((option) => words(option.textContent) || words(option.getAttribute("value")))
        : [];
    const own = group ? "" : labelOf(element, root);
    const legend = words(element.closest("fieldset")?.querySelector("legend")?.textContent);
    const lone = group && options.length === 1 ? (options[0] ?? "") : "";
    const question = own || caption || legend || lone || name;
    const multiple =
      type === "checkbox" || (element.localName === "select" && element.hasAttribute("multiple"));
    const choices = capAgentStreamList(options, AGENT_STREAM_TOOL_LIMITS.questionChoices);
    return {
      choices: choices.items.map((choice) =>
        capAgentStreamText(choice, AGENT_STREAM_TOOL_LIMITS.entryChars)
      ),
      question: capAgentStreamText(question, AGENT_STREAM_TOOL_LIMITS.entryChars),
      ...(multiple && { multiple }),
      ...(choices.omitted !== undefined && { omitted: choices.omitted }),
    };
  }
  return undefined;
}
