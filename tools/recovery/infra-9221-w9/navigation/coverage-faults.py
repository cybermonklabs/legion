from pathlib import Path
from sys import argv

fault, filename = argv[1:]
path = Path(filename)
source = path.read_text()
hover = "    await row.trigger.hover();"
claim_hover = "  await holder.hover();"
date_check = "  await expect(time, visibleTime).toBeVisible();"

faults = {
    "role": (
        hover,
        '''    await page.evaluate(() => {
      new MutationObserver(() => document.querySelector('[role="tooltip"]')?.removeAttribute('role'))
        .observe(document, { subtree: true, childList: true });
    });''',
    ),
    "description": (
        hover,
        '''    await row.trigger.evaluate(node => {
      new MutationObserver(() => {
        if (node.hasAttribute('aria-describedby')) node.removeAttribute('aria-describedby');
      }).observe(node, { attributes: true, attributeFilter: ['aria-describedby'] });
    });''',
    ),
    "wrong-key": (
        hover,
        '''    if (row.name === "peek") {
      await page.evaluate(() => {
        new MutationObserver(() => {
          const key = document.querySelector('[role="tooltip"] kbd');
          if (key && key.textContent !== 'x') key.textContent = 'x';
        }).observe(document, { subtree: true, childList: true });
      });
    }''',
    ),
    "issue-popup": (
        claim_hover,
        '''  await holder.evaluate(node => {
    const tip = document.createElement('span');
    tip.setAttribute('role', 'tooltip');
    tip.textContent = 'Unexpected issue claim tooltip';
    node.after(tip);
  });''',
    ),
    "delayed-issue-popup": (
        claim_hover,
        '''  await holder.evaluate(node => {
    window.setTimeout(() => {
      const tip = document.createElement('span');
      tip.setAttribute('role', 'tooltip');
      tip.textContent = 'Unexpected delayed issue claim tooltip';
      node.after(tip);
    }, 350);
  });''',
    ),
    "issue-date": (date_check, "  await time.evaluate(node => { node.textContent = ''; });"),
    "hidden-issue-date": (
        date_check,
        "  await time.evaluate(node => { node.style.setProperty('visibility', 'hidden'); });",
    ),
}

if fault == "caller":
    before = "const rows = navigationTooltips(page);"
    after = 'const rows = navigationTooltips(page).filter(row => row.name !== "search");'
else:
    before, injected = faults[fault]
    after = f"{before}\n{injected}" if before == claim_hover else f"{injected}\n{before}"

if source.count(before) != 1:
    raise SystemExit(f"Expected exactly one source anchor for {fault}")
path.write_text(source.replace(before, after))
