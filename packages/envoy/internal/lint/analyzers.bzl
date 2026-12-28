"""The module's code-rule analyzers for //bazel/go:nogo, beside go vet's own.

Each name is the Analyzer exported by the package of that name under internal/lint.
"""

CODE_RULES = [
    "appendonly",
    "callerreads",
    "decisionblock",
    "dispatchboundary",
    "expectsreply",
    "fixtureimports",
    "headcuts",
    "itemwriters",
    "keyedwrite",
    "lockwaits",
    "ownerlocks",
    "revieworder",
    "searchlabel",
    "sessiontopics",
    "storereads",
]
