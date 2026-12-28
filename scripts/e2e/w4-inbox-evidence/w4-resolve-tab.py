import re
import subprocess

path = "packages/dispatch/e2e/issue-header-layout.stub.e2e.ts"
conflicted = "ac2572bcf7db15900044b86fe57a55412d07f2cf"
source = subprocess.check_output(["git", "show", f"{conflicted}:{path}"], text=True)
markers = (
    r"^<<<<<<< a06910689d592621cedff9a212d1baf89ce7a0b2\n"
    r"(?P<inbox>[\s\S]*?)^=======\n(?P<nav>[\s\S]*?)"
    r"^>>>>>>> dbeeb63f34b5c451665ddc2647db1894c13c7c98\n"
)


def resolve(match):
    lookup = 'page.getByRole("tablist", { name: "Issue detail" })'
    inbox = match["inbox"].replace(lookup, "tabs", 1)
    nav = match["nav"].splitlines(keepends=True)
    if lookup not in nav[0] or '[' not in inbox or len(nav) != 4:
        raise SystemExit("The captured merge has a different conflict")
    return nav[0] + inbox + "".join(nav[1:])


resolved, count = re.subn(markers, resolve, source, flags=re.MULTILINE)
if count != 1 or re.search(r"^(<<<<<<<|=======|>>>>>>>)", resolved, re.MULTILINE):
    raise SystemExit("Expected exactly one resolved conflict")
print(resolved, end="")
