// A synthetic Oh My Pi extension that registers one tool and sets no `loadMode`, as a plugin that a
// deployment adds does. Oh My Pi gives such a tool the `discoverable` mode
// (`defaultLoadModeForToolName`, packages/coding-agent/src/tools/essential-tools.ts) and mounts it
// as an `xd://` device: the system prompt lists it, and no request declares it among its tools.
// Row 2d of `extensions/infra-6536-resume-prefix-omp.test.ts` loads it in the second process only,
// so the device is mounted while no process runs. The tool's name and text are this fixture's own.
import type { PiApi } from "@legion/pi-shared/pi-types";

/** The device's name, as Oh My Pi's mount notice names it (`- xd://<name> — <summary>`). */
export const DEVICE_TOOL_NAME = "fixture_weather_lookup";

export default function xdevDeviceTool(pi: PiApi): void {
  pi.registerTool({
    name: DEVICE_TOOL_NAME,
    label: "Fixture weather",
    description: "Look up the weather of a city.",
    parameters: pi.zod.object({ city: pi.zod.string() }),
    execute: async () => ({ content: [{ type: "text", text: "sunny" }], details: {} }),
  });
}
