import { afterEach, expect, test } from "bun:test";
import { readFileSync, realpathSync } from "node:fs";
import { delimiter, join } from "node:path";
import { call } from "@legion/pi-shared/test/omp-harness";
import { createCardDeliveryFixture, type Turn, text } from "../test/card-delivery-fixture";

const { cleanupRow, skip, startSession } = createCardDeliveryFixture();
afterEach(cleanupRow);

const INHERITED_REQUESTER = "another-boot:1:1";
const MARKER = "process-env-report ";

function conversation(turn: Turn): string {
  return JSON.stringify(turn.request.body.messages ?? null);
}

// The line the command printed, as the model reads it in the tool result.
function reported(turn: Turn): {
  readonly requester: string;
  readonly host: string;
  readonly path: string;
} {
  const start = conversation(turn).lastIndexOf(MARKER);
  if (start < 0) throw new Error("the command's report is not in the tool result");
  const line =
    conversation(turn)
      .slice(start + MARKER.length)
      .split(/\\n|"/)[0] ?? "";
  const [requester = "", host = "", path = ""] = line.split("|");
  return { requester, host, path };
}

test.skipIf(skip || process.platform !== "linux")(
  "a command Oh My Pi runs sees the requester, host and PATH the extension set for the process",
  async () => {
    const session = await startSession({
      answerNonToolCalls: true,
      env: { OMP_SERVICE_REQUESTER: INHERITED_REQUESTER },
    });
    await session.settled();
    await session.command({ type: "prompt", message: "Report the environment." });
    const first = await session.nextTurn("the model request the prompt starts");
    const command = `printf '${MARKER}%s|%s|%s\\n' "$OMP_SERVICE_REQUESTER" "$DISPATCH_HOST" "$PATH"`;
    first.reply([call("bash", { command })]);
    const after = await session.nextTurn("the model reads what the command printed", (turn) =>
      conversation(turn).includes(MARKER)
    );
    const report = reported(after);
    after.reply([text("Read the report.")]);
    await session.settled();

    const [boot, pid, ticks] = report.requester.split(":");
    expect(report.requester).not.toBe(INHERITED_REQUESTER);
    expect(boot).toBe(readFileSync("/proc/sys/kernel/random/boot_id", "utf8").trim());
    const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
    expect(stat.slice(stat.lastIndexOf(")") + 2).split(" ")[19]).toBe(ticks);
    expect(readFileSync(`/proc/${pid}/environ`, "utf8").split("\0")).toContain(
      `OMP_SERVICE_REQUESTER=${INHERITED_REQUESTER}`
    );
    expect(report.host).toBe("omp");
    const bin = realpathSync(join(import.meta.dir, "..", "bin"));
    const onPath = report.path.split(delimiter).filter((entry) => {
      try {
        return entry !== "" && realpathSync(entry) === bin;
      } catch {
        return false;
      }
    });
    expect(onPath).toHaveLength(1);
  }
);
