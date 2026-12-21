// Run after a private files-store answer fixture has seeded two stopped, answerable agents.
// bun scripts/e2e/lib/answer-browser-proof.ts <fixture.json> <absolute-output-directory>
import { randomUUID } from "node:crypto";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { isAbsolute, join } from "node:path";

type Agent = { issue: string; session: string; role: string; token: string; fact: string };
type Fixture = { base: string; login: string; tester: Agent; alternate: Agent };
type Route = "mention" | "collaborator";
type BrowserEvidence = {
  comment?: string;
  message?: string;
  session?: string;
  issue?: string;
  target?: string;
  conversation?: string;
  storedAnswer?: string;
  answer?: string;
};

function mismatches(route: Route, evidence: BrowserEvidence, agent: Agent): string[] {
  const wantedIssue = `/issues/${encodeURIComponent(agent.issue)}/collaborators`;
  const wantedConversation = `/agents/${encodeURIComponent(agent.session)}/live`;
  const destination =
    evidence.session === agent.session &&
    (route === "mention"
      ? evidence.issue === agent.issue &&
        evidence.target === `role:${agent.token}` &&
        evidence.comment
      : evidence.issue === wantedIssue &&
        evidence.conversation === wantedConversation &&
        evidence.message);
  const fact = evidence.answer?.includes(agent.fact) && evidence.storedAnswer?.includes(agent.fact);
  return [...(destination ? [] : ["destination"]), ...(fact ? [] : ["fact"])];
}

const [fixturePath, out] = process.argv.slice(2);
if (!fixturePath || !out || !isAbsolute(fixturePath) || !isAbsolute(out)) {
  throw new Error(
    "usage: answer-browser-proof <absolute-fixture.json> <absolute-evidence-directory>"
  );
}
const fixture = JSON.parse(await readFile(fixturePath, "utf8")) as Fixture;
const base = new URL(fixture.base);
if (
  base.protocol !== "http:" ||
  base.hostname !== "127.0.0.1" ||
  !base.port ||
  base.pathname !== "/" ||
  base.username ||
  base.password ||
  base.search ||
  base.hash
) {
  throw new Error("the browser proof accepts only a private loopback Dispatch origin");
}
for (const agent of [fixture.tester, fixture.alternate]) {
  if (!agent.issue || !agent.session || !agent.role || !agent.token || !agent.fact) {
    throw new Error(
      "both stopped fixture agents must name an issue, session, role, role token and saved fact"
    );
  }
}
if (
  !fixture.login ||
  fixture.tester.session === fixture.alternate.session ||
  fixture.tester.token === fixture.alternate.token ||
  fixture.tester.fact === fixture.alternate.fact
) {
  throw new Error("the two answerable fixture agents must have distinct routes and saved facts");
}
await mkdir(out, { recursive: true, mode: 0o700 });
const driver = new URL("./dispatch-user-turns.ts", import.meta.url).pathname;
const run = randomUUID();
const verdicts: { route: Route; positive: string; control: string[] }[] = [];
for (const route of ["mention", "collaborator"] as const) {
  for (const [name, agent] of [
    ["positive", fixture.tester],
    ["wrong-route", fixture.alternate],
  ] as const) {
    const proof = join(out, `${route}-${name}`);
    const question = `What marker did you record for your last finding? (browser proof ${run} ${route} ${name})`;
    const browser = Bun.spawn(
      [
        process.execPath,
        driver,
        route,
        base.origin,
        fixture.login,
        agent.issue,
        agent.session,
        route === "mention" ? agent.token : agent.role,
        question,
        "240",
        proof,
      ],
      { stdout: "pipe", stderr: "pipe" }
    );
    const [code, text, errors] = await Promise.all([
      browser.exited,
      new Response(browser.stdout).text(),
      new Response(browser.stderr).text(),
    ]);
    await Promise.all([
      writeFile(`${proof}.json`, text, { mode: 0o600 }),
      writeFile(`${proof}.stderr`, errors, { mode: 0o600 }),
    ]);
    if (code !== 0)
      throw new Error(
        `${route}/${name} did not complete its real browser journey; see ${proof}.json and ${proof}.stderr`
      );
    const evidence = JSON.parse(text) as BrowserEvidence;
    const observed = mismatches(route, evidence, agent);
    if (observed.length !== 0)
      throw new Error(`${route}/${name} failed at its own fixture ${observed.join(" and ")}`);
    if (name === "wrong-route") {
      const rejected = mismatches(route, evidence, fixture.tester);
      if (!rejected.includes("destination") || !rejected.includes("fact")) {
        throw new Error(
          `${route}: the completed alternate conversation did not reject both tester expectations`
        );
      }
      verdicts.push({ route, positive: "tester answered", control: rejected });
    }
  }
}
await writeFile(join(out, "verdicts.json"), `${JSON.stringify(verdicts, null, 2)}\n`, {
  mode: 0o600,
});
