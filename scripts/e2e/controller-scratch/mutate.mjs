// mutate.mjs ROOT CONTROL applies one negative control's mutation to the scratch copy of the
// checkout at ROOT, which controller-scratch.sh makes for that control alone and packs the panes'
// plugins from. It never touches the checkout the script runs from. Each mutation replaces exact
// lines of the plugin's source, each of which must occur exactly once, so a head that moved a line
// fails the control here rather than running it unmutated.
//
//   reread-off  packages/pi-legion/src/controller-open-records.ts, rereadRecords: once the file
//               LEGION_CONTROLLER_SCRATCH_REREAD_OFF_FROM names exists, which the driver writes just
//               before it compacts the controller's session, the re-read is off: no request carries
//               the job and the open records again, and none is read. Before the file exists
//               nothing changes; the restart comes after the compaction, so the re-read stays off
//               there too. It is the live form of the re-read control the head's own test takes
//               (LEGION_TEST_CONTROLLER_REREAD=off in controller-start-omp.test.ts).
//   filter-off  packages/pi-envoy/extensions/envoy.ts, deliver: controllerDrop is false, so an event
//               the controller's inbound classifier says to drop (another agent's message, a GitHub
//               event, an unmarked notice) is delivered as any other session's would be. The daemon
//               notice read-back above it runs as before.
//   agent-drop  packages/pi-envoy/src/controller-inbound.ts, controllerInbound: every event whose
//               source is `agent` is dropped, the filter a reader might write who keys on the
//               sender: the listener stamps a daemon's notice `agent` too, so the daemon's wake and
//               the architect's escalation go with the other agent's message.
import {readFileSync, writeFileSync} from 'node:fs';
import {join} from 'node:path';

const [root, control] = process.argv.slice(2);
const mutations = {
    'reread-off': {
        file: 'packages/pi-legion/src/controller-open-records.ts',
        edits: [
            {
                find: 'import type { RouteAnswer } from "@legion/envoy-client/dispatch-http";\n',
                with: 'import { existsSync } from "node:fs";\nimport type { RouteAnswer } from "@legion/envoy-client/dispatch-http";\n',
            },
            {
                find: '  const { messages, branch } = request;\n',
                with: '  // controller-scratch reread-off: from the compaction on, no re-read.\n' +
                    '  if (existsSync(process.env.LEGION_CONTROLLER_SCRATCH_REREAD_OFF_FROM ?? "")) return undefined;\n' +
                    '  const { messages, branch } = request;\n',
            },
        ],
    },
    'filter-off': {
        file: 'packages/pi-envoy/extensions/envoy.ts',
        edits: [
            {
                find: '      const controllerDrop = inbound !== undefined && inbound.kind !== "person" && !daemonShown;\n',
                with: '      // controller-scratch filter-off: the inbound filter drops nothing.\n' +
                    '      const controllerDrop = false as boolean;\n',
            },
        ],
    },
    'agent-drop': {
        file: 'packages/pi-envoy/src/controller-inbound.ts',
        edits: [
            {
                find: '  if (envelope === undefined) return { kind: "drop", why: "an event with no envelope" };\n',
                with: '  if (envelope === undefined) return { kind: "drop", why: "an event with no envelope" };\n' +
                    '  // controller-scratch agent-drop: every event whose source is agent is dropped.\n' +
                    '  if (envelope.source === "agent") return { kind: "drop", why: "an event whose source is agent" };\n',
            },
        ],
    },
};
const mutation = mutations[control];
if (!root || !mutation) {
    console.error('usage: mutate.mjs ROOT reread-off|filter-off|agent-drop');
    process.exit(2);
}
const path = join(root, mutation.file);
let source = readFileSync(path, 'utf8');
for (const edit of mutation.edits) {
    const found = source.split(edit.find).length - 1;
    if (found !== 1) {
        console.error(`mutate: ${mutation.file} holds the line to mutate ${found} times, not once: ${JSON.stringify(edit.find)}`);
        process.exit(1);
    }
    source = source.replace(edit.find, edit.with);
}
writeFileSync(path, source);
console.log(`mutate: ${control}: ${mutation.file}`);
