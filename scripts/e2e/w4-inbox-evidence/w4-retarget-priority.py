import subprocess

path = 'packages/dispatch/e2e/list-parts.e2e.ts'
tree = '69f18c3114267217aa2f18e621f6b4a6926381c1'
source = subprocess.check_output(['git', 'show', f'{tree}:{path}'], text=True)
old = '''    const tag = listForm(row, "priority", "tag");
    const words = inheritedWords(seeded);
    const tooltip = page.getByRole("tooltip").filter({ hasText: words });
    await expect(tag).toHaveAccessibleName(words);'''
new = '''    const words = `P0 · from ${seeded.parent.key}`;
    const tag = row.getByRole("img", { name: words, exact: true });
    const tooltip = page.getByRole("tooltip").filter({ hasText: words });
    await expect(tag).toBeVisible();'''
if source.count(old) != 1:
    raise SystemExit('Expected exactly one obsolete compact-priority locator')
print(source.replace(old, new), end='')
