import difflib
import pathlib
import subprocess

root = pathlib.Path.cwd()
base = '343ff5b43f7e67ad532bb760b094ef4e7c5ef422'
web = 'packages/dispatch/web/src/'
patch = []


def update(path, replacements):
    before = subprocess.check_output(['git', 'show', f'{base}:{path}'], cwd=root, text=True)
    after = before
    for old, new in replacements:
        if after.count(old) != 1:
            raise ValueError(f'{path}: expected 1 anchor, found {after.count(old)} for {old!r}')
        after = after.replace(old, new)
    patch.extend(difflib.unified_diff(before.splitlines(True), after.splitlines(True), f'a/{path}', f'b/{path}'))


update(web + 'features/project/IssueBoard.test.tsx', [
    ('    await stopTheLateWrite(queryClient);\n    await tick(1_000);\n    expect(boardFocus()).toBe("CORE-2 Bravo in in_progress");',
     '''    const observed = [boardFocus()];
    const record = () => observed.push(boardFocus());
    document.addEventListener("focusin", record, true);
    try {
      await stopTheLateWrite(queryClient);
      await tick(1_000);
      console.info("FOCUS_UNIT", JSON.stringify({ observed, active: boardFocus() }));
      expect(boardFocus()).toBe("CORE-2 Bravo in in_progress");
    } finally {
      document.removeEventListener("focusin", record, true);
    }'''),
])
update('packages/dispatch/e2e/board-pages.e2e.ts', [
    ('  let refusal: Route | undefined;\n  await page.route("**/api/v1/issues/WIN-3",',
     '''  page.on("console", (message) => {
    if (message.text().startsWith("FOCUS_")) console.info(message.text());
  });
  let refusal: Route | undefined;
  await page.route("**/api/v1/issues/WIN-3",'''),
    ('  await expect(restored, "the refused move left the focus off the card").toBeFocused();',
     '''  const traceBeforeAssertion = await page.evaluate(() => {
    const active = document.activeElement;
    return {
      observed: (window as unknown as BoardFocusWindow).boardFocusSeen,
      active: active?.getAttribute("aria-label"),
      tag: active?.tagName,
      list: active?.hasAttribute("data-board-list"),
    };
  });
  console.info("FOCUS_BROWSER", JSON.stringify(traceBeforeAssertion));
  await expect(restored, "the refused move left the focus off the card").toBeFocused();'''),
])
update(web + 'features/project/IssueBoard.tsx', [
    ('    if (!stands) {\n      cancelCardRequest();',
     '''    if (claim.key === "CORE-2" || claim.key === "WIN-3") {
      console.info("FOCUS_OWNER", JSON.stringify({
        key: claim.key, at, standing: stands, ended: claim.ended, reading,
        card: card?.getAttribute("aria-label"),
        active: active?.getAttribute("aria-label"), activeTag: active?.tagName,
        held: claim.held.getAttribute("aria-label"), heldConnected: claim.held.isConnected,
        cell: claim.cell, from: claim.from,
      }));
    }
    if (!stands) {
      cancelCardRequest();'''),
    ('      if (!ours(active)) {\n        if (own !== null) moveFocus.current = null;',
     '''      if (key === "CORE-2" || key === "WIN-3") {
        console.info("FOCUS_RESTORED", JSON.stringify({ key, ownsActive: ours(active),
          cell: own?.cell, from: own?.from, held: own?.held.getAttribute("aria-label"),
          active: active?.getAttribute("aria-label"), activeTag: active?.tagName,
        }));
      }
      if (!ours(active)) {
        if (own !== null) moveFocus.current = null;'''),
    ('      if (drawOwed) own.ended = true;',
     '''      if (key === "CORE-2" || key === "WIN-3") {
        console.info("FOCUS_SETTLED", JSON.stringify({ key, drawOwed, drawn, owed,
          active: document.activeElement?.getAttribute("aria-label"),
          held: own.held.getAttribute("aria-label"), heldConnected: own.held.isConnected,
        }));
      }
      if (drawOwed) own.ended = true;'''),
])
update(web + 'components/RowWindow.tsx', [
    ('    if (!focusLost() || mountedRow(noted.key) !== null) return;\n    focusOwnStop(list);',
     '''    if (!focusLost() || mountedRow(noted.key) !== null) return;
    if (noted.key === "CORE-2" || noted.key === "WIN-3") {
      console.info("FOCUS_WINDOW", JSON.stringify({ key: noted.key,
        stillLoaded: keys.includes(noted.key), list: list.getAttribute("aria-label"),
        active: document.activeElement?.getAttribute("aria-label"),
        activeTag: document.activeElement?.tagName,
      }));
    }
    focusOwnStop(list);'''),
])
pathlib.Path(__file__).with_name('focus-diagnostic.patch').write_text(''.join(patch))
print(f'{len(patch)} diagnostic patch lines from the original combined tree')
