from pathlib import Path
from sys import argv

fault, filename = argv[1:]
path = Path(filename)
source = path.read_text()
before, after = {
    "role": (
        'if (action === "hover") await trigger.hover();',
        '''if (action === "hover") {
        await page.evaluate(() => {
          new MutationObserver(() => document.querySelector('[role="tooltip"]')?.removeAttribute('role'))
            .observe(document, { subtree: true, childList: true });
        });
        await trigger.hover();
      }''',
    ),
    "description": (
        'if (action === "hover") await trigger.hover();',
        '''if (action === "hover") {
        await trigger.evaluate(node => {
          new MutationObserver(() => node.removeAttribute('aria-describedby'))
            .observe(node, { attributes: true, attributeFilter: ['aria-describedby'] });
        });
        await trigger.hover();
      }''',
    ),
    "caller": (
        "const rows = navigationTooltips(page);",
        'const rows = navigationTooltips(page).filter(row => row.name !== "search");',
    ),
    "issue-popup": (
        "  await holder.hover();",
        '''  await holder.hover();
  await holder.evaluate(node => {
    const tip = document.createElement('span');
    tip.setAttribute('role', 'tooltip');
    tip.textContent = 'Unexpected issue claim tooltip';
    node.after(tip);
  });''',
    ),
    "issue-date": (
        '  await expect(time, "issue claim is missing its full date and time").toContainText(full);',
        '''  await time.evaluate(node => { node.textContent = ''; });
  await expect(time, "issue claim is missing its full date and time").toContainText(full);''',
    ),
}[fault]
if source.count(before) != 1:
    raise SystemExit(f"Expected exactly one insertion point for {fault}")
path.write_text(source.replace(before, after))
