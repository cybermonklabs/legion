/**
 * The description of a tool a plugin registers in a request's tools, against the one the
 * session's requests carried: a relaunch onto a plugin build whose tool description differs would
 * change the tools, the first part of every request the provider's prompt cache reads, and the
 * provider would write the whole cache again. So the tool keeps the description the requests
 * carried, and the model gets this build's once after the last message instead
 * (`sentToolDescription`), as pi-envoy's dispatch-first skill does (`src/dispatch-first.ts`).
 */

/**
 * The custom type of the hidden message that gives the model a tool's description other than the
 * one the tools carry (`sentToolDescription`). Its `details` hold `{ tool, description }`. Oh My
 * Pi keeps a custom message in the session file and in every later request at the place it went,
 * so the message goes once.
 */
export const TOOL_DESCRIPTION_CHANGED_MESSAGE = "legion-tool-description-changed";

/** Oh My Pi's custom entry of the wire definitions a primary request declared, each written once
 *  per change over the whole branch (`TOOL_DEFINITIONS_CUSTOM_TYPE`,
 *  packages/coding-agent/src/session/session-tools.ts at the pin). */
const SENT_DEFINITIONS_ENTRY = "tool-definitions";

/** The hidden message `sentToolDescription` gives. */
export interface ToolDescriptionNotice {
  readonly customType: string;
  readonly content: string;
  readonly display: false;
  readonly details: { readonly tool: string; readonly description: string };
}

/** What `sentToolDescription` answers. */
export interface SentToolDescription {
  /** The description to register the tool with. */
  readonly description: string;
  /** The message that gives the model this build's description, where it reads another. */
  readonly notice: ToolDescriptionNotice | undefined;
}

/** `entry`'s field `key`, where `entry` is an object: the session file's entries are parsed JSON. */
function field(entry: unknown, key: string): unknown {
  return typeof entry === "object" && entry !== null ? Reflect.get(entry, key) : undefined;
}

/** The descriptions an Oh My Pi `tool-definitions` entry holds, by tool name, or undefined for
 *  any other entry or one Oh My Pi itself would not read (a tool with no name or description). */
function sentDescriptions(entry: unknown): ReadonlyMap<string, string> | undefined {
  if (field(entry, "type") !== "custom" || field(entry, "customType") !== SENT_DEFINITIONS_ENTRY) {
    return undefined;
  }
  const tools = field(entry, "data");
  if (!Array.isArray(tools)) return undefined;
  const descriptions = new Map<string, string>();
  for (const tool of tools) {
    const name = field(tool, "name");
    const description = field(tool, "description");
    if (typeof name !== "string" || typeof description !== "string") return undefined;
    descriptions.set(name, description);
  }
  return descriptions;
}

/** The description a branch `entry` gave the model as `tool`'s
 *  (`TOOL_DESCRIPTION_CHANGED_MESSAGE`), or undefined when it gave none. */
function givenDescription(entry: unknown, tool: string): string | undefined {
  if (
    field(entry, "type") !== "custom_message" ||
    field(entry, "customType") !== TOOL_DESCRIPTION_CHANGED_MESSAGE
  ) {
    return undefined;
  }
  const details = field(entry, "details");
  const description = field(details, "description");
  return field(details, "tool") === tool && typeof description === "string"
    ? description
    : undefined;
}

/** Whether a branch `entry` is a cut, after which the conversation starts again: a compaction, or
 *  the reset boundary of Oh My Pi's context notes, as `src/dispatch-first.ts` counts them. */
function isCut(entry: unknown): boolean {
  const type = field(entry, "type");
  return type === "compaction" || type === "reset_boundary";
}

/** Whether a branch `entry` is a model's reply, which a request was made for. */
function isReply(entry: unknown): boolean {
  return (
    field(entry, "type") === "message" && field(field(entry, "message"), "role") === "assistant"
  );
}

/**
 * The description to register the tool `name` with, and the hidden message that gives the model
 * `loaded`, this build's, where the session reads another. The branch `entries` decide.
 *
 * The tool keeps the description the session's requests since the latest cut carried, which Oh My
 * Pi records (`tool-definitions`): the newest definition of `name` on the whole branch, since Oh My
 * Pi writes one at each change and none at a cut. Where no request was made since the latest cut,
 * or Oh My Pi recorded none (a provider that keeps no tool declaration records nothing), the next
 * request carries `loaded`. A plugin that keeps another description changes the tool back to
 * `loaded` at its next compaction, so the first request after a cut carries `loaded` whichever
 * process makes it.
 *
 * The message is due where the session reads another description than `loaded`: the newest one
 * such a message gave since the latest cut, or else the one the tools carry. It says that the
 * description changed and that its text replaces the one in the tools, as Oh My Pi's notice of a
 * changed system prompt section does.
 */
export function sentToolDescription(
  entries: readonly unknown[],
  name: string,
  loaded: string
): SentToolDescription {
  const cut = entries.findLastIndex(isCut);
  let sent: string | undefined;
  for (const entry of entries) sent = sentDescriptions(entry)?.get(name) ?? sent;
  const since = entries.slice(cut + 1);
  if (!since.some(isReply)) sent = undefined;
  let given: string | undefined;
  for (const entry of since) given = givenDescription(entry, name) ?? given;
  const reads = given ?? sent;
  return {
    description: sent ?? loaded,
    notice:
      reads === undefined || reads === loaded
        ? undefined
        : {
            customType: TOOL_DESCRIPTION_CHANGED_MESSAGE,
            content: [
              `<system-notice id="tool-description:${name}">`,
              `The description of the ${name} tool changed.`,
              "The text below replaces its description in the tools and every earlier text of it in this conversation.",
              loaded,
              "</system-notice>",
            ].join("\n"),
            display: false,
            details: { tool: name, description: loaded },
          },
  };
}
