// A synthetic Oh My Pi extension with the hook shape of `@bopstack/pi-codegraph` 0.1.1, which the
// worker image loads beside pi-envoy and pi-legion (packages/daemon/docker/omp-plugins): a
// `before_agent_start` handler that returns the run's system prompt with one block of its own
// appended, and nothing when a block of the prompt already holds that block's opening words. The
// block's text is this fixture's own. Both `extensions/infra-6536-*-omp.test.ts` files,
// `infra-6536-prefix-causes-omp.test.ts` and `infra-6536-resume-prefix-omp.test.ts`, load it
// (`HOOK_EXTENSION` in `infra-6536-rows.ts`) as a Legion pane loads pi-codegraph, so a row reads
// whether each request's system prompt carries the block: Oh My Pi runs the hook only for a run a
// prompt starts (INFRA-6536's K1 causes C1 and C2), so a run an Envoy card starts sends the
// prompt without it.

/** The opening words the hook looks for in the system prompt's blocks, as pi-codegraph looks for
 *  "Use `codegraph`": the block is already there when a block holds them. */
const HOOK_BLOCK_MARK = "Use `fixture-graph`";

/** The block the hook appends: synthetic guidelines for a tool no session has. */
export const SYSTEM_PROMPT_HOOK_BLOCK = [
  `${HOOK_BLOCK_MARK} first when a question needs the shape of the code, because it answers with the paths that matter in one result.`,
  `${HOOK_BLOCK_MARK} again after an edit, so the next answer reads the code as it is now.`,
  "Do not use `fixture-graph` for setup work: it reads the code and changes nothing.",
].join("\n");

/**
 * The part of the host this fixture reads, typed as pi-codegraph types it for itself:
 * `@legion/pi-shared/pi-types` gives `before_agent_start` no system prompt, while the pin's event
 * carries it as blocks and takes blocks back (`BeforeAgentStartEvent` and
 * `BeforeAgentStartEventResult`, packages/coding-agent/src/extensibility/extensions/types.ts at
 * v18.18.6-sami.20261127-055727).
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
