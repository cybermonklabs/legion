// A synthetic Oh My Pi extension with the hook shape of `@bopstack/pi-codegraph` 0.1.1, which the
// worker image loads beside pi-envoy and pi-legion (packages/daemon/docker/omp-plugins): a
// `before_agent_start` handler that returns the run's system prompt with one block of its own
// appended, and nothing when a block of the prompt already holds that block's opening words. The
// block's text is this fixture's own. Oh My Pi applies the returned system prompt to runs started
// by a prompt or by a message. The latter fires `before_agent_start` with reason "wake".
// The prefix tests load this fixture in place of pi-codegraph, so that each request carries a hook's
// block as a deployed session's requests do.

/** The opening words the hook looks for in the system prompt's blocks, as pi-codegraph looks for
 *  "Use `codegraph`": the block is already there when a block holds them. */
const HOOK_BLOCK_MARK = "Use `fixture-graph`";

/** The block the hook appends: synthetic guidelines for a tool no session has. */
const SYSTEM_PROMPT_HOOK_BLOCK = [
  `${HOOK_BLOCK_MARK} first when a question needs the shape of the code, because it answers with the paths that matter in one result.`,
  `${HOOK_BLOCK_MARK} again after an edit, so the next answer reads the code as it is now.`,
  "Do not use `fixture-graph` for setup work: it reads the code and changes nothing.",
].join("\n");

/**
 * The part of the host this fixture reads, typed as pi-codegraph types it for itself:
 * `@legion/pi-shared/pi-types` gives `before_agent_start` no system prompt. The host sends and
 * accepts it as blocks (`BeforeAgentStartEvent` and `BeforeAgentStartEventResult` in
 * packages/coding-agent/src/extensibility/extensions/types.ts).
 */
interface BlockHookHost {
  on(
    event: "before_agent_start",
    handler: (event: {
      readonly systemPrompt: readonly string[];
    }) => { readonly systemPrompt: readonly string[] } | undefined
  ): void;
}

export default function systemPromptBlockHook(pi: BlockHookHost): void {
  pi.on("before_agent_start", (event) => {
    if (event.systemPrompt.some((block) => block.includes(HOOK_BLOCK_MARK))) return undefined;
    return { systemPrompt: [...event.systemPrompt, SYSTEM_PROMPT_HOOK_BLOCK] };
  });
}
