import type { SessionContext, SideTurn } from "@legion/pi-shared/pi-types";

function btwPrompt(question: string): string {
  return [
    "<btw>",
    "Ephemeral side question for current interactive session.",
    "Answer briefly, directly; use conversation context already provided.",
    "NEVER use tools.",
    "NEVER ask follow-up questions.",
    "Question:",
    question,
    "</btw>",
  ].join("\n");
}

export function sideTurn(context: SessionContext | undefined): SideTurn | undefined {
  const runEphemeralTurn = context?.runEphemeralTurn;
  if (runEphemeralTurn === undefined) return undefined;
  return ({ prompt, signal }) => runEphemeralTurn({ promptText: btwPrompt(prompt), signal });
}
