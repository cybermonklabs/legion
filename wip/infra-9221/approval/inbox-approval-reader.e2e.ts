/** @stack real */
import { writeFileSync } from "node:fs";
import { createAsk, createIssue, createProject, requestApproval, withOpenedAsk } from "./api";
import { inboxPane, paneScroller, selectRow } from "./inbox-pane";
import { inboxAt } from "./inbox-pane-scroll";
import { asSession } from "./inbox-threads";
import { expect, type Page, test } from "./test";

const longTitle = "Restore interrupted document uploads after a connection drops and let the reader resume from the last saved page without losing notes";
const summary = "Review the recovery plan for interrupted uploads.";
const spec = `# Upload recovery

Keep the last saved page and all notes when a reader loses their connection. Let them continue on the same device when it comes back online.

## Save a checkpoint

After each page arrives, save its number and the file name together. Confirm the save before the reader starts the next page.

Keep notes in a separate draft until the upload finishes. A retry must never create a second copy of a note.

## Resume an upload

When the connection returns, compare the local file with the last saved version. Offer to resume only if they match.

If the file changed, show the saved page and the date of the last successful upload. Ask the reader which version to keep.

## Check the result

Open the saved document at the last page the reader visited. Confirm that the notes on that page still point to the same text.

## Try a slow connection

Disconnect after page three, add a note, and reconnect. Check that the upload continues at page four and that the note appears once.

## Try a different file

Replace the original file before reconnecting. Check that the reader can keep the saved copy without overwriting any changes.

## Roll back

If recovery fails, leave the last saved copy intact. Keep the draft available and offer a fresh upload.
`;
const out = process.env.TEST_UNDECLARED_OUTPUTS_DIR!;
const note = "Retain the saved copy until the next sync.";
const reply = "Can a second reader resume from the same page?";
const widths = [[1728,960],[1024,768],[390,844]] as const;
const neighbors = [
  ["Sync changes across devices", "Should a device keep its local copy while it is offline?"],
  ["Export a review", "Which version belongs in the exported copy?"],
  ["Reconnect after a timeout", "How long should an interrupted upload wait before it retries?"],
  ["Resolve conflicting edits", "Which changes should we flag for review?"],
  ["Share a document", "Who can edit the shared version?"]
] as const;
for (const colorScheme of ["dark", "light"] as const) {
  for (const [width, height] of widths) {
    const phone = width === 390;
    const touch = width !== 1728;
    test.describe(`${width} ${colorScheme}`, () => {
      test.use({ colorScheme, deviceScaleFactor: 1, hasTouch: touch });
      for (const length of ["long", "short"]) {
        test(`Document review ${length} ${width} ${colorScheme}${phone ? " @phone @phone-only" : ""}`, async ({page}, info) => {
          const title = length === "long" ? longTitle : "Resume interrupted uploads";
          await createProject({key:"CORE",name:"Core"});
          const issue = await createIssue({force:true,project:"CORE",title,spec});
          for (const [subject,question] of neighbors) {
            const row = await createIssue({force:true,project:"CORE",title:subject});
            await createAsk(row.key,{question});
          }
          const {ask} = withOpenedAsk(await requestApproval(issue.primary_artifact_id,{summary},asSession()));
          await page.setViewportSize({width,height});
          await page.goto(inboxAt(ask.id));
          if (phone) await selectRow(page,ask.id);
          const pane = inboxPane(page);
          const scroll = paneScroller(page);
          const approve = pane.getByRole("button",{name:"Approve",exact:true});
          const change = pane.getByRole("button",{name:"Request changes",exact:true});
          const field = pane.getByRole("textbox",{name:"Reply",exact:true});
          const file = `${out}/${width}-${colorScheme}-${length}`;
          await expect(pane).toContainText("Keep the last saved page and all notes");
          await expect(approve).toBeEnabled();
          await expect(change).toBeEnabled();
          await page.mouse.move(1,1);
          const take = async (state:string) => {
            await page.evaluate(async()=>{await document.fonts.ready;await new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve)));});
            const rec=await pane.evaluate(el=>{
              const rect=(n:Element)=>{const {x,y,width,height}=n.getBoundingClientRect();return {x,y,width,height}};
              const spot=(n:Element)=>{const b=rect(n);return {...b,hit:n.contains(document.elementFromPoint(b.x+b.width/2,b.y+b.height/2)),text:n.textContent?.trim()}};
              const region=el.querySelector<HTMLElement>("[data-inbox-pane-scroller]")!;
              return {width:innerWidth,height:innerHeight,dark:matchMedia("(prefers-color-scheme: dark)").matches,windowTop:scrollY,pageWidth:document.documentElement.scrollWidth,scroller:rect(region),depth:region.scrollTop,limit:region.scrollHeight-region.clientHeight,overflow:region.scrollWidth-region.clientWidth,rows:document.querySelectorAll("[data-inbox-row]").length,heading:el.querySelector("[data-review-title]")?.textContent,actions:[...el.querySelectorAll('[data-approval-request-approve],[data-approval-action="request-changes"]')].map(spot),hints:[...document.querySelectorAll('button kbd, [data-ask-card-head] kbd')].filter(n=>n.getClientRects().length>0).map(n=>n.textContent),agent:navigator.userAgent};
            });
            writeFileSync(`${file}-${state}.json`, JSON.stringify({...rec,ask:ask.id,issue:issue.key,title,project:info.project.name},null,2));
            await page.screenshot({path:`${file}-${state}.png`,animations:"disabled"});
            console.log("READER_VIEW",JSON.stringify({state,length,colorScheme,...rec}));
            return rec;
          };
          await scroll.evaluate(el=>el.scrollTop=0);
          const top=await take("top");
          const offset = Math.min(384,top.limit);
          expect(offset).toBeGreaterThan(0);
          await scroll.evaluate((el,at)=>el.scrollTop=at,offset);
          const down=await take("scroll");
          expect(top.depth).toBe(0);
          expect(down.depth).toBeGreaterThan(0);
          for(const v of [top,down]){
            expect(v.width).toBe(width);expect(v.height).toBe(height);
            expect(v.windowTop).toBe(0);expect(v.pageWidth).toBeLessThanOrEqual(width);
            expect(v.overflow).toBeLessThanOrEqual(1);
            expect(v.dark).toBe(colorScheme==="dark");
            expect(v.heading).toBe(title);
            expect(v.actions).toHaveLength(2);expect(v.actions.every(a=>a.hit)).toBe(true);
            expect(v.hints).toEqual([]);
            if(!phone)expect(v.rows).toBeGreaterThan(1);
          }
          for(const view of [top,down]){
            const [yes,askAgain]=view.actions;
            expect(Math.abs(yes!.y-askAgain!.y)).toBeLessThanOrEqual(1);
            if(touch)for (const a of view.actions)expect(Math.min(a.width,a.height)).toBeGreaterThanOrEqual(44);
          }
          if(length==="short" || colorScheme==="light")return;
          const press = async (n:typeof change) => {if(touch)await n.tap();else await n.click();};
          const dialog = page.getByRole("dialog").filter({has:page.getByRole("textbox")}).last();
          await press(change);
          await expect(dialog.getByRole("textbox").first()).toBeFocused();
          await page.keyboard.press("Escape");await expect(dialog).toHaveCount(0);
          await expect(approve).toBeEnabled();
          await scroll.evaluate(el=>el.scrollTop=0);
          const manage=pane.getByRole("button",{name:"Inbox actions",exact:true});
          await press(manage);await expect(pane.locator("[data-ask-card-head]")).toBeVisible();
          await press(manage);await expect(pane.locator("[data-ask-card-head]")).toBeHidden();
          await press(field);await page.keyboard.type(reply);await expect(field).toHaveValue(reply);
          const add=pane.getByRole("button",{name:"Add note",exact:true});const oldTop=(await add.boundingBox())!.y;
          await press(add);
          const shownNote=pane.locator("[data-review-note]");
          console.log("PRESS_NOTE",JSON.stringify({before:oldTop,after:(await shownNote.boundingBox())?.y,expanded:await shownNote.getAttribute("aria-expanded")}));
          await expect(shownNote).toHaveAttribute("aria-expanded","true");
          const field2=pane.getByRole("textbox",{name:/Note .optional./i});
          await press(field2);await page.keyboard.type(note);await expect(field2).toHaveValue(note);
          if(width===1024){
            for(const [target,value] of [[field,reply],[field2,note]] as const){
              await target.focus();await target.press("Control+Home");await target.press("Shift+ArrowRight");
              const old=await target.elementHandle();
              for(const w of [1023,390,1024]){
                await page.setViewportSize({width:w,height});
                await page.evaluate(()=>new Promise(r=>requestAnimationFrame(()=>requestAnimationFrame(r))));
                await expect(target).toBeFocused();await expect(target).toHaveValue(value);
                const state=await target.evaluate((n:HTMLTextAreaElement,prev)=>[n===prev,n.isConnected,n.selectionStart,n.selectionEnd],old);
                expect(state).toEqual([true,true,0,1]);
                await page.keyboard.type("X");await expect(target).toHaveValue("X"+value.slice(1));
                await target.press("Shift+ArrowLeft");await page.keyboard.type(value.charAt(0));await target.press("Shift+ArrowLeft");
                await expect(field).toHaveValue(reply);await expect(field2).toHaveValue(note);
                console.log("DRAFT_FOLD",JSON.stringify({w,field:value===note?"note":"reply",state}));
              }
            }
          }
          await scroll.focus();await page.keyboard.press("Shift+R");
          await expect(dialog.getByRole("textbox").first()).toBeFocused();await page.keyboard.press("Escape");
          await expect(dialog).toHaveCount(0);await expect(field).toHaveValue(reply);await expect(field2).toHaveValue(note);
        });
      }
    });
  }
}

async function headButtonsNamedByChromium(page: Page, name: string): Promise<number> {
  const cdp = await page.context().newCDPSession(page);
  try {
    const { root } = await cdp.send("DOM.getDocument", { depth: 0 });
    const { nodeId } = await cdp.send("DOM.querySelector", {
      nodeId: root.nodeId,
      selector: '[data-testid="inbox-pane"]',
    });
    const { nodes } = await cdp.send("Accessibility.queryAXTree", {
      accessibleName: name,
      nodeId,
      role: "button",
    });
    return nodes.filter((node) => node.ignored !== true).length;
  } finally {
    await cdp.detach();
  }
}


test("The Inbox keeps the current review shortcuts and exposes their names to assistive technology", async ({page})=>{
  await page.setViewportSize({width:1728,height:960});
  await createProject({key:"CORE",name:"Core"});
  const issue=await createIssue({force:true,project:"CORE",title:longTitle,spec});
  const {ask}=withOpenedAsk(await requestApproval(issue.primary_artifact_id,{summary},asSession()));
  await page.goto("/settings#keyboard-shortcuts");
  const settings=page.getByRole("region",{name:"Keyboard shortcuts"});
  const filter=settings.getByRole("searchbox",{name:"Filter actions"});
  await filter.fill("Request changes");
  const row = settings.getByRole("region", { name: "Inbox", exact: true })
    .getByRole("listitem", { name: "Request changes", exact: true });
  await row.getByRole("button",{name:"Change Shift+R",exact:true}).click();
  await page.keyboard.press("Alt+F7");await filter.click();
  await expect(row.getByRole("button",{name:"Change Alt+F7",exact:true})).toBeVisible();
  await page.goto(inboxAt(ask.id));
  const pane=inboxPane(page);
  await expect(pane).toContainText("Keep the last saved page and all notes");
  const approve=pane.getByRole("button",{name:"Approve",exact:true});
  const changes=pane.getByRole("button",{name:"Request changes",exact:true});
  await expect(approve).toHaveAttribute("aria-keyshortcuts","A");
  await expect(changes).toHaveAttribute("aria-keyshortcuts","Alt+F7");
  for(const name of ["Approve","Request changes"])await expect.poll(()=>headButtonsNamedByChromium(page,name)).toBe(1);
  const issueLink=pane.getByRole("link",{name:`${issue.key} ${longTitle}`,exact:true});
  await expect(issueLink).toBeVisible();
  const shown=pane.getByRole("button",{name:"Inbox actions",exact:true});
  await shown.click();
  const head=pane.locator("[data-ask-card-head]");
  await expect(head.getByRole("button",{name:/^Snooze CORE-1: Approve/})).toBeVisible();
  await head.locator("[data-ask-more]").click();
  const actions=head.locator("[data-ask-more-menu]");
  await expect(actions.getByRole("menuitem",{name:"Open page"})).toBeVisible();
  await expect(actions.locator("[data-copy-ref] button")).toBeVisible();
  await page.keyboard.press("Escape");await expect(actions).toBeHidden();
  await shown.click();
  const dialog=page.getByRole("dialog",{name:"Request changes"});
  const writes:string[]=[];
  page.on("request",r=>{if(r.method()==="POST"&&/\/(reviews|approval-requests|answer)$/.test(new URL(r.url()).pathname))writes.push(r.url());});
  await paneScroller(page).focus();
  await page.keyboard.press("Shift+R");await expect(dialog).toHaveCount(0);
  await page.keyboard.press("Alt+F7");await expect(dialog.getByLabel("Reason")).toBeFocused();
  await page.keyboard.press("Escape");await expect(dialog).toHaveCount(0);
  expect(writes).toEqual([]);
  const changesBox=await changes.boundingBox();
  await paneScroller(page).focus();
  // F8 drives this private demonstration only. No application shortcut is assigned.
  await page.evaluate(()=>{
    const clear=()=>document.body.removeAttribute("data-review-peek");
    window.addEventListener("keydown",(ev)=>{
      if(ev.key==="F8" && !(ev.target as HTMLElement)?.closest('textarea, input, [contenteditable=true]'))document.body.setAttribute("data-review-peek","");else clear();
    });
    window.addEventListener("keyup",clear);window.addEventListener("blur",clear);
  });
  const hints=pane.locator("[data-review-hints]");
  await expect(hints).toBeHidden();await page.keyboard.down("F8");
  await expect(hints).toBeVisible();await expect(hints).toContainText("F7");
  await expect(hints).toHaveAttribute("aria-hidden","true");
  expect(await changes.boundingBox()).toEqual(changesBox);
  await page.screenshot({path:`${out}/held-hints-remapped.png`,animations:"disabled"});
  await page.keyboard.up("F8");await expect(hints).toBeHidden();
  await page.keyboard.down("F8");await expect(hints).toBeVisible();
  await page.evaluate(()=>window.dispatchEvent(new Event("blur")));await expect(hints).toBeHidden();
  await page.keyboard.up("F8");
  const replyBox=pane.getByRole("textbox",{name:"Reply",exact:true});
  await replyBox.fill("No reply sent.");await page.keyboard.down("F8");await expect(hints).toBeHidden();await page.keyboard.up("F8");
  await replyBox.press("b");await expect(replyBox).toHaveValue("No reply sent.b");expect(writes).toEqual([]);
  console.log("REVIEW_A11Y",JSON.stringify({approve:await approve.getAttribute("aria-keyshortcuts"),change:await changes.getAttribute("aria-keyshortcuts"),writes,request:ask.id}));
});
