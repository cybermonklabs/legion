"""Edits of the garden project, one of each kind that reaches an importer in its own way."""

import pathlib


def replace(path, old, new):
    def do(root):
        file = root / path
        text = file.read_text()
        if text.count(old) != 1:
            raise ValueError(f"{path} holds {old!r} {text.count(old)} times")
        file.write_text(text.replace(old, new))

    return do


def write(path, text):
    def do(root):
        (root / path).parent.mkdir(parents=True, exist_ok=True)
        (root / path).write_text(text)

    return do


def remove(path):
    return lambda root: (root / path).unlink()


# name: what changes, and what it does
EDITS = {
    "proof": (
        "another proof of a theorem that others use",
        [replace("Garden/Num.lean", "unfold double; omega\n\ntheorem triple_eq", "simp only [double]; omega\n\ntheorem triple_eq")],
    ),
    "comment": (
        "a comment at the end of the file on which all rests",
        [replace("Garden/Basic.lean", "end Garden\n", "end Garden\n-- nothing follows\n")],
    ),
    "body": (
        "another body of a definition that others unfold",
        [replace("Garden/Num.lean", "def double (n : Nat) : Nat := n + n", "def double (n : Nat) : Nat := 2 * n")],
    ),
    "simp": (
        "one more simp rule",
        [replace("Garden/Rules.lean", "end Garden\n", "@[simp] theorem zero_double : 0 + double 0 = 0 := rfl\n\nend Garden\n")],
    ),
    "instance": (
        "an instance that comes before the one in use, in a file that names no user",
        [
            replace(
                "Garden/Shed.lean",
                "end Garden.Shed\n",
                'instance (priority := high) : Inhabited Garden.Plant := ⟨⟨"moss", 0⟩⟩\n\nend Garden.Shed\n',
            )
        ],
    ),
    "nearer-name": (
        "a name nearer than the one that was found",
        [replace("Garden/Shed.lean", "end Garden.Shed\n", "def rake (n : Nat) : Nat := n + 100\n\nend Garden.Shed\n")],
    ),
    "macro": (
        "another expansion of a macro",
        [replace("Garden/Syntax.lean", "`(Garden.double $n)", "`(Garden.double (Garden.double $n) - Garden.double $n)")],
    ),
    "docstring": (
        "a docstring that compile-time code reads",
        [replace("Garden/Doc.lean", "Sow in March.", "Sow in April.")],
    ),
    "empty-import": (
        "a new, empty module, imported before all others",
        [
            write("Garden/Empty.lean", "/-! Nothing. -/\n"),
            replace("Garden/Basic.lean", "/-! Plants,", "import Garden.Empty\n\n/-! Plants,"),
        ],
    ),
    "read-file": ("a file that a module reads while it compiles", [write("notes.txt", "water the beans and the peas\n")]),
    "start-up": (
        "what a module does at start-up",
        [replace("Garden/Start.lean", "IO.mkRef 7", "IO.mkRef 8")],
    ),
    "hidden": (
        "the body of a definition that the module system hides",
        [replace("Garden/Box/A.lean", "def screws : Nat := 4", "def screws : Nat := 2 + 2")],
    ),
    "import-flag": (
        "a module passes an import on no longer, which another one imports by itself too",
        [replace("Garden/Box/B.lean", "public import Garden.Box.A", "import Garden.Box.A")],
    ),
    "third-declarer": (
        "a third module that makes the same lemma as two others do",
        [
            write(
                "Garden/UnfoldThird.lean",
                "import Garden.Num\n\nnamespace Garden\n\n"
                "theorem unfold_third (n : Nat) (h : n = 2) : double n = 4 := by simp [double, h]\n\nend Garden\n",
            ),
            replace("Garden/UnfoldToo.lean", "import Garden.Num\n", "import Garden.Num\nimport Garden.UnfoldThird\n"),
        ],
    ),
    "broken": (
        "a theorem that no longer holds",
        [replace("Garden/Num.lean", "def triple (n : Nat) : Nat := n + double n", "def triple (n : Nat) : Nat := n + double n + 1")],
    ),
}


# what is built first and then taken back, so that the engine puts older results in their places again
THERE_AND_BACK = {
    "back": ("another body of a definition, built, and then the old one again", "body"),
    "back-and-on": ("the same, and with the old body another proof", "body"),
}


def apply(name, root):
    for step in EDITS[name][1]:
        step(pathlib.Path(root))
