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


TARGETS = 'defaultTargets = ["Garden"]\n'
BODY = [replace("Garden/Num.lean", "def double (n : Nat) : Nat := n + n", "def double (n : Nat) : Nat := 2 * n")]
BROKEN = [replace("Garden/Num.lean", "def triple (n : Nat) : Nat := n + double n", "def triple (n : Nat) : Nat := n + double n + 1")]
other_directory = replace("lakefile.toml", TARGETS, TARGETS + 'buildDir = ".lake/out"\n')


def comment_everywhere(root):
    for file in [root / "Garden.lean", *(root / "Garden").rglob("*.lean")]:
        file.write_text(file.read_text() + "\n-- by the garden's authors\n")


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
    "simp-before": (
        "a simp rule that is tried before the ones in use, and shows in the proof",
        [
            replace(
                "Garden/Rules.lean",
                "end Garden\n",
                "@[simp ↓ high] theorem triple_zero_plus (n : Nat) : triple 0 + n = n := by\n"
                "  rw [triple_zero, Nat.zero_add]\n\nend Garden\n",
            )
        ],
    ),
    "namespace": (
        "a namespace that `open` finds too appears in a module that names no user",
        [replace("Garden/Shed.lean", "end Garden.Shed\n", "end Garden.Shed\n\ndef Garden.Lane.width : Nat := 2\n")],
    ),
    "scoped": (
        "an instance that counts only where its namespace is open",
        [replace("Garden/Weeds.lean", "end Garden.Weeds\n", 'scoped instance weed : Inhabited Plant := ⟨⟨"weed", height⟩⟩\n\nend Garden.Weeds\n')],
    ),
    "deprecated": (
        "an import says that it is deprecated",
        [replace("Garden/Shed.lean", "namespace Garden.Shed\n", 'deprecated_module "look among the tools" (since := "2026-12-27")\n\nnamespace Garden.Shed\n')],
    ),
    "copy-before": (
        "a module before leaves a copy of a function that the compiler can use again",
        [replace("Garden/EachBefore.lean", "-/\n", "-/\n\ndef Garden.earlier (beds : List Nat) : Nat := Garden.sumOf (fun n => 2 * n) beds\n")],
    ),
    "compiler-rule": (
        "compiled code calls another function, by a rule that names no user",
        [
            replace(
                "Garden/Fast.lean",
                "end Garden\n",
                "@[csimp] theorem double_fast : @double = @doubleFast := by\n  funext n; exact double_eq n\n\nend Garden\n",
            )
        ],
    ),
    "more-start-up": (
        "what an import does at the start is another thing, and nobody names it",
        [replace("Garden/StartMore.lean", "modify (· + 1)", "modify (· + 2)")],
    ),
    "precedence": (
        "a notation binds more strongly, so that its users are read in another way",
        [replace("Garden/Syntax.lean", "infixl:60", "infixl:65")],
    ),
    "hint": ("a hint for the unifier points to something else", [replace("Garden/Hint.lean", "b ≟ seedBag", "b ≟ bulbBag")]),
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
    "leave-modules": (
        "a file of the module system becomes a plain one",
        [
            write(
                "Garden/Box/Use.lean",
                "import Garden.Box.A\nimport Garden.Box.B\n\nnamespace Garden.Box\n\n"
                "theorem lid_nothing : lid 0 = 0 := lid_zero\n\nend Garden.Box\n",
            )
        ],
    ),
    "build-dir": ("the build goes into another directory", [other_directory]),
    "c-dir": (
        "the C files go into another directory",
        [replace("lakefile.toml", TARGETS, TARGETS + 'irDir = "ir2"\n')],
    ),
    "import-order": (
        "a module imports the same two in the other order",
        [replace("Garden/Soil/Mix.lean", "import Garden.Soil.Clay\nimport Garden.Soil.Sand\n", "import Garden.Soil.Sand\nimport Garden.Soil.Clay\n")],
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
    "clash": (
        "a module declares a name that another one has too, and a third imports both",
        [replace("Garden/Soil/Clay.lean", "import Garden.Soil.Kind\n", "import Garden.Soil.Kind\n\ndef Garden.grains : Nat := 0\n")],
    ),
    "theorem-dropped": (
        "a theorem goes that two other modules state as an axiom, so a fourth can't import them together any more",
        [replace("Garden/Same/Theorem.lean", "theorem Garden.same : Garden.fair 0 := (rfl : 0 = 0)\n", "")],
    ),
    "theorem-leaves": ("the same, since nobody imports the theorem's module", [replace("Garden/Same/First.lean", "import Garden.Same.Theorem\n", "")]),
    "theorem-last": (
        "the same, since the theorem comes after the axioms",
        [
            replace("Garden/Same/First.lean", "import Garden.Same.Theorem\n", ""),
            replace("Garden/Same/Last.lean", "/-! Comes", "import Garden.Same.Theorem\n\n/-! Comes"),
        ],
    ),
    "private-name": (
        "a module gets a name that another declares too, which loads it only through a private import",
        [replace("Garden/Veil/Inner.lean", "inner : Nat := 0\n", "inner : Nat := 0\n\npublic def Garden.Veil.top : Nat := 0\n")],
    ),
    "broken": ("a theorem that no longer holds", BROKEN),
    "odd-name": (
        "a new module whose name is no plain word",
        [
            write("Garden/Far-away.lean", "import Garden.Num\n\ntheorem Garden.far : double 1 = 2 := rfl\n"),
            replace("Garden.lean", "import Garden.Fast\n", "import Garden.Fast\nimport Garden.«Far-away»\n"),
        ],
    ),
    "typo": ("an import that is not there", [replace("Garden/Fast.lean", "import Garden.Num\n", "import Garden.Nun\n")]),
    "gone": ("a module that others import is gone", [remove("Garden/Hint.lean")]),
    "other-library": (
        "a second library, which `lake build` is not asked for, and which does not compile",
        [replace("lakefile.toml", 'name = "Garden"\n', 'name = "Garden"\n\n[[lean_lib]]\nname = "Shelf"\n'), write("Shelf.lean", "theorem wrong : 1 = 2 := rfl\n")],
    ),
    "same-name": (
        "a library of the project takes the name of one of the toolchain, and has none of its modules",
        [replace("lakefile.toml", 'name = "Garden"\n', 'name = "Garden"\n\n[[lean_lib]]\nname = "Lean"\n')],
    ),
    "bad-header": ("an import that nobody can read", [replace("Garden/Fast.lean", "import Garden.Num\n", "import Garden.Num\nimport 5\n")]),
    "no-root": (
        "the library names one more module, which has no file, and a definition changes",
        [replace("lakefile.toml", 'name = "Garden"\n', 'name = "Garden"\nroots = ["Garden", "GardenShed"]\n'), *BODY],
    ),
    "program": (
        "`lake build` is asked for a program only, and a theorem that the program never names no longer holds",
        [
            replace("lakefile.toml", TARGETS, 'defaultTargets = ["gardener"]\n'),
            replace("lakefile.toml", 'name = "Garden"\n', 'name = "Garden"\n\n[[lean_exe]]\nname = "gardener"\nroot = "Gardener"\n'),
            write("Gardener.lean", "import Garden\n\ndef main : IO Unit := IO.println (Garden.double 21)\n"),
            *BROKEN,
        ],
    ),
}


# What is built first, and what is changed after that in the sources as they were before it. So the engine has older results
# to put back in their places.
THERE_AND_BACK = {
    "back": ("another body of a definition, built, and then the old one again", EDITS["body"][1], []),
    "back-and-on": ("the same, and with the old body another proof", EDITS["body"][1], EDITS["proof"][1]),
    "back-dir": (
        "another directory with another body and a comment in every file, built, and then the old directory again",
        [other_directory, *EDITS["body"][1], comment_everywhere],
        [*EDITS["body"][1], comment_everywhere],
    ),
    "back-c-dir": (
        "the C files into a directory inside the one of the .olean files, with another body, built, and then the old directory",
        [replace("lakefile.toml", TARGETS, TARGETS + 'irDir = "lib/lean/c"\n'), *EDITS["body"][1]],
        EDITS["body"][1],
    ),
    "back-to-plain": (
        "a plain file becomes one of the module system, built, and then the plain one again",
        [replace("Garden/Each.lean", "namespace Garden\n", "module\n\npublic section\n\nnamespace Garden\n")],
        [],
    ),
}


def apply(steps, root):
    for step in steps:
        step(pathlib.Path(root))
