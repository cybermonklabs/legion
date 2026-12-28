/** @stack real the reading pane draws the document under review from its live room */
import {
  answerAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getArtifact,
  getAsk,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { holdFirstRequest, indexedBlockAsk } from "./editor";
import { nextFrames } from "./frames";
import { drawer, peekTrigger } from "./inbox-drawer";
import { inboxPane, paneScroller, selectedRow, selectRow } from "./inbox-pane";
import { decisionBlock } from "./inbox-reading-pane";
import { PHONE_LAYOUT_WIDTH, SPLIT_WIDTH } from "./reading-pane";
import { navigateInApp } from "./sends";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const session = {
  actor: { id: "e2e-approval-message", kind: "session" as const },
  as: "agent" as const,
};

const PROJECT = "MSG";

const INBOX = "/?assignee=everyone";

function inboxAt(askId: string): string {
  return `/?item=${askId}&assignee=everyone`;
}

function documentRead(artifactId: string): RegExp {
  return new RegExp(`/api/v1/artifacts/${artifactId}$`, "u");
}

const WORDS_BEFORE = "The retry budget is three attempts per lease.";
const WORDS_AFTER = "The retry budget is seven attempts per lease.";
const REMOVED_WORD = "three";
const ADDED_WORD = "seven";
const SPEC = [
  "# Mirror rollout",
  "",
  "The mirror replays what the ledger wrote while it was away.",
  "",
  WORDS_BEFORE,
  "",
].join("\n");

const RICH_OPENING = "The ledger moves onto the mirror clock this week, in two steps:";
const RICH_STEPS = [
  "the ledger stops writing its own clock;",
  "the mirror answers for it from then on.",
];
const RICH_LINK_TEXT = "the rollout note";
const RICH_LINK_HREF = "https://example.test/rollout-note";
const RICH_CLOSING = `The window and the rollback are written down in ${RICH_LINK_TEXT}.`;
const RICH_SUMMARY = [
  RICH_OPENING,
  "",
  ...RICH_STEPS.map((step) => `- ${step}`),
  "",
  `The window and the rollback are written down in [${RICH_LINK_TEXT}](${RICH_LINK_HREF}).`,
].join("\n");

const HELD_SUMMARY = "The mirror takes the clock on Thursday.";

const FALLBACK_MARK = "The fallback note names the window and who signs it off.";
const FALLBACK_SUMMARY = `The export window moves to Sunday.\n\n${FALLBACK_MARK}`;

const TWO_DOCUMENT_SUMMARY = "The live sync replaces the nightly export.";

const REPLIED_SUMMARY = "The ledger hands its clock to the mirror at the next lease.";
const PERSON_REPLY = "Does the mirror keep the clock if the lease moves mid-replay?";
const AGENT_REPLY = "It does: the lease carries the clock's last reading to whoever holds it next.";
const READER_REPLY = "Then name that reading in the rollout note before I approve.";

const VERIFICATION = [
  "# Verification",
  "",
  "The mirror answers a replay request within one minute of the lease moving.",
  "",
].join("\n");

interface Seed {
  artifactId: string;
  askId: string;
  issueKey: string;
  question: string;
  specName: string;
}

async function seedApproval(summary: string, specText = SPEC): Promise<Seed> {
  await createProject({ key: PROJECT, name: "Mirror rollout" });
  const issue = await createIssue({ project: PROJECT, spec: specText, title: "Mirror rollout" });
  const artifactId = issue.primary_artifact_id;
  const opened = withOpenedAsk(await requestApproval(artifactId, { summary }, session));
  expect(opened.version).toBe(1);
  const spec = await getArtifact(artifactId);
  expect(opened.ask.question).toBe(`Approve ${spec.name} (version 1)? ${summary}`);
  return {
    artifactId,
    askId: opened.ask.id,
    issueKey: issue.key,
    question: opened.ask.question,
    specName: spec.name,
  };
}


for (const replyCount of [0, 3]) {
  // SLOW(>=2s): read a long approval at three widths and verify the submitted note on the server.
  test(`review each document from discussion with ${replyCount} replies @phone`, async ({
    page,
  }) => {
    test.slow();
    const paragraphs = Array.from(
      { length: 3000 },
      (_, index) => `Step ${index + 1}: the queue drains shard ${index + 1}.`
    );
    const first = await seedApproval(HELD_SUMMARY, `# Drain steps\n\n${paragraphs.join("\n\n")}\n`);
    await answerAsk(first.askId, { expected_edited_at: null, selected: ["Approve"] });
    await editArtifact(
      first.artifactId,
      { ops: [{ after: "end", markdown: "Version 2: wait two hours after the drain.", op: "insert" }] },
      session
    );
    const request = withOpenedAsk(await requestApproval(first.artifactId, { summary: HELD_SUMMARY }, session));
    expect(request.version).toBe(2);
    expect(request.ask.approval?.approved?.version).toBe(1);
    const seed = { ...first, askId: request.ask.id };
    for (const body of [PERSON_REPLY, AGENT_REPLY, READER_REPLY].slice(0, replyCount)) {
      await createComment(seed.issueKey, { ask_id: seed.askId, body }, session);
    }
    await page.setViewportSize({width:1440,height:900});
    await page.goto(inboxAt(seed.askId));
    const pane = inboxPane(page);
    const version = pane.getByRole("region", { name: "Document version 2" });
    await expect(version).toBeVisible();
    const thread = pane.getByTestId(`thread-${seed.askId}`);
    const actions = pane.locator("[data-inbox-approval-controls]");
    const note = actions.getByRole("textbox", { name: "Note (optional)" });
    const approve = actions.getByRole("button", { name: "Approve", exact: true });
    const changes = actions.getByRole("button", { name: "Request changes", exact: true });
    for(const width of [1440,1024,390]){
      await page.setViewportSize({width,height:width===390?844:width===1024?768:900});
      const scroller=paneScroller(page);
      await scroller.evaluate(el=>el.scrollTop=0);
      await nextFrames(page);
      await expect(thread).toHaveCount(1);
      await expect(thread.locator("[data-reply]")).toHaveCount(Math.min(replyCount,2));
      await expect(pane.locator("[data-ask-kind]")).toHaveCount(1);
      await expect.poll(async ()=>(await version.boundingBox())?.height ?? 0).toBeGreaterThan(100_000);
      const discussion=await thread.boundingBox();const doc=await version.boundingBox();
      if(!discussion || !doc)throw Error("thread or document absent");
      expect(discussion.y+discussion.height).toBeLessThanOrEqual(doc.y);
      if(replyCount){
        await expect(thread.getByText(READER_REPLY,{exact:true})).toBeVisible();
        await expect(thread.locator("[data-thread-order]")).toHaveCount(1);
      }
      const reach=pane.getByRole("button",{name:"Review document",exact:true});
      if(await reach.isVisible()) await reach.click();
      for (const button of [approve,changes])await expect(button).toBeInViewport();
      const opener=pane.getByRole("button",{name:"Add note",exact:true});
      if(await opener.isVisible()) await opener.click();
      await expect(note).toBeVisible();
      if(width===1440)await note.fill("Approved with the tested retry budget.");
      const draft=await note.elementHandle();
      for (const fraction of [0.5,1]) {
        await scroller.evaluate((node,part)=>{node.scrollTop=(node.scrollHeight-node.clientHeight)*part},fraction);
        await nextFrames(page);
        const readings=[];
        for(const target of [note,approve,changes]){
          await expect(target).toBeInViewport();
          const read=await target.evaluate(el=>{const {x,y,width,height}=el.getBoundingClientRect(); const hit=el.contains(document.elementFromPoint(x+width/2,y+height/2));return {x,y,width,height,hit}});
          readings.push(read);expect(read.hit).toBe(true);
        }
        expect(await draft!.evaluate(el=>el.isConnected)).toBe(true);
        await expect(note).toHaveValue("Approved with the tested retry budget.");
        console.log("LONG_REVIEW",JSON.stringify({width,replyCount,fraction,doc,discussion,readings}));
      }
    }
    await approve.click();
    await expect.poll(async ()=>(await getAsk(seed.askId)).ask.answer?.text).toBe("Approved with the tested retry budget.");
    await expect.poll(async () => (await getArtifact(seed.artifactId)).approval).toMatchObject({
      state: "approved",
      version: request.version,
    });
  });
}
