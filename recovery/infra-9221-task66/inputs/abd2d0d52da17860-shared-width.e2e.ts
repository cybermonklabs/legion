/** @stack real */
import { createProject, createIssue, createAsk, createComment, getIssue } from "./api";
import { nextFrames } from "./frames";
import { contentsPane, gotoIssue, marginShell, outlineControl, outlineSheet, phase } from "./issue-page";
import { blockNode, expectOpeningLanded, focusRow } from "./issue-page-g";
import { expect, test } from "./test";

const quote = "Resume at the last saved page";
const draft = "Check the last saved page again.";

test("a staged document keeps the same marked comment and unsent Reply across 1023 and 1024", async ({browser}) => {
  await phase(browser, async () => {
    await createProject({key: "SAVE", name: "Document recovery"});
    const issue = await createIssue({project: "SAVE", title: "Recover the last saved page", spec: `:::requirement{#r-recover}\n${quote} when a reader comes back.\n:::\n`});
    const slug = (await getIssue(issue.key)).artifacts?.find(a=>a.primary)?.slug;
    if (!slug) throw Error("Missing primary document");
    const other=await createComment(issue.key,{anchor:{artifact:"spec",quote:"a reader comes back"},body:"Which reader?"});
    const thread = await createComment(issue.key, {anchor:{artifact: "spec",quote}, body: "Which page should reopen?"});
    if (!thread.anchor?.mark_id) throw Error("Comment has no persisted mark");
    return {key:issue.key, node:blockNode(slug,"r-recover"), other:other.id,comment:thread.id, mark:thread.anchor.mark_id};
  }, async(page, data)=>{
    await page.setViewportSize({width:1440,height:900});
    await gotoIssue(page,`/issues/${data.key}/conversation`);
    await expectOpeningLanded(page);
    console.log("STAGED_ROW",JSON.stringify({...data,rows:await page.locator("[data-node-row]").evaluateAll(rows=>rows.map(x=>x.getAttribute("data-node-id")))}));
    const row = await focusRow(page,data.node);
    await page.keyboard.press("Enter");
    const doc = row.locator("[data-editor-box] [data-document-drawn]");
    await expect(doc).toBeVisible();
    const mark = doc.locator(`[data-id="${data.mark}"]`).first();
    await expect(mark).toContainText(quote);
    await mark.click();
    await nextFrames(page);
    console.log("STAGED_DRAWER", JSON.stringify(await page.evaluate(()=>({marks: Array.from(document.querySelectorAll("[data-document-drawn] [data-id]"),n=>n.getAttribute("data-id")),cards:Array.from(document.querySelectorAll("[data-margin-item]"),n=>n.getAttribute("data-margin-item")),active:document.activeElement?.outerHTML.slice(0,250),details:document.querySelector("[data-testid=desktop-margin-shell]")?.textContent?.slice(0,200)}))));
    const drawer = marginShell(page);
    const card = drawer.getByTestId(`margin-comment-${data.comment}`);
    await expect(drawer).toBeVisible();
    await expect(card).toContainText("Which page should reopen?");
    if (await card.getAttribute("aria-expanded") === "false") await card.getByRole("button", {expanded:false}).first().click();
    const field = card.getByRole("textbox",{name:"Reply",exact:true});
    await field.fill(draft);
    await field.press("Home");
    await field.press("Shift+ArrowRight");
    const original = await field.elementHandle();
    const url=page.url();
    const neighbor=drawer.getByTestId(`margin-comment-${data.other}`);
    await expect(neighbor).toContainText("Which reader?");
    const retained=[original,await card.elementHandle(),await neighbor.elementHandle()];
    const reads=async()=>field.evaluate((input:HTMLTextAreaElement,old)=>({value:input.value,same:input===old,focused:input===document.activeElement,start:input.selectionStart,end:input.selectionEnd}),original);
    const expected={value:draft,same:true,focused:true,start:0,end:1};
    await field.press("ArrowRight");
    expect(await reads()).not.toEqual(expected);
    await field.press("Shift+ArrowLeft");
    expect(await reads()).toEqual(expected);
    for(const width of [1440,1024,1023,1024,900,1440]) {
      await page.setViewportSize({width,height:900});
      await nextFrames(page);
      await expect(drawer).toBeVisible();
      await expect(card).toBeInViewport();
      await expect(mark).toContainText(quote);
      await expect(field).toHaveValue(draft);
      await expect(field).toBeFocused();
      await expect(page).toHaveURL(url);
      const state=await field.evaluate((input:HTMLTextAreaElement,old)=>({same:input===old,start:input.selectionStart,end:input.selectionEnd,connected:input.isConnected}),original);
      const box=await drawer.boundingBox();
      console.log("PRESERVED_REPLY",JSON.stringify({width,...data,url,box,state}));
      expect(state).toEqual({same:true,start:0,end:1,connected:true});
      await page.keyboard.type("c");
      await expect(field).toHaveValue("check the last saved page again.");
      await page.keyboard.press("Shift+ArrowLeft");
      await page.keyboard.type("C");
      const assertAccess=async()=>{
        await expect(field).toHaveValue(draft);await expect(field).toBeEnabled();
        for(const h of retained)expect(await h!.evaluate(n=>n.isConnected)).toBe(true);
        await field.scrollIntoViewIfNeeded();
        expect(await field.evaluate(el=>{const r=el.getBoundingClientRect(); const hit=document.elementFromPoint(r.left+r.width/2,r.top+Math.min(10,r.height/2));return el.tabIndex>=0 && !el.closest("[inert],[hidden]") && el.contains(hit)})).toBe(true);
        await field.click();await page.keyboard.press("Tab");await page.keyboard.press("Shift+Tab");await expect(field).toBeFocused();
      };
      if(width<1280){
        const fold=page.locator("[data-sidebar-fold] > button[aria-controls]");
        await fold.click();await expect(fold).toHaveAttribute("aria-expanded","true");await assertAccess();
        await fold.focus();await page.keyboard.press("Shift+M");await expect(fold).toHaveAttribute("aria-expanded","false");await assertAccess();
      }else await assertAccess();
      await field.press("Home");await field.press("Shift+ArrowRight");
    }
  });
});

test("Contents switches between Outline and the full-height pane on the same conversation at 1023 and 1024",async({browser})=>{
  await phase(browser,async()=>{
    await createProject({key:"READ",name:"Reading space"});
    const issue=await createIssue({project:"READ",title:"Read the upload plan"});
    for(let n=1;n<=48;n++) await createAsk(issue.key,{question:`Where is the copy of page ${n}?`});
    return issue.key;
  },async(page,key)=>{
    await page.setViewportSize({width:1023,height:768});
    await gotoIssue(page,`/issues/${key}/conversation`);
    const original=await page.locator("[data-issue-page]").elementHandle();
    const pane=contentsPane(page);const trigger=outlineControl(page);const sheet=outlineSheet(page);
    for(const width of [1023,1024,1023,1024,1180,1279,1280,1440,1664,1920,2560,3840,1024,1023]) {
      await page.setViewportSize({width,height:768});
      await nextFrames(page);
      const sidebar=page.locator("[data-issue-sidebar-slot]");
      if(width>=1280)await expect(sidebar).toBeVisible();
      const frame=width>=1280?(await sidebar.boundingBox())!.x:width;
      if(width===1280)expect(frame).toBeLessThan(1024);
      if(width>=1920)expect(frame).toBeGreaterThanOrEqual(1024);
      const split=frame>=1024;
      if(split){ await expect(pane).toBeVisible();await expect(trigger).toHaveCount(0); }
      else { await expect(pane).toHaveCount(0);await trigger.click();await expect(sheet).toBeVisible(); }
      const host=split?pane:sheet;
      const tree=host.getByRole("tree",{name:"Contents"});const entries=tree.getByRole("treeitem");
      await expect(entries).toHaveCount(48);
      await nextFrames(page);
      const box=await host.boundingBox(); if(!box) throw Error("No Contents box");
      const reading=await page.getByTestId("issue-column").evaluate(node=>{const style=getComputedStyle(node);return node.clientWidth-parseFloat(style.paddingLeft)-parseFloat(style.paddingRight)});
      const fit=await tree.evaluate(node=>({client:node.clientHeight,height:node.scrollHeight}));
      console.log("LIVE_CONTENTS",JSON.stringify({width,frame,box,reading,fit}));
      expect(await original!.evaluate(node=>node.isConnected)).toBe(true);
      expect(Math.round(box.y+box.height)).toBe(768);
      expect(box.width).toBe(split?Math.min(420,Math.max(280,Math.round(frame/4))):width);
      if(split)expect(reading).toBeGreaterThanOrEqual(600);
      expect(fit.client).toBeGreaterThanOrEqual(384);expect(fit.height).toBeGreaterThan(fit.client);
      const last=entries.last();const id=await last.getAttribute("data-contents-entry");if(!id)throw Error("Missing last entry");
      await last.scrollIntoViewIfNeeded();
      expect(await tree.evaluate(node=>node.scrollTop)).toBeGreaterThan(0);
      await last.click();
      const target=page.locator(`[data-node-row][data-node-id="${id}"]`);
      await expect(target).toBeFocused();await expect(target).toBeInViewport();
      if(!split)await expect(sheet).toHaveCount(0);
    }
  });
});
export const WHOLE_TEXT_LAST_WORD = "layoutlastwordreachable";
export const WHOLE_TEXT = `${"Every rendered word remains readable when the allocated body becomes narrower, without an extra action to reveal it. ".repeat(18)}${WHOLE_TEXT_LAST_WORD}`;
test("the seeded whole requirement ends with a visible last word before and after resizing",async({browser})=>{
 await phase(browser,async()=>{
   await createProject({key:"LONG",name:"Read the complete text"});
   const issue=await createIssue({project:"LONG",title:"Read to the end",spec:`:::requirement{#r-layout-text}\n${WHOLE_TEXT}\n:::\n`});
   const slug=(await getIssue(issue.key)).artifacts?.find(a=>a.primary)?.slug;
   if(!slug)throw Error("Missing primary document");return {key:issue.key,node:blockNode(slug,"r-layout-text")};
 },async(page,data)=>{
   await page.setViewportSize({width:1440,height:900});await gotoIssue(page,`/issues/${data.key}/conversation`);await expectOpeningLanded(page);
   const row=await focusRow(page,data.node);const words=row.locator("[data-node-words]").filter({hasText:WHOLE_TEXT_LAST_WORD});
   await expect(words).toHaveCount(1);
   const seen=[];
   for(const width of [1440,1023,1024,1920,3840,1440]){
    await page.setViewportSize({width,height:900});await page.evaluate(()=>document.fonts.ready);await nextFrames(page);await nextFrames(page);
    const more=await row.locator("[data-node-more]").count();
    const errors = await words.evaluate((el, lastWord) => {
      const failures: string[] = [];
      const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
      let last: Text | undefined;
      while (walker.nextNode()) {
        const node = walker.currentNode as Text;
        if (node.data.includes(lastWord)) last = node;
      }
      if (last === undefined) return ["the seeded last word is absent"];
      const range = document.createRange();
      const start = last.data.lastIndexOf(lastWord);
      range.setStart(last, start);
      range.setEnd(last, start + lastWord.length);
      // Scroll the actual final-word Range into reach, not the tall paragraph's centre.
      for (let at = last.parentElement; at !== null; at = at.parentElement) {
        const style = getComputedStyle(at);
        if (["auto", "scroll"].includes(style.overflowY) && at.scrollHeight > at.clientHeight) {
          const end = range.getBoundingClientRect();
          const box = at.getBoundingClientRect();
          at.scrollTop += end.bottom - box.bottom + 24;
        }
      }
      const end = range.getBoundingClientRect();
      window.scrollBy({ top: end.top - window.innerHeight / 2, behavior: "instant" });
      const rects = [...range.getClientRects()].filter((box) => box.width > 0 && box.height > 0);
      if (rects.length === 0) failures.push("the last word paints no Range rectangle");
      for (const rect of rects) {
        if (
          rect.left < -1 ||
          rect.right > document.documentElement.clientWidth + 1 ||
          rect.top < -1 ||
          rect.bottom > window.innerHeight + 1
        )
          failures.push(
            `last word is unreachable in the viewport: ${JSON.stringify(rect.toJSON())}`
          );
        const hit = document.elementFromPoint(
          rect.left + rect.width / 2,
          rect.top + rect.height / 2
        );
        if (hit === null || !el.contains(hit)) failures.push("another box covers the final word");
        for (let at: Element | null = last.parentElement; at !== null; at = at.parentElement) {
          const style = getComputedStyle(at);
          if (
            style.display === "none" ||
            style.visibility !== "visible" ||
            Number(style.opacity) === 0
          )
            failures.push(`${at.localName} hides the last word`);
          const box = at.getBoundingClientRect();
          const x = style.overflowX !== "visible";
          const y = style.overflowY !== "visible";
          if (
            (x && (rect.left < box.left - 1 || rect.right > box.right + 1)) ||
            (y && (rect.top < box.top - 1 || rect.bottom > box.bottom + 1))
          )
            failures.push(
              `${at.localName}[${at.getAttribute("data-node-id") ?? at.className}] clips the last word: ${JSON.stringify(rect.toJSON())} outside ${JSON.stringify(box.toJSON())}`
            );
        }
      }
      const owner = el.closest("[data-node-id]")?.getAttribute("data-node-id") ?? "node words";
      return failures.map((failure) => `${owner}: ${failure}`);
    }, WHOLE_TEXT_LAST_WORD);

    const record={width,more,errors};console.log("VISIBLE_END",JSON.stringify(record));if(more!==0||errors.length>0)seen.push(record);
   }
   expect(seen).toEqual([]);
 });
});
