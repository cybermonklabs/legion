import { nativeBash, nativeMarkers } from "./live-conversation-native-inputs";
import { fields } from "./live-conversation-runtime";

const mode = process.argv[2];
if (mode !== "block" && mode !== "async") throw new Error("Expected a fixture hook mode");
const input = fields(JSON.parse(await Bun.stdin.text()));
if (fields(input.tool_input).command === nativeBash[mode]) {
  if (mode === "block") {
    console.error(nativeMarkers.block);
    process.exitCode = 2;
  } else {
    console.log(
      JSON.stringify({
        hookSpecificOutput: {
          hookEventName: "PostToolUse",
          additionalContext: nativeMarkers.async,
        },
      })
    );
  }
}
