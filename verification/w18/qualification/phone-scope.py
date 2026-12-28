from pathlib import Path
import sys

mode, stock_name, witness_name = sys.argv[1:]
assert mode in {"control", "scoped", "witness"}


def replace_in_case(path, marker, before, after):
    file = Path(path)
    content = file.read_text()
    assert content.count(marker) == 1, (file, marker)
    prefix, case = content.split(marker, 1)
    assert case.count(before) >= 1, (file, before)
    file.write_text(prefix + marker + case.replace(before, after, 1))


def add_control(path, marker, indent):
    broad_link = 'const link = page.getByRole("link", { name: "Source document", exact: true });'
    backlink_count = '''await expect(
  page.getByRole("region", { name: "Referenced by" })
    .getByRole("link", { name: "Source document", exact: true })
).toHaveCount(2);'''
    statements = backlink_count.splitlines() + [broad_link, "await expect(link).toHaveCount(3);"]
    replace_in_case(path, marker, indent + broad_link, "\n".join(indent + row for row in statements))


stock = 'test("a live project quote keeps selected words across paragraphs and links to the first block @phone"'
witness = 'test(`W18 acceptance: send a pending quote after an edit ${edit} @phone`'
if mode == "control":
    add_control(stock_name, stock, "  ")
    add_control(witness_name, witness, "      ")
else:
    replace_in_case(
        witness_name,
        witness,
        '      const link = page.getByRole("link", { name: "Source document", exact: true });',
        '''      const link = page
        .getByTestId(`margin-comment-${stored.id}`)
        .getByRole("link", { name: "Source document", exact: true });''',
    )
