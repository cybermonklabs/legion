import { readFileSync } from "node:fs";
import { join } from "node:path";
import { call, inView, type Person, type View } from "../agent-view-person";
import { type Copy, note, now, Unknown, until } from "./agent-view-copy";

type Line = { time: string; msg: string; claim?: string; architect?: string; error?: string };

const askedFor = "wake: a message to the root architect whose session ended starts it again";
const waited = "supervise: this start waits for its pod's update round";
const launched = "supervise: launched";
const byItself = "continued in its own session and charged nothing";
const rounds = 8;
const answerWait = 300_000;
const kept = "UNKNOWN the pod was not replaced";

function linesOf(pods: string, claim: string, from: string): Line[] {
  const logs = new Bun.Glob("legion_legion-daemon-*/daemon.log").scanSync(pods);
  const lines = [...logs].flatMap((path) => readFileSync(join(pods, path), "utf8").split("\n"));
  if (lines.length === 0) throw new Unknown("the copy has no log of the daemon");
  return lines.flatMap((text) => {
    const at = text.indexOf('{"time"');
    if (at < 0 || !text.includes(claim)) return [];
    try {
      const line = JSON.parse(text.slice(at)) as Line;
      return Date.parse(line.time) >= Date.parse(from) && line.msg ? [line] : [];
    } catch {
      return [];
    }
  });
}

const rowsWith = (view: View, role: "user" | "assistant", text: string) =>
  [...view.rows.values()].filter(
    (row) =>
      row.role === role && row.parts.some((part) => part.type === "text" && part.text.includes(text))
  );

export async function asked(
  copy: Copy,
  person: Person,
  session: string,
  control: boolean,
  idle: () => Promise<unknown>
): Promise<string[]> {
  const over = `Task acceptance of ${copy.issue} is done`;
  const finished = await inView(person, session, (view) =>
    view.until(() => rowsWith(view, "user", over).length > 0, 900_000)
  );
  if (!finished) throw new Unknown("the architect did not finish its task acceptance");
  const own = (await copy.claims()).findLast((claim) => claim.session === session);
  if (!own) throw new Unknown("the architect has no claim");
  note("the architect finished its task, and only a message starts it now:", own);
  const word = `word${Math.random().toString(36).slice(2, 8)}x`;

  for (let n = 1; n <= rounds; n++) {
    await idle();
    const before = await copy.pod();
    const from = now();
    const text = `${word}${n}`;
    const id = await inView(person, session, async (view) => {
      if (!control) await copy.order("end-pod");
      const sent = await call<{ id: string }>(person, "POST", `agents/${session}/comments`, {
        body: `Use no tool and reply with exactly this text: ${text}`,
        delivery: "steer",
      });
      const wrote = now();
      const answers = () => rowsWith(view, "assistant", text).length > 0;
      const answered = (await view.until(answers, answerWait)) ? now() : null;
      note(`round ${n}:`, { ended: from, wrote, answered, view: view.state });
      return answered ? sent.id : undefined;
    });
    const lines = linesOf(copy.logs, own.token, from);
    const first = (what: string) => lines.find(({ msg }) => msg.includes(what));
    for (const { time, msg, error = "" } of lines)
      if ([askedFor, waited, launched, byItself].some((what) => msg.includes(what)))
        note(`round ${n}, the daemon at ${time}: ${msg.slice(0, 130)}`, error.slice(0, 200));
    const wait = first(waited);
    const hit = first(askedFor) !== undefined && wait !== undefined && !first(byItself);
    const after = lines.find(({ msg, time }) => wait && msg.includes(launched) && time > wait.time);
    if (!id) {
      const why = hit ? `its start had to wait, and ${after ? "a" : "no"} later start was made` : "";
      return [`the agent does not answer the message of round ${n} in ${answerWait / 1000} s: ${why}`];
    }
    const pod = await copy.pod();
    note(`round ${n}, the pod before and after:`, { before, after: pod });
    if (!pod || pod.uid === before?.uid) return [kept];
    const seen = await inView(person, session, async (view) => {
      await view.readEarlier();
      return {
        messages: rowsWith(view, "user", text).filter((row) => row.dispatchMessageId === id).length,
        answers: rowsWith(view, "assistant", text).length,
      };
    });
    note(`round ${n}, in a fresh view:`, seen);
    if (seen.messages !== 1 || seen.answers !== 1)
      return [`a fresh view does not show the message of round ${n} and its answer once each`];
    const last = (await copy.claims()).findLast(({ token }) => token === own.token);
    if (last?.session !== session) return ["the agent has another session after the new pod"];
    if (hit && after) {
      note(`round ${n} hit it: the start waited at ${wait.time} and was made at ${after.time}`);
      return [];
    }
  }
  note(`no start had to wait in ${rounds} rounds. Each message started the agent and was answered once`);
  return [];
}

export const podKept = (found: string[]) => found.length === 1 && found[0] === kept;
