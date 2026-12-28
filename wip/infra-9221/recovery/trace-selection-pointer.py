#!/usr/bin/env python3
from pathlib import Path

path = Path("packages/dispatch/e2e/table-controls-interactions.e2e.ts")
source = path.read_text()
needle = "  await scroller.click({ position: { x: 4, y: 60 } });\n"
assert source.count(needle) == 1
before = '''  await scroller.evaluate((node) => {
    const trace: unknown[] = [];
    Reflect.set(window, "inboxPointerTrace", trace);
    const describe = (element: EventTarget | null) => element instanceof Element ? {
      tag: element.tagName,
      role: element.getAttribute("role"),
      testId: element.getAttribute("data-testid"),
      tabIndex: element.getAttribute("tabindex"),
      card: element.closest("[data-ask-card]")?.getAttribute("data-ask-card"),
      isScroller: element === node,
    } : null;
    const bounds = node.getBoundingClientRect();
    trace.push({ phase: "before", hit: describe(document.elementFromPoint(bounds.left + 4, bounds.top + 60)), active: describe(document.activeElement) });
    for (const type of ["pointerdown", "mousedown", "click"]) {
      document.addEventListener(type, (event) => {
        const hit = event instanceof MouseEvent ? { x: event.clientX, y: event.clientY, element: describe(document.elementFromPoint(event.clientX, event.clientY)) } : null;
        const active = describe(document.activeElement);
        const target = describe(event.target);
        setTimeout(() => trace.push({ phase: type, hit, target, active, defaultPrevented: event.defaultPrevented, after: describe(document.activeElement) }), 0);
      }, { capture: true, once: true });
    }
  });
'''
after = '''  await nextFrames(page);
  const trace = await page.evaluate(() => Reflect.get(window, "inboxPointerTrace"));
  await test.info().attach("selection-pointer", { body: JSON.stringify(trace), contentType: "application/json" });
  console.log(`SELECTION_POINTER ${JSON.stringify(trace)}`);
'''
path.write_text(source.replace(needle, before + needle + after))
