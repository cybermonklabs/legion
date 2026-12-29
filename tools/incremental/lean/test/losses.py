"""Edits after which a module no longer gives its importers something that it gave: a name, an instance, an attribute, an
entry of a table, or the way in which an import sees it.

Each case is a small project of its own. Its modules stand in one text, each after a line `== Name`, and are put below a
directory of the case's name in `Losses`, so that all cases can also stand together in one project. In the text a module
names another one of its case without that directory.

`why` says which modules have to compile, though their own source is as it was, and why. It is written from what the
language says and not from what any build tool does: a module has to compile if a build from nothing gives it other files,
other messages or an error now. Every other module whose source is as it was should be kept, above all `Beside`, which
imports the same as the user and doesn't use what is lost. `fails` names the modules that a build from nothing can't build.
"""

import dataclasses
import pathlib
import re

IMPORT = re.compile(r"^((?:public )?(?:meta )?import (?:all )?)([\w.]+)$", re.M)


@dataclasses.dataclass
class Case:
    name: str
    kind: str
    what: str
    modules: dict
    steps: list
    why: dict
    fails: set
    # what is changed and built first, after which `steps` are made in the sources as they were before it
    first: list
    first_fails: set
    lakefile: str
    # a program without which Lake can't build the project
    needs: str

    @property
    def library(self):
        return "Losses." + "".join(part.capitalize() for part in self.name.split("-"))

    def file(self, root, module):
        return root / self.library.replace(".", "/") / f"{module}.lean"


CASES = {}


def modules(text):
    parts = re.split(r"^== (\w+)\n", text.strip("\n") + "\n", flags=re.M)
    return dict(zip(parts[1::2], parts[2::2]))


def case(name, kind, what, text, steps, why=None, fails="", first=(), first_fails="", lakefile="", needs=""):
    if name in CASES:
        raise ValueError(f"two cases are named {name}")
    CASES[name] = Case(name, kind, what, modules(text), list(steps), why or {}, set(fails.split()), list(first), set(first_fails.split()), lakefile, needs)


def placed(case, text):
    """The text of a module as it stands in the project, with the names of the case's modules below its directory."""
    known = case.modules.keys() | {step[0] for step in [*case.steps, *case.first]}
    return IMPORT.sub(lambda m: m[1] + (f"{case.library}.{m[2]}" if m[2] in known else m[2]), text)


def write_project(cases, root):
    """Writes one project with these cases, as they are before their edits. Each has a library of its own."""
    root = pathlib.Path(root)
    names = ", ".join(f'"{case.library}"' for case in cases)
    text = f'name = "losses"\ndefaultTargets = [{names}]\n'
    text += "".join(case.lakefile for case in cases)
    for case in cases:
        roots = ", ".join(f'"{case.library}.{module}"' for module in case.modules)
        text += f'\n[[lean_lib]]\nname = "{case.library}"\nroots = [{roots}]\n'
        for module, source in case.modules.items():
            path = case.file(root, module)
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(placed(case, source))
    (root / "lakefile.toml").write_text(text)


def step(case, module, old, new):
    """One change: `old` becomes `new` in a module; without `old` the module gets the text `new`, and without `new` it goes.
    The library's roots follow. The module `lakefile` is the project's own file."""

    def do(root):
        lakefile = root / "lakefile.toml"
        file = lakefile if module == "lakefile" else case.file(root, module)
        name = f'"{case.library}.{module}"'
        if old is None:
            file.write_text(placed(case, new))
            if name not in lakefile.read_text():
                lakefile.write_text(lakefile.read_text().replace(f'roots = ["{case.library}.', f'roots = [{name}, "{case.library}.', 1))
        elif new is None:
            file.unlink()
            lakefile.write_text(re.sub(rf"{re.escape(name)}(, )?", "", lakefile.read_text()))
        else:
            text = file.read_text()
            before, after = placed(case, old), placed(case, new)
            if text.count(before) != 1:
                raise ValueError(f"{case.name}: {module} holds {before!r} {text.count(before)} times")
            file.write_text(text.replace(before, after))

    return do


def steps(case):
    return [step(case, *one) for one in case.steps]


def first_steps(case):
    return [step(case, *one) for one in case.first]


# why a module compiles that names a declaration and doesn't touch what is lost of it
DIGEST = "its `.olean` has a digest of `{}` with all its marks and the names of its arguments"

# the words that say how a declaration or an import gives something
WORD = re.compile(r"@\[[^\]]*\] ?|\battribute \[[^\]]*\] |\b(?:public|private|protected|meta|all|scoped|noncomputable|opaque|axiom|instance|low) ")


def drops(modules):
    """What modules can lose beside what the cases say: each command, each import, and each word of `WORD`, one at a time.
    Nobody says what has to compile then. Gives what is lost, the module, and its text without that."""
    imported = {found[2] for source in modules.values() for found in IMPORT.finditer(source)}
    for module, source in modules.items():
        if module not in imported:
            continue
        # a command begins at the start of a line, and the lines that belong to one before it begin with a space or a bar
        commands = [found.span() for found in re.finditer(r"^[^\s|].*\n(?:(?=[\s|]).*\n)*", source, re.M)]
        spans = [(start, end) for start, end in commands if not source[start:end].startswith(("namespace ", "end ", "open "))]
        spans += [found.span() for found in WORD.finditer(source)]
        for start, end in sorted(set(spans)):
            left = source[:start] + source[end:]
            if left.strip():
                yield f"{module} loses {source[start:end].strip()!r}", module, left


def passed(modules):
    """The same modules, where each that imports several others gets them through a new one, `...Passed`, and the texts that a new
    one can have instead: two neighbours change places, or all of them. So what a module sees moves, and its source stays.
    A file with `module` keeps its imports, since each of them has a form of its own."""
    all_, moves = dict(modules), []
    for module, text in modules.items():
        block = re.search(r"^(?:import .*\n){2,}", text, re.M)
        if not block or text.startswith("module\n"):
            continue
        new, lines = f"{module}Passed", block[0].splitlines(keepends=True)
        all_[module] = text.replace(block[0], f"import {new}\n")
        all_[new] = block[0]
        orders = [[*lines[:k], lines[k + 1], lines[k], *lines[k + 2 :]] for k in range(len(lines) - 1)]
        for order in orders + ([lines[::-1]] if len(lines) > 2 else []):
            moves.append((f"{module} gets its imports as {', '.join(line.split()[-1] for line in order)}", new, "".join(order)))
    return all_, moves


# ---- a definition or a theorem

GIVE = """
== Give
def give : Nat := 1
def other : Nat := 2
== Used
import Give
def used : Nat := give
== Beside
import Give
def beside : Nat := other
"""
GONE = ("Give", "def give : Nat := 1\n", "")

case("deleted", "deleted", "a definition is gone", GIVE + """
== Above
import Used
def above : Nat := used
""", [GONE], {"Used": "names `give`", "Above": "imports a module that fails"}, "Used")

case("deleted-farther", "deleted", "a definition is gone, and its name now finds another one farther away", """
== Far
def Shed.give : Nat := 1
== Give
import Far
def Shed.Door.give : Nat := 2
def Shed.Door.other : Nat := 3
== Used
import Give
namespace Shed.Door
def used : Nat := give
#eval used
end Shed.Door
== Beside
import Give
namespace Shed.Door
def beside : Nat := other
end Shed.Door
""", [("Give", "def Shed.Door.give : Nat := 2\n", "")], {"Used": "`give` is `Shed.give` now"})

case("deleted-suffix", "deleted", "a definition is gone whose name can also be read as a field of a shorter name", """
== Give
structure Seed where
  size : Nat
def seed : Seed := ⟨1⟩
def seed.size : Nat := 2
def other : Nat := 3
== Used
import Give
def used : Nat := seed.size
#eval used
== Rooted
import Give
def rooted : Nat := _root_.seed.size
#eval rooted
== Beside
import Give
def beside : Seed := ⟨other⟩
""", [("Give", "def seed.size : Nat := 2\n", "")],
     {"Used": "`seed.size` is the field `size` of `seed` now", "Rooted": "the same with `_root_`"})

case("deleted-root", "deleted", "a definition is gone that is named with `_root_`, and a nearer one has the same last name", """
== Give
def give : Nat := 1
def Shed.give : Nat := 2
== Used
import Give
namespace Shed
def used : Nat := _root_.give
end Shed
== Beside
import Give
namespace Shed
def beside : Nat := give
end Shed
""", [GONE], {"Used": "names `_root_.give`"}, "Used")

case("deleted-dot", "deleted", "a function is gone that is found by dot notation", """
== Give
def Nat.twice (n : Nat) : Nat := n + n
def Nat.thrice (n : Nat) : Nat := n + n + n
== Used
import Give
def used (n : Nat) : Nat := n.twice
== Beside
import Give
def beside (n : Nat) : Nat := n.thrice
""", [("Give", "def Nat.twice (n : Nat) : Nat := n + n\n", "")], {"Used": "writes `n.twice`"}, "Used")

case("deleted-dot-parent", "deleted", "a function is gone that is found by dot notation, and the parent structure has one of that name", """
== Give
structure Base where
  height : Nat
structure Plant extends Base
def Base.grow (b : Base) : Nat := b.height + 1
def Plant.grow (p : Plant) : Nat := p.height + 2
def Plant.cut (p : Plant) : Nat := p.height - 1
== Used
import Give
def used (p : Plant) : Nat := p.grow
#eval used ⟨⟨3⟩⟩
== Beside
import Give
def beside (p : Plant) : Nat := p.cut
""", [("Give", "def Plant.grow (p : Plant) : Nat := p.height + 2\n", "")], {"Used": "`p.grow` is `Base.grow` now"})

case("deleted-expected-type", "deleted", "a value is gone that is found by a leading dot", """
== Give
structure Plant where
  height : Nat
def Plant.small : Plant := ⟨1⟩
def Plant.tall : Plant := ⟨9⟩
== Used
import Give
def used : Plant := .small
== Beside
import Give
def beside : Plant := .tall
""", [("Give", "def Plant.small : Plant := ⟨1⟩\n", "")], {"Used": "writes `.small`"}, "Used")

case("deleted-auto-bound", "deleted", "a definition is gone, and its name is taken for a variable then", """
== Give
def n : Nat := 2
def other : Nat := 3
== Used
import Give
def used (h : n = 2) : 2 = n := h.symm
#check @used
== Beside
import Give
def beside (h : other = 3) : 3 = other := h.symm
""", [("Give", "def n : Nat := 2\n", "")], {"Used": "`n` is bound by itself now"})

case("deleted-fallback", "deleted", "a theorem is gone, and the tactic goes on with another one", """
== Give
def f (n : Nat) : Nat := n + n
theorem near : f 0 = 0 := by unfold f; omega
theorem far : f 0 = 0 := by unfold f; omega
== Used
import Give
theorem used : f 0 = 0 := by first | exact near | exact far
== Beside
import Give
theorem beside : f 0 = 0 := far
""", [("Give", "theorem near : f 0 = 0 := by unfold f; omega\n", "")], {"Used": "tries `near` first"})

case("deleted-theorem", "deleted", "a theorem is gone that proofs name", """
== Give
def f (n : Nat) : Nat := n + n
theorem give (n : Nat) : f n = 2 * n := by unfold f; omega
theorem other : f 0 = 0 := rfl
== Used
import Give
theorem used : f 3 = 6 := give 3
== Rewritten
import Give
theorem rewritten (n : Nat) : f n + 0 = 2 * n := by rw [give]; rfl
== Beside
import Give
theorem beside : f 0 = 0 := other
""", [("Give", "theorem give (n : Nat) : f n = 2 * n := by unfold f; omega\n", "")],
     {"Used": "names `give`", "Rewritten": "rewrites with `give`"}, "Used Rewritten")

case("deleted-constructor", "deleted", "a constructor is gone", """
== Give
inductive Soil where
  | clay
  | sand
  | peat
def other : Nat := 2
== Used
import Give
def used : Soil := .peat
== Counted
import Give
theorem counted (s : Soil) : s = s := by cases s <;> rfl
== Held
import Give
def held (s : Soil) : Soil := s
== Beside
import Give
def beside : Nat := other
""", [("Give", "  | peat\n", "")], {"Used": "names `Soil.peat`", "Counted": "goes through all constructors", "Held": DIGEST.format("Soil")}, "Used")

case("deleted-from-hand", "deleted", "a definition is gone that compile-time code looks for by its name", """
== Give
def give : Nat := 1
def other : Nat := 2
== Used
import Lean.Elab.Command
import Give
open Lean Elab Command
run_cmd logInfo m!"there: {(← getEnv).contains `give}"
== Counted
import Lean.Elab.Command
import Give
open Lean Elab Command
run_cmd logInfo m!"of Give: {(← getEnv).constants.fold (fun (n : Nat) c _ => if c == `give || c == `other then n + 1 else n) 0}"
== Beside
import Lean.Elab.Command
import Give
open Lean Elab Command
run_cmd logInfo m!"there: {(← getEnv).contains `other}"
""", [GONE], {"Used": "asks whether `give` is there", "Counted": "goes through all declarations"})

case("deleted-searched", "deleted", "a theorem is gone that `exact?` finds", """
== Give
opaque f : Nat → Nat
axiom near : f 3 = 7
axiom far : f 3 = 7
== Used
import Give
theorem used : f 3 = 7 := by exact?
== Beside
import Give
theorem beside : f 3 = 7 := far
""", [("Give", "axiom near : f 3 = 7\n", "")], {"Used": "`exact?` finds `far` now"})

case("renamed", "renamed", "a definition has another name", GIVE,
     [("Give", "def give :", "def fresh :")], {"Used": "names `give`"}, "Used")

case("renamed-deprecated", "renamed", "a definition has another name, and the old one stays as a deprecated one", GIVE,
     [("Give", "def give : Nat := 1\n", 'def fresh : Nat := 1\n@[deprecated fresh (since := "2026-12-29")] abbrev give : Nat := fresh\n')],
     {"Used": "warns, and `give` has another body"})

case("renamed-argument", "renamed", "an argument has another name, and the type is the same but for that", """
== Give
def give (size : Nat) : Nat := size + 1
def other : Nat := 2
== Used
import Give
def used : Nat := give (size := 3)
== Shown
import Give
#check give
== Placed
import Give
def placed : Nat := give 3
== Beside
import Give
def beside : Nat := other
""", [("Give", "def give (size : Nat) : Nat := size + 1", "def give (n : Nat) : Nat := n + 1")],
     {"Used": "names the argument `size`", "Shown": "prints the argument's name", "Placed": DIGEST.format("give")}, "Used")

case("renamed-field", "renamed", "a field of a structure has another name", """
== Give
structure Plant where
  height : Nat
  width : Nat
def other : Nat := 2
== Used
import Give
def used (p : Plant) : Nat := p.height
== Beside
import Give
def beside : Nat := other
""", [("Give", "  height : Nat\n", "  tall : Nat\n")], {"Used": "names the field `height`"}, "Used")

case("universe", "renamed", "a name has no universe parameter any more", """
== Give
def give.{u} (α : Type u) : Type u := α
def other : Nat := 2
== Used
import Give
def used : Type := give.{0} Nat
== Beside
import Give
def beside : Nat := other
""", [("Give", "def give.{u} (α : Type u) : Type u := α", "def give (α : Type) : Type := α")],
     {"Used": "gives a universe"}, "Used")

case("private", "private", "a definition is made private", GIVE,
     [("Give", "def give :", "private def give :")], {"Used": "names `give`"}, "Used")

case("private-farther", "private", "a definition is made private, and its name now finds another one farther away", """
== Far
def Shed.give : Nat := 1
== Give
import Far
def Shed.Door.give : Nat := 2
def Shed.Door.other : Nat := 3
== Used
import Give
namespace Shed.Door
def used : Nat := give
end Shed.Door
== Beside
import Give
namespace Shed.Door
def beside : Nat := other
end Shed.Door
""", [("Give", "def Shed.Door.give", "private def Shed.Door.give")], {"Used": "`give` is `Shed.give` now"})

case("protected-lost", "private", "a definition is protected no longer, so its short name hides one farther away", """
== Give
def rake : Nat := 1
protected def Shed.rake : Nat := 2
def other : Nat := 3
== Used
import Give
namespace Shed
def used : Nat := rake
#eval used
end Shed
== Beside
import Give
namespace Shed
def beside : Nat := other
end Shed
""", [("Give", "protected def", "def")], {"Used": "`rake` is `Shed.rake` now"})

case("private-of-another", "private", "a definition of the module's own is gone that `import all` shows", """
== Give
module
def hidden : Nat := 4
public def other : Nat := 2
== Used
module
import all Give
def used : Nat := hidden
== Beside
module
import all Give
def beside : Nat := other
== Outside
module
import Give
def outside : Nat := other
""", [("Give", "def hidden : Nat := 4\n", "")], {"Used": "names `hidden`"}, "Used")

# ---- moved

MOVED = """
== Other
def far : Nat := 7
== Give
def give : Nat := 1
def other : Nat := 2
== Used
import Give
import Other
def used : Nat := give
== Beside
import Give
import Other
def beside : Nat := other + far
"""

case("moved-beside", "moved", "a definition moves to another module that the user imports too", MOVED,
     [GONE, ("Other", "def far : Nat := 7\n", "def far : Nat := 7\ndef give : Nat := 1\n")],
     {"Used": "its `.ilean` names the module of `give`"})

case("moved-away", "moved", "a definition moves to a module that the user doesn't import", """
== Other
def far : Nat := 7
== Give
def give : Nat := 1
def other : Nat := 2
== Used
import Give
def used : Nat := give
== Beside
import Give
import Other
def beside : Nat := other + far
""", [GONE, ("Other", "def far : Nat := 7\n", "def far : Nat := 7\ndef give : Nat := 1\n")], {"Used": "names `give`"}, "Used")

case("moved-below", "moved", "a definition moves to a new module that the old one imports", GIVE,
     [("Give", "def give : Nat := 1\n", "import Below\n"), ("Below", None, "def give : Nat := 1\n")],
     {"Used": "its `.ilean` names the module of `give`"})

case("moved-theorem", "moved", "a theorem moves to another module that the user imports too", """
== Num
def f (n : Nat) : Nat := n + n
== Other
import Num
theorem far : f 1 = 2 := rfl
== Give
import Num
theorem give : f 0 = 0 := rfl
theorem other : f 2 = 4 := rfl
== Used
import Give
import Other
theorem used : f 0 = 0 := give
== Beside
import Give
import Other
theorem beside : f 2 = 4 := other
""", [("Give", "theorem give : f 0 = 0 := rfl\n", ""), ("Other", "rfl\n", "rfl\ntheorem give : f 0 = 0 := rfl\n")],
     {"Used": "its `.ilean` names the module of `give`"})

case("moved-instance", "moved", "an instance moves to another module that the user imports too, and one of the same class is there", """
== Tall
class Tall (α : Type) where
  tall : Nat
== Other
import Tall
instance far : Tall Nat := ⟨1⟩
== Give
import Tall
instance give : Tall Nat := ⟨2⟩
def other : Nat := 2
== Used
import Give
import Other
def used : Nat := Tall.tall Nat
#eval used
== After
import Other
import Give
def after : Nat := Tall.tall Nat
#eval after
== Beside
import Give
import Other
def beside : Nat := other
""", [("Give", "instance give : Tall Nat := ⟨2⟩\n", ""), ("Other", "⟨1⟩\n", "⟨1⟩\ninstance give : Tall Nat := ⟨2⟩\n")],
     {"Used": "`give` comes last now"})

case("moved-notation", "moved", "a notation moves to another module that the user imports too", """
== Other
def far : Nat := 7
== Give
notation "leaf" => 1
def other : Nat := 2
== Used
import Give
import Other
def used : Nat := leaf
== Beside
import Give
import Other
def beside : Nat := other + far
""", [("Give", 'notation "leaf" => 1\n', ""), ("Other", "def far : Nat := 7\n", 'def far : Nat := 7\nnotation "leaf" => 1\n')],
     {"Used": "its `.olean` has the name of the notation, and that has the module in it"})

case("moved-simp", "moved", "a simp lemma moves to another module that the user imports too", """
== Num
def f (n : Nat) : Nat := n + n
== Other
import Num
@[simp] theorem far : f 0 = 0 := by unfold f; omega
== Give
import Num
@[simp] theorem give : f 0 = 0 := by unfold f; omega
theorem other : f 2 = 4 := rfl
== Used
import Give
import Other
theorem used : f 0 + 1 = 1 := by simp
== After
import Other
import Give
theorem after : f 0 + 1 = 1 := by simp
== Beside
import Give
import Other
theorem beside : f 2 = 4 := other
""", [("Give", "@[simp] theorem give : f 0 = 0 := by unfold f; omega\n", ""),
      ("Other", "unfold f; omega\n", "unfold f; omega\n@[simp] theorem give : f 0 = 0 := by unfold f; omega\n")],
     {"Used": "`give` comes last now"})

# ---- instances

case("instance", "instance", "an instance is gone", """
== Give
class Tall (α : Type) where
  tall : Nat
instance give : Tall Nat := ⟨2⟩
instance : Tall String := ⟨3⟩
== Used
import Give
def used : Nat := Tall.tall Nat
== Beside
import Give
def beside : Nat := 5
== Another
import Give
def another : Nat := Tall.tall String
""", [("Give", "instance give : Tall Nat := ⟨2⟩\n", "")], {"Used": "needs an instance of `Tall Nat`"}, "Used")

case("instance-other", "instance", "an instance is gone, and another one takes its place", """
== Far
class Tall (α : Type) where
  tall : Nat
instance far : Tall Nat := ⟨1⟩
== Give
import Far
instance give : Tall Nat := ⟨2⟩
def other : Nat := 2
== Used
import Give
def used : Nat := Tall.tall Nat
#eval used
== Beside
import Give
def beside : Nat := other
""", [("Give", "instance give : Tall Nat := ⟨2⟩\n", "")], {"Used": "Lean finds `far` now"})

case("instance-unmarked", "instance", "a definition is an instance no longer", """
== Far
class Tall (α : Type) where
  tall : Nat
instance far : Tall Nat := ⟨1⟩
@[reducible] def give : Tall Nat := ⟨2⟩
== Give
import Far
attribute [instance] give
def other : Nat := 2
== Used
import Give
def used : Nat := Tall.tall Nat
#eval used
== Beside
import Give
def beside : Nat := @Tall.tall Nat give + other
""", [("Give", "attribute [instance] give\n", "")], {"Used": "Lean finds `far` now"})

case("instance-derived", "instance", "a structure derives an instance no longer", """
== Give
structure Plant where
  height : Nat
  deriving BEq
def other : Nat := 2
== Used
import Give
def used (p q : Plant) : Bool := p == q
== Beside
import Give
def beside (p : Plant) : Nat := p.height + other
""", [("Give", "  deriving BEq\n", "")], {"Used": "needs `BEq Plant`"}, "Used")

case("instance-printed", "instance", "the instance is gone by which `#eval` printed a value, and Lean makes one itself", """
== Give
structure Plant where
  height : Nat
instance : Repr Plant := ⟨fun _ _ => "a plant"⟩
def bean : Plant := ⟨3⟩
== Used
import Give
#eval bean
== Beside
import Give
def beside : Nat := bean.height
""", [("Give", 'instance : Repr Plant := ⟨fun _ _ => "a plant"⟩\n', "")], {"Used": "prints `bean` in another way"})

case("instance-scoped", "instance", "an instance is gone that counts where its namespace is open", """
== Far
class Tall (α : Type) where
  tall : Nat
instance far : Tall Nat := ⟨1⟩
== Give
import Far
namespace Shed
scoped instance give : Tall Nat := ⟨2⟩
def other : Nat := 2
end Shed
== Used
import Give
open Shed
def used : Nat := Tall.tall Nat
#eval used
== Beside
import Give
def beside : Nat := Tall.tall Nat + Shed.other
""", [("Give", "scoped instance give : Tall Nat := ⟨2⟩\n", "")], {"Used": "Lean finds `far` now"})

case("instance-default", "instance", "an instance is a default one no longer, so a number has another type", """
== Give
structure Weight where
  grams : Nat
@[default_instance 2000] instance give (n : Nat) : OfNat Weight n := ⟨⟨n⟩⟩
def other : Weight := (2 : Weight)
== Used
import Give
def used := 3
#check used
== Beside
import Give
def beside : Weight := other
""", [("Give", "@[default_instance 2000] instance", "instance")], {"Used": "`3` is a `Nat` now"})

case("instance-priority", "instance", "an instance is tried first no longer", """
== Far
class Tall (α : Type) where
  tall : Nat
@[instance high] def far : Tall Nat := ⟨1⟩
== Give
import Far
instance give : Tall Nat := ⟨2⟩
def other : Nat := 2
== Used
import Give
def used : Nat := Tall.tall Nat
#eval used
== Beside
import Give
def beside : Nat := other
""", [("Far", "@[instance high]", "@[instance]")], {"Used": "Lean finds `give` now"})

case("class-lost", "instance", "a structure is a class no longer", """
== Give
class Tall (α : Type) where
  tall : Nat
def other : Nat := 2
== Used
import Give
def used (α : Type) [Tall α] : Nat := Tall.tall α
== Beside
import Give
def beside : Nat := other
""", [("Give", "class Tall", "structure Tall")], {"Used": "asks for an instance"}, "Used")

case("coercion", "instance", "a coercion is gone", """
== Give
structure Plant where
  height : Nat
instance : Coe Plant Nat := ⟨Plant.height⟩
== Used
import Give
def used (p : Plant) : Nat := p
== Beside
import Give
def beside (p : Plant) : Nat := p.height
""", [("Give", "instance : Coe Plant Nat := ⟨Plant.height⟩\n", "")], {"Used": "needs the coercion"}, "Used")

case("coercion-function", "instance", "the coercion to a function is gone", """
== Give
structure Rule where
  apply : Nat → Nat
instance : CoeFun Rule (fun _ => Nat → Nat) := ⟨Rule.apply⟩
== Used
import Give
def used (r : Rule) : Nat := r 3
== Beside
import Give
def beside (r : Rule) : Nat := r.apply 3
""", [("Give", "instance : CoeFun Rule (fun _ => Nat → Nat) := ⟨Rule.apply⟩\n", "")], {"Used": "needs the coercion"}, "Used")

# ---- notations, macros and other syntax

case("notation", "notation", "a notation is gone", """
== Give
infixl:65 " ⊞ " => Nat.add
infixl:65 " ⊟ " => Nat.sub
def other : Nat := 2
== Used
import Give
def used : Nat := 1 ⊞ 2
== Beside
import Give
def beside : Nat := other
== Another
import Give
def another : Nat := 5 ⊟ 2
""", [("Give", 'infixl:65 " ⊞ " => Nat.add\n', "")], {"Used": "writes `⊞`"}, "Used")

case("notation-word", "notation", "a notation is gone, and its word now names a definition", """
== Far
def pot : Nat := 8
== Give
import Far
notation "pot" => 7
def other : Nat := 2
== Used
import Give
def used : Nat := pot
#eval used
== Beside
import Give
def beside : Nat := other
""", [("Give", 'notation "pot" => 7\n', "")], {"Used": "`pot` is the definition now"})

case("notation-shown", "notation", "a notation is gone in which a message was shown", """
== Far
def plus (a b : Nat) : Nat := a + b
== Give
import Far
infixl:65 " ⊞ " => plus
def other : Nat := 2
== Used
import Give
#check plus 1 2
== Beside
import Give
def beside : Nat := plus 1 other
""", [("Give", 'infixl:65 " ⊞ " => plus\n', "")], {"Used": "prints `plus 1 2` in another way"})

case("notation-scoped", "notation", "a notation is gone that counts where its namespace is open", """
== Give
namespace Shed
scoped infixl:65 " ⊞ " => Nat.add
def other : Nat := 2
end Shed
== Used
import Give
open Shed
def used : Nat := 1 ⊞ 2
== Beside
import Give
def beside : Nat := Shed.other
""", [("Give", 'scoped infixl:65 " ⊞ " => Nat.add\n', "")], {"Used": "writes `⊞`"}, "Used")

case("macro", "notation", "a macro is gone", """
== Give
macro "water% " n:term : term => `($n + 1)
def other : Nat := 2
== Used
import Give
def used : Nat := water% 4
== Beside
import Give
def beside : Nat := other
""", [("Give", 'macro "water% " n:term : term => `($n + 1)\n', "")], {"Used": "writes `water%`"}, "Used")

case("macro-rule", "notation", "a rule of a macro is gone, and an older rule takes its place", """
== Far
syntax "water!" : term
macro_rules | `(water!) => `(1)
== Give
import Far
macro_rules | `(water!) => `(2)
def other : Nat := 2
== Used
import Give
def used : Nat := water!
#eval used
== Beside
import Give
def beside : Nat := other
""", [("Give", "macro_rules | `(water!) => `(2)\n", "")], {"Used": "`water!` is 1 now"})

case("tactic-rule", "notation", "a rule of a tactic is gone, and an older rule takes its place", """
== Far
def f (n : Nat) : Nat := n + n
theorem far : f 0 = 0 := by unfold f; omega
theorem near : f 0 = 0 := by unfold f; omega
syntax "finish" : tactic
macro_rules | `(tactic| finish) => `(tactic| exact far)
== Give
import Far
macro_rules | `(tactic| finish) => `(tactic| exact near)
def other : Nat := 2
== Used
import Give
theorem used : f 0 = 0 := by finish
== Beside
import Give
theorem beside : f 0 = 0 := near
""", [("Give", "macro_rules | `(tactic| finish) => `(tactic| exact near)\n", "")], {"Used": "`finish` takes `far` now"})

case("elaborator", "notation", "an elaborator is gone", """
== Give
import Lean.Elab.Command
open Lean Elab Command
elab "#greet" : command => logInfo "good day"
elab "#leave" : command => logInfo "good night"
== Used
import Give
#greet
== Beside
import Give
#leave
""", [("Give", 'elab "#greet" : command => logInfo "good day"\n', "")], {"Used": "writes `#greet`"}, "Used")

case("syntax-category", "notation", "a kind of syntax is gone, with all that was written in it", """
== Give
declare_syntax_cat bed
syntax "bean" : bed
syntax "sow " bed : term
macro_rules | `(sow bean) => `(1)
== Mid
import Give
def mid : Nat := 2
== Used
import Mid
def used : Nat := sow bean
== Beside
import Mid
def beside : Nat := mid
""", [("Mid", "import Give\n", "")], {"Used": "writes `sow bean`"}, "Used")

# ---- simp and the other tactics' sets

SIMP = """
== Num
def f (n : Nat) : Nat := n + n
== Give
import Num
@[simp] theorem give : f 0 = 0 := by unfold f; omega
theorem other : f 2 = 4 := rfl
== Used
import Give
theorem used : f 0 + 1 = 1 := by simp
== Beside
import Give
theorem beside : f 2 = 4 := other
== Another
import Give
theorem another (p : Prop) (h : p) : p ∧ True := by simp [h]
"""

case("simp-unmarked", "simp", "a theorem is a simp lemma no longer", SIMP + """
== Named
import Give
theorem named : f 0 = 0 := give
""", [("Give", "@[simp] theorem", "theorem")], {"Used": "`simp` needs the lemma"}, "Used")

case("simp-deleted", "simp", "a simp lemma is gone", SIMP,
     [("Give", "@[simp] theorem give : f 0 = 0 := by unfold f; omega\n", "")], {"Used": "`simp` needs the lemma"}, "Used")

SIMP_TWICE = """
== Num
def f (n : Nat) : Nat := n + n
== Far
import Num
@[simp low] theorem far : f 0 = 0 := by unfold f; omega
== Give
import Far
@[simp] theorem give : f 0 = 0 := by unfold f; omega
theorem other : f 2 = 4 := rfl
== Used
import Give
theorem used : f 0 + 1 = 1 := by simp
== Beside
import Give
theorem beside : f 2 = 4 := other
"""

case("simp-unmarked-other", "simp", "a theorem is a simp lemma no longer, and another one takes its place", SIMP_TWICE,
     [("Give", "@[simp] theorem", "theorem")], {"Used": "`simp` takes `far` now"})

case("simp-deleted-other", "simp", "a simp lemma is gone, and another one takes its place", SIMP_TWICE,
     [("Give", "@[simp] theorem give : f 0 = 0 := by unfold f; omega\n", "")], {"Used": "`simp` takes `far` now"})

case("simp-mark-elsewhere", "simp", "a module gives the mark of a simp lemma to a theorem of another module no longer", """
== Num
def f (n : Nat) : Nat := n + n
theorem give : f 0 = 0 := by unfold f; omega
== Give
import Num
attribute [simp] give
theorem other : f 2 = 4 := rfl
== Used
import Give
theorem used : f 0 + 1 = 1 := by simp
== Beside
import Give
theorem beside : f 0 = 0 := give
""", [("Give", "attribute [simp] give\n", "")], {"Used": "`simp` needs the lemma"}, "Used")

case("simp-taken-back", "simp", "a theorem is a simp lemma no longer, and an importer takes the mark away", """
== Give
def f (n : Nat) : Nat := n + n
@[simp] theorem give : f 0 = 0 := by unfold f; omega
theorem other : f 2 = 4 := rfl
== Used
import Give
attribute [-simp] give
== Beside
import Give
theorem beside : f 2 = 4 := other
""", [("Give", "@[simp] theorem", "theorem")], {"Used": "warns that it takes away a mark that is not there"})

case("simp-set", "simp", "a theorem is in a set of simp lemmas no longer that has a name of its own", """
== Attr
import Lean.Meta.Tactic.Simp.RegisterCommand
register_simp_attr garden_simps
== Give
import Attr
def f (n : Nat) : Nat := n + n
@[garden_simps] theorem give : f 0 = 0 := by unfold f; omega
theorem other : f 2 = 4 := rfl
== Used
import Give
theorem used : f 0 + 1 = 1 := by simp only [garden_simps]
== Beside
import Give
theorem beside : f 2 = 4 := other
""", [("Give", "@[garden_simps] theorem", "theorem")], {"Used": "`simp` needs the lemma"}, "Used")

case("simp-by-definition", "simp", "a theorem holds by definition no longer, and says the same", """
== Give
def f (n : Nat) : Nat := n + n
theorem give : f 0 = 0 := rfl
theorem other : f 2 = 4 := rfl
== Used
import Give
theorem used : f 0 = 0 := by dsimp only [give]
== Named
import Give
theorem named : f 0 = 0 := give
== Beside
import Give
theorem beside : f 2 = 4 := other
""", [("Give", "theorem give : f 0 = 0 := rfl", "theorem give : f 0 = 0 := by unfold f; omega")],
     {"Used": "`dsimp` needs a lemma that holds by definition", "Named": DIGEST.format("give")}, "Used")

SIMPROC = """
== Give
import Lean
open Lean Meta Simp
def f (n : Nat) : Nat := n - n
theorem f_eq (n : Nat) : f n = 0 := Nat.sub_self n
simproc_decl give (f _) := fun e => do
  let_expr f n ← e | return .continue
  return .done { expr := mkNatLit 0, proof? := some (mkApp (mkConst ``f_eq) n) }
attribute [simproc] give
def other : Nat := 2
== Used
import Give
theorem used : f 3 + 1 = 1 := by simp
== Beside
import Give
def beside : Nat := other
"""

case("simproc-unmarked", "simp", "a simplification procedure is not in the set any more", SIMPROC,
     [("Give", "attribute [simproc] give\n", "")], {"Used": "`simp` needs the procedure"}, "Used")

case("simproc-deleted", "simp", "a simplification procedure is gone", SIMPROC,
     [("Give", "simproc_decl give (f _) := fun e => do\n"
               "  let_expr f n ← e | return .continue\n"
               "  return .done { expr := mkNatLit 0, proof? := some (mkApp (mkConst ``f_eq) n) }\n"
               "attribute [simproc] give\n", "")], {"Used": "`simp` needs the procedure"}, "Used")

case("grind", "simp", "a theorem is known to `grind` no longer", """
== Give
@[irreducible] def f (n : Nat) : Nat := n
@[grind =] theorem give (n : Nat) : f n = n := by unfold f; rfl
theorem other : f 2 = 2 := give 2
== Used
import Give
theorem used : f 7 = 7 := by grind
== Beside
import Give
theorem beside : f 7 = 7 := give 7
""", [("Give", "@[grind =] theorem", "theorem")], {"Used": "`grind` needs the theorem"}, "Used")

# ---- other attributes

case("reducible", "attribute", "a definition is reducible no longer", """
== Give
@[reducible] def Size : Type := Nat
def other : Nat := 2
== Used
import Give
def used (n : Size) : Size := n + n
== Named
import Give
def named (n : Size) : Size := n
== Beside
import Give
def beside : Nat := other
""", [("Give", "@[reducible] def", "def")], {"Used": "needs to see through `Size` to add", "Named": DIGEST.format("Size")}, "Used")

case("irreducible", "attribute", "a definition is irreducible no longer, so an earlier tactic does it", """
== Give
@[irreducible] def f (n : Nat) : Nat := n + 1
theorem f_one : f 1 = 2 := by unfold f; omega
def other : Nat := 2
== Used
import Give
theorem used : f 1 = 2 := by first | rfl | exact f_one
== Named
import Give
theorem named : f 1 = 2 := f_one
== Beside
import Give
def beside : Nat := other
""", [("Give", "@[irreducible] def", "def")], {"Used": "`rfl` does it now", "Named": DIGEST.format("f_one") + ", and that has one of `f`"})

case("ext", "attribute", "a theorem is known to `ext` no longer", """
== Give
structure Plant where
  height : Nat
@[ext] theorem Plant.same {p q : Plant} (h : p.height = q.height) : p = q := by
  cases p; cases q; cases h; rfl
== Used
import Give
theorem used (p : Plant) : p = ⟨p.height⟩ := by ext; rfl
== Beside
import Give
theorem beside (p : Plant) : p = ⟨p.height⟩ := Plant.same rfl
""", [("Give", "@[ext] theorem", "theorem")], {"Used": "`ext` needs the theorem"}, "Used")

case("refl", "attribute", "a theorem is known to `rfl` no longer", """
== Give
opaque Like : Nat → Nat → Prop
@[refl] axiom Like.refl (n : Nat) : Like n n
== Used
import Give
theorem used : Like 2 2 := by rfl
== Beside
import Give
theorem beside : Like 2 2 := Like.refl 2
""", [("Give", "@[refl] axiom", "axiom")], {"Used": "`rfl` needs the theorem"}, "Used")

case("symm", "attribute", "a theorem is known to `symm` no longer", """
== Give
opaque Like : Nat → Nat → Prop
@[symm] axiom Like.symm (m n : Nat) : Like m n → Like n m
== Used
import Give
theorem used (h : Like 2 3) : Like 3 2 := by symm; exact h
== Beside
import Give
theorem beside (h : Like 2 3) : Like 3 2 := Like.symm _ _ h
""", [("Give", "@[symm] axiom", "axiom")], {"Used": "`symm` needs the theorem"}, "Used")

case("eliminator", "attribute", "`induction` takes a principle of the module's own no longer", """
== Give
inductive Row where
  | nil
  | cons (r : Row)
@[induction_eliminator] theorem Row.walk {motive : Row → Prop} (empty : motive .nil) (more : ∀ r, motive r → motive (.cons r)) (r : Row) :
    motive r := Row.rec empty more r
== Used
import Give
theorem used (r : Row) : r = r := by
  induction r with
  | empty => rfl
  | more r _ => rfl
== Beside
import Give
theorem beside (r : Row) : r = r := Row.walk (motive := fun r => r = r) rfl (fun _ _ => rfl) r
""", [("Give", "@[induction_eliminator] theorem", "theorem")], {"Used": "names the cases of `Row.walk`"}, "Used")

case("match-pattern", "attribute", "a definition can stand in a pattern no longer", """
== Give
inductive Row where
  | nil
  | cons (r : Row)
@[match_pattern] def Row.one : Row := .cons .nil
def other : Nat := 2
== Used
import Give
def used : Row → Nat
  | Row.one => 1
  | _ => 0
== Named
import Give
def named : Row := .one
== Beside
import Give
def beside : Nat := other
""", [("Give", "@[match_pattern] def", "def")], {"Used": "has `Row.one` in a pattern", "Named": DIGEST.format("Row.one")}, "Used")

case("default-field", "attribute", "a field has a default no longer", """
== Give
structure Plant where
  height : Nat := 3
  width : Nat
== Used
import Give
def used : Plant := { width := 1 }
== Beside
import Give
def beside : Plant := ⟨3, 1⟩
""", [("Give", "  height : Nat := 3\n", "  height : Nat\n")], {"Used": "leaves `height` out"}, "Used")

case("deprecated-lost", "attribute", "a name is deprecated no longer, so a warning goes", """
== Give
def other : Nat := 2
@[deprecated other (since := "2026-12-29")] def give : Nat := 1
== Used
import Give
def used : Nat := give
== Beside
import Give
def beside : Nat := other
""", [("Give", '@[deprecated other (since := "2026-12-29")] def', "def")], {"Used": "warns no longer"})

case("suggestion", "attribute", "a name is suggested for a wrong one no longer", """
== Give
@[suggest_for gave] def give : Nat := 1
def other : Nat := 2
== Used
import Give
#check_failure gave
== Beside
import Give
def beside : Nat := give + other
""", [("Give", "@[suggest_for gave] def", "def")], {"Used": "its message suggests `give` no longer"})

case("docstring-lost", "attribute", "a docstring is gone that another one takes over", """
== Give
/-- Sow in March. -/
def give : Nat := 1
def other : Nat := 2
== Used
import Give
@[inherit_doc give] def used : Nat := 1
== Beside
import Give
def beside : Nat := give + other
""", [("Give", "/-- Sow in March. -/\n", "")], {"Used": "takes over the docstring"})

case("coe-shown", "attribute", "a coercion is shown as an arrow no longer", """
== Give
structure Plant where
  height : Nat
@[coe] def Plant.toNat (p : Plant) : Nat := p.height
instance : Coe Plant Nat := ⟨Plant.toNat⟩
== Used
import Give
variable (p : Plant)
#check (p : Nat)
== Beside
import Give
def beside (p : Plant) : Nat := p
""", [("Give", "@[coe] def", "def")], {"Used": "prints the coercion in another way"})

case("dot-shown", "attribute", "a function is shown with dot notation again", """
== Give
structure Plant where
  height : Nat
@[pp_nodot] def Plant.grow (p : Plant) : Nat := p.height
== Used
import Give
variable (p : Plant)
#check p.grow
== Beside
import Give
def beside (p : Plant) : Nat := p.grow
""", [("Give", "@[pp_nodot] def", "def")], {"Used": "prints `p.grow` in another way"})

case("own-attribute", "attribute", "a definition has a mark no longer that compile-time code of the project looks for", """
== Attr
import Lean.Attributes
open Lean
initialize seedAttr : TagAttribute ← registerTagAttribute `seed "a seed"
== Give
import Attr
@[seed] def give : Nat := 1
@[seed] def other : Nat := 2
== Used
import Lean.Elab.Command
import Give
open Lean Elab Command
run_cmd logInfo m!"a seed: {seedAttr.hasTag (← getEnv) `give}"
== Beside
import Lean.Elab.Command
import Give
open Lean Elab Command
run_cmd logInfo m!"a seed: {seedAttr.hasTag (← getEnv) `other}"
""", [("Give", "@[seed] def give", "def give")], {"Used": "asks for the mark of `give`"})

case("own-table", "attribute", "a module's entry in a table of the project is gone", """
== Table
import Lean.Elab.Command
open Lean Elab Command
initialize rows : SimplePersistentEnvExtension Nat Nat ←
  registerSimplePersistentEnvExtension { addEntryFn := (· + ·), addImportedFn := fun es => es.foldl (fun n e => e.foldl (· + ·) n) 0 }
elab "#row " n:num : command => modifyEnv fun env => rows.addEntry env n.getNat
== Give
import Table
#row 3
#row 4
def other : Nat := 2
== Used
import Lean.Elab.Command
import Give
open Lean Elab Command
run_cmd logInfo m!"rows: {rows.getState (← getEnv)}"
== Beside
import Give
def beside : Nat := other
""", [("Give", "#row 3\n", "")], {"Used": "reads the table"})

case("own-tables", "attribute", "a module's entries are gone in tables of the project that are kept in other ways", """
== Table
import Lean.Elab.Command
open Lean Elab Command
initialize byName : MapDeclarationExtension Nat ← mkMapDeclarationExtension
initialize inSpace : SimpleScopedEnvExtension Nat (List Nat) ← registerSimpleScopedEnvExtension { initial := [], addEntry := fun s n => n :: s }
initialize raw : PersistentEnvExtension Nat Nat (List Nat) ← registerPersistentEnvExtension {
  mkInitial := pure []
  addImportedFn := fun _ => pure []
  addEntryFn := fun s n => n :: s
  exportEntriesFn := fun s => s.toArray }
initialize sownAttr : ParametricAttribute Nat ← registerParametricAttribute {
  name := `sown, descr := "in which month it is sown"
  getParam := fun _ stx => do
    let some n := (stx.find? (·.isNatLit?.isSome)).bind (·.isNatLit?) | throwError "say the month"
    return n }
syntax (name := sown) "sown " num : attr
elab "#name " i:ident n:num : command => modifyEnv fun env => byName.insert env i.getId n.getNat
elab "#space " n:num : command => liftCoreM <| inSpace.add n.getNat .scoped
elab "#raw " n:num : command => modifyEnv fun env => raw.addEntry env n.getNat
== Give
import Table
def give : Nat := 1
@[sown 3] def bean : Nat := 1
#name give 7
namespace Shed
#space 8
end Shed
#raw 9
def other : Nat := 2
== Named
import Lean.Elab.Command
import Give
open Lean Elab Command
run_cmd logInfo m!"{byName.find? (← getEnv) `give}"
== Space
import Lean.Elab.Command
import Give
open Lean Elab Command
open Shed
run_cmd logInfo m!"{inSpace.getState (← getEnv)}"
== Raw
import Lean.Elab.Command
import Give
open Lean Elab Command
run_cmd do
  let env ← getEnv
  let some idx := env.getModuleIdxFor? `give | throwError "it is gone"
  logInfo m!"{raw.getModuleEntries env idx}"
== Marked
import Lean.Elab.Command
import Give
open Lean Elab Command
run_cmd logInfo m!"{sownAttr.getParam? (← getEnv) `bean}"
== Beside
import Give
def beside : Nat := other
""", [("Give", "@[sown 3] def bean : Nat := 1\n#name give 7\nnamespace Shed\n#space 8\nend Shed\n#raw 9\n", "def bean : Nat := 1\nnamespace Shed\nend Shed\n")],
     {"Named": "asks for the entry of `give`", "Space": "asks for the entries where `Shed` is open", "Raw": "asks for the entries of the module", "Marked": "asks for the month of `bean`"})

case("own-table-passed", "attribute", "an entry is gone in a table of the project of which each module passes on the last entry that it sees", """
== Table
import Lean.Elab.Command
open Lean Elab Command
initialize rows : PersistentEnvExtension Nat Nat (List Nat) ← registerPersistentEnvExtension {
  mkInitial := pure []
  addImportedFn := fun es => pure (es.foldl (fun s e => e.toList ++ s) [])
  addEntryFn := fun s n => n :: s
  exportEntriesFn := fun s => (s.take 1).toArray }
elab "#row " n:num : command => modifyEnv fun env => rows.addEntry env n.getNat
== Give
import Table
#row 3
def other : Nat := 2
== Mid
import Give
def mid : Nat := other
== Used
import Lean.Elab.Command
import Mid
open Lean Elab Command
run_cmd logInfo m!"{rows.getState (← getEnv)}"
== Beside
import Mid
def beside : Nat := mid
""", [("Give", "#row 3\n", "")], {"Mid": "its `.olean` has the entry that it passes on", "Used": "prints the entries", "Beside": "as `Mid`"})

case("own-table-needed", "attribute", "an entry of a table of the project is gone without which an import fails", """
== Table
import Lean.Elab.Command
open Lean Elab Command
initialize rows : PersistentEnvExtension Nat Nat (List Nat) ← registerPersistentEnvExtension {
  mkInitial := pure []
  addImportedFn := fun es => do
    let all := es.foldl (fun s e => s ++ e.toList) []
    if all.contains 0 && !all.contains 3 then throw <| IO.userError "a 0 needs a 3"
    return []
  addEntryFn := fun s n => n :: s
  exportEntriesFn := fun s => s.toArray }
elab "#row " n:num : command => modifyEnv fun env => rows.addEntry env n.getNat
== Give
import Table
#row 3
def other : Nat := 2
== Need
import Give
#row 0
== Used
import Need
def used : Nat := 1
== Beside
import Give
def beside : Nat := other
""", [("Give", "#row 3\n", "")], {"Used": "its import fails"}, "Used")

case("import-by-hand", "deleted", "a definition is gone that compile-time code looks for in an environment that it loads itself", """
== Give
def give : Nat := 1
def other : Nat := 2
== Used
import Lean.Elab.Command
import Give
open Lean Elab Command
run_cmd do
  let env ← importModules #[{ module := `Losses.ImportByHand.Give }] {}
  logInfo m!"there: {env.contains `give}"
== Data
import Lean.Elab.Command
import Give
open Lean Elab Command
run_cmd do
  let env ← getEnv
  let some idx := env.getModuleIdxFor? `other | throwError "it is gone"
  logInfo m!"{env.header.moduleData[idx]!.constNames}"
== Beside
import Give
def beside : Nat := other
""", [GONE], {"Used": "loads `Give` once more", "Data": "prints all names of `Give`"})

# In this case and in `no-module-of-the-project` the old files that Lean finds are those of the program itself, which built the
# project before the edit. A noted difference: the engine's program takes away only files that it made. In a build directory
# that `lake build` filled, the old files of such a module stay, and the result is Lake's, not that of a build from nothing.
# `Used` reads what the compile of `Give` left, without importing it: it waits for `Give`'s `.olean` and loads it by hand.
# The wait is what gives the case one result from nothing whatever the order of the two compiles is, since the file is not
# there before that compile made it. After the edit the old file is still there, so a decision taken while `Give` compiles
# reads the old one, and a program that holds `Used` back until `Give` has ended reads the new one. `Give` sleeps, so that
# the two compiles really overlap. Two compiles at once are needed, or the wait runs to its end and the case fails.
case("import-by-hand-waiting", "deleted", "a definition is gone that compile-time code waits for and then loads itself", """
== Give
#eval (IO.sleep 2000 : BaseIO Unit)
def give : Nat := 1
== Used
import Lean.Elab.Command
open Lean Elab Command
run_cmd do
  let path : System.FilePath := ".lake/build/lib/lean/Losses/ImportByHandWaiting/Give.olean"
  let mut env : Option Environment := none
  for _ in [0:600] do
    if env.isSome then
      break
    if ← path.pathExists then
      env ← (try pure (some (← importModules #[{ module := `Losses.ImportByHandWaiting.Give }] {})) catch _ => pure none)
    if env.isNone then
      IO.sleep 100
  match env with
  | none => throwError "the file of `Give` never came"
  | some loaded => logInfo m!"there: {loaded.contains `give}"
""", [("Give", "def give : Nat := 1\n", "def given : Nat := 1\n")],
     {"Used": "loads `Give` by itself and says whether `give` is there"})


# `Used` lists the directory where the files of the modules are, and so reads what another compile wrote there without
# importing it. It waits for `Give`'s file first, and the edit gives `Give` an import of a new module, whose file is
# therefore written before `Give`'s: so the case has one result from nothing, whatever the order of the compiles is.
#
# It was written to show the second decision of a kept unit (`Drive::list_again`), and it does not: a program without that
# second decision keeps nothing wrongly here. The reason is that the directory changes while `Used` itself runs, so the
# engine marks its record as one that may miss something (`Engine::doubt`), and every program runs `Used` again for that.
# The case stands as what it is: a module that reads a directory of the build, with one result from nothing.
case("lists-the-build-directory", "made", "a module appears whose file lands in the directory that compile-time code of another one lists", """
== Give
#eval (IO.sleep 2000 : BaseIO Unit)
def give : Nat := 1
== Used
import Lean.Elab.Command
open Lean Elab Command
run_cmd do
  let dir : System.FilePath := ".lake/build/lib/lean/Losses/ListsTheBuildDirectory"
  let mut there := false
  for _ in [0:600] do
    if there then
      break
    there ← (dir / "Give.olean").pathExists
    if !there then
      IO.sleep 100
  unless there do
    throwError "the file of `Give` never came"
  let names ← dir.readDir
  logInfo m!"more: {names.any (fun one => one.fileName == "More.olean")}"
""", [("More", None, "def more : Nat := 2\n"),
      ("Give", "#eval (IO.sleep 2000 : BaseIO Unit)\ndef give : Nat := 1\n",
       "import More\n#eval (IO.sleep 2000 : BaseIO Unit)\ndef give : Nat := more\n")],
     {"Used": "lists the directory where the files of the modules are"})


# `Used` lists a directory that only the compile of `Give` writes to, and that no build tool knows. `Give` writes its
# entries, waits, and writes the mark `done` last; `Used` waits for that mark and only then lists. The edit gives `Give`
# one more entry.
#
# It was written to show the second decision of a kept unit (`Drive::list_again`), and as the runner drives it, it cannot:
# `Used` is never kept at all, because it has to wait for a path that is not there when it begins, or the build from
# nothing has no one result, and a path that was missing while a unit ran leaves the record as one that may miss
# something. The case `written-beside` of `surroundings.py` shows the second decision instead: there the mark is written
# once and never again, so that `Used` is kept where nothing changed, and the next edit then keeps it wrongly on the
# listing from before unless the engine decides it again. The plug-in names what compile-time code wrote
# (`compile::reads_of`, `Ran::touched`), which is what lets the engine order the two.
case("lists-a-directory-of-its-own", "made", "compile-time code writes one more entry into a directory that compile-time code of another module lists", """
== Give
import Lean.Elab.Command
open Lean Elab Command
run_cmd do
  IO.FS.createDirAll "shared"
  IO.FS.writeFile "shared/one" "one"
  IO.sleep 2000
  IO.FS.writeFile "shared/done" "done"
def give : Nat := 1
== Used
import Lean.Elab.Command
open Lean Elab Command
run_cmd do
  let dir : System.FilePath := "shared"
  let mut there := false
  for _ in [0:600] do
    if there then
      break
    there ← (dir / "done").pathExists
    if !there then
      IO.sleep 100
  unless there do
    throwError "the mark of `Give` never came"
  let names ← dir.readDir
  logInfo m!"two: {names.any (fun one => one.fileName == "two")}"
""", [("Give", '  IO.FS.writeFile "shared/one" "one"\n', '  IO.FS.writeFile "shared/one" "one"\n  IO.FS.writeFile "shared/two" "two"\n')],
     {"Used": "lists the directory that `Give` writes to"})


case("import-by-hand-gone", "deleted", "a module is gone that compile-time code of another one looks for by itself", """
== Give
def give : Nat := 1
== Mid
import Give
def mid : Nat := 2
== Used
import Lean.Elab.Command
import Mid
open Lean Elab Command
run_cmd do
  try
    discard <| importModules #[{ module := `Losses.ImportByHandGone.Give }] {}
    logInfo "it is there"
  catch _ => logInfo "it is gone"
def used : Nat := mid
== Beside
import Mid
def beside : Nat := mid
""", [("Mid", "import Give\n", ""), ("Give", "", None)], {"Used": "says whether `Give` is there"})

case("option", "attribute", "an option is gone", """
== Give
import Lean.Data.Options
register_option garden.deep : Nat := { defValue := 3 }
register_option garden.wide : Nat := { defValue := 4 }
== Used
import Give
set_option garden.deep 5 in
def used : Nat := 1
== Beside
import Give
def beside : Nat := 2
== Another
import Give
set_option garden.wide 5 in
def another : Nat := 3
""", [("Give", "register_option garden.deep : Nat := { defValue := 3 }\n", "")], {"Used": "sets the option"}, "Used")

case("start-up-lost", "attribute", "a module does something at the start no longer, and nobody names it", """
== Far
initialize gate : IO.Ref Nat ← IO.mkRef 1
== Give
import Far
initialize gate.modify (· + 1)
def other : Nat := 2
== Used
import Lean.Elab.Command
import Give
open Lean Elab Command
run_cmd logInfo m!"the gate stands at {← gate.get}"
== Beside
import Give
def beside : Nat := other
""", [("Give", "initialize gate.modify (· + 1)\n", "")], {"Used": "reads what the start-up left"})

case("unifier-hint", "attribute", "a hint for the unifier is gone", """
== Give
structure Bag where
  Carrier : Type
  first : Carrier
def seedBag : Bag := ⟨Nat, 0⟩
unif_hint (b : Bag) where
  b ≟ seedBag
  |- b.Carrier ≟ Nat
== Used
import Give
def bagOf {b : Bag} (_ : b.Carrier) : Bag := b
def used : Bag := bagOf (3 : Nat)
== Beside
import Give
def beside : Bag := seedBag
""", [("Give", "unif_hint (b : Bag) where\n  b ≟ seedBag\n  |- b.Carrier ≟ Nat\n", "")], {"Used": "needs the hint"}, "Used")

case("simp-scoped", "simp", "a theorem is a simp lemma no longer where its namespace is open", """
== Give
def f (n : Nat) : Nat := n + n
theorem Shed.give : f 0 = 0 := by unfold f; omega
namespace Shed
attribute [scoped simp] give
theorem other : f 2 = 4 := rfl
end Shed
== Used
import Give
open Shed in
theorem used : f 0 + 1 = 1 := by simp
== Beside
import Give
open Shed in
theorem beside : f 2 = 4 := other
""", [("Give", "attribute [scoped simp] give\n", "")], {"Used": "`simp` needs the lemma"}, "Used")

case("congr", "simp", "a theorem is known to `simp` as one about equal arguments no longer", """
== Give
opaque pick (p : Prop) [Decidable p] (n : Nat) : Nat
@[congr] axiom give {p : Prop} [Decidable p] {m n : Nat} (h : p → m = n) : pick p m = pick p n
def other : Nat := 2
== Used
import Give
theorem used (k : Nat) : pick (k = 0) k = pick (k = 0) 0 := by simp +contextual
== Beside
import Give
def beside : Nat := other
""", [("Give", "@[congr] axiom", "axiom")], {"Used": "`simp` needs the theorem"}, "Used")

case("norm-cast", "simp", "a theorem is known to `norm_cast` no longer", """
== Give
opaque Big : Type
@[coe] axiom Big.of : Nat → Big
noncomputable instance : Coe Nat Big := ⟨Big.of⟩
axiom Big.le : Big → Big → Prop
@[norm_cast] axiom give (m n : Nat) : Big.le (m : Big) (n : Big) ↔ m ≤ n
theorem other (m : Nat) : Big.le (m : Big) (m : Big) := (give m m).2 (Nat.le_refl m)
== Used
import Give
theorem used (m n : Nat) (h : m ≤ n) : Big.le (m : Big) (n : Big) := by norm_cast
== Beside
import Give
theorem beside (m : Nat) : Big.le (m : Big) (m : Big) := other m
""", [("Give", "@[norm_cast] axiom", "axiom")], {"Used": "`norm_cast` needs the theorem"}, "Used")

case("elab-as-elim", "attribute", "a theorem is used as a principle of elimination no longer", """
== Give
@[elab_as_elim] theorem give {motive : Nat → Prop} (n : Nat) (zero : motive 0) (more : ∀ n, motive n → motive (n + 1)) : motive n := Nat.rec zero more n
theorem other : 1 = 1 := rfl
== Used
import Give
theorem used (n : Nat) : 0 + n = n := give n rfl (fun _ h => congrArg (· + 1) h)
== Beside
import Give
theorem beside : 1 = 1 := other
""", [("Give", "@[elab_as_elim] theorem", "theorem")], {"Used": "Lean has to find the motive in another way, and doesn't"}, "Used")

case("shown-by-hand", "attribute", "a function is gone that shows a declaration in messages", """
== Far
def plus (a b : Nat) : Nat := a + b
syntax:65 term:65 " ⊞ " term:66 : term
macro_rules | `($a ⊞ $b) => `(plus $a $b)
== Give
import Lean.PrettyPrinter.Delaborator
import Far
@[app_unexpander plus] def give : Lean.PrettyPrinter.Unexpander
  | `($_ $a $b) => `($a ⊞ $b)
  | _ => throw ()
def other : Nat := 2
== Used
import Give
#check plus 1 2
== Beside
import Give
def beside : Nat := plus 1 other
""", [("Give", "@[app_unexpander plus] def", "def")], {"Used": "prints `plus 1 2` in another way"})

case("derive-handler", "attribute", "a class can be derived no longer", """
== Give
import Lean.Elab.Deriving.Basic
open Lean Elab Command
class Mark (α : Type) where
  mark : Nat
initialize registerDerivingHandler ``Mark fun names => do
  for name in names do
    elabCommand (← `(instance : Mark $(mkIdent name) := ⟨7⟩))
  return true
def other : Nat := 2
== Used
import Give
structure Plant where
  height : Nat
  deriving Mark
== Beside
import Give
def beside : Nat := other
""", [("Give", """initialize registerDerivingHandler ``Mark fun names => do
  for name in names do
    elabCommand (← `(instance : Mark $(mkIdent name) := ⟨7⟩))
  return true
""", "")], {"Used": "derives `Mark`"}, "Used")

case("linter", "attribute", "a linter is gone that says something of each definition of its importers, and that they don't name", """
== Give
import Lean.Elab.Command
open Lean Elab Command
initialize addLinter { run := fun stx => do if stx.find? (·.isOfKind ``Lean.Parser.Command.declaration) |>.isSome then logInfo "a declaration" }
def other : Nat := 2
== Mid
import Give
== Used
import Mid
def used : Nat := 1
== Quiet
import Mid
""", [("Give", "initialize addLinter { run := fun stx => do if stx.find? (·.isOfKind ``Lean.Parser.Command.declaration) |>.isSome then logInfo \"a declaration\" }\n", "")],
     {"Used": "the linter speaks no longer"})

case("linter-set", "attribute", "a set of linters is gone", """
== Give
import Lean.Linter.Sets
register_linter_set linter.set.garden := linter.unusedVariables
def other : Nat := 2
== Used
import Give
set_option linter.set.garden true in
def used : Nat := 1
== Beside
import Give
def beside : Nat := other
""", [("Give", "register_linter_set linter.set.garden := linter.unusedVariables\n", "")], {"Used": "sets the option of the set"}, "Used")

case("module-deprecated", "attribute", "a module is deprecated no longer, of which every import warned", """
== Give
import Lean.Linter.Deprecated
deprecated_module "sow in March" (since := "2026-12-29")
def other : Nat := 2
== Used
import Give
def used : Nat := 1
== Above
import Used
def above : Nat := used
""", [("Give", 'deprecated_module "sow in March" (since := "2026-12-29")\n', "")], {"Used": "warns of its import no longer"})

case("syntax-deprecated", "attribute", "a word is deprecated no longer", """
== Far
syntax (name := waterStx) "water!" : term
macro_rules | `(water!) => `(1)
== Give
import Lean.Linter.Deprecated
import Far
deprecated_syntax waterStx "say it in another way" (since := "2026-12-29")
def other : Nat := 2
== Used
import Give
def used : Nat := water!
== Beside
import Give
def beside : Nat := other
""", [("Give", 'deprecated_syntax waterStx "say it in another way" (since := "2026-12-29")\n', "")], {"Used": "warns no longer"})

case("trace-class", "attribute", "a class of traces is gone", """
== Give
import Lean.Util.Trace
initialize Lean.registerTraceClass `garden
def other : Nat := 2
== Used
import Give
set_option trace.garden true in
def used : Nat := 1
== Beside
import Give
def beside : Nat := other
""", [("Give", "initialize Lean.registerTraceClass `garden\n", "")], {"Used": "sets the option of the class"}, "Used")

case("shown-anonymous", "attribute", "a structure is shown with angle brackets no longer", """
== Give
@[pp_using_anonymous_constructor] structure Plant where
  height : Nat
def other : Nat := 2
== Used
import Give
#check (Plant.mk 3)
== Beside
import Give
def beside : Nat := other
""", [("Give", "@[pp_using_anonymous_constructor] structure", "structure")], {"Used": "prints a plant in another way"})

case("out-param", "attribute", "a class finds its second type by itself no longer", """
== Give
class Holds (α : Type) (β : outParam Type) where
  get : α → β
instance : Holds String Nat := ⟨String.length⟩
def other : Nat := 2
== Used
import Give
#eval Holds.get "bean"
== Beside
import Give
def beside : Nat := other
""", [("Give", "(β : outParam Type)", "(β : Type)")], {"Used": "has to say the type"}, "Used")

case("tactic-extended", "notation", "a tactic of Lean's own is extended by a module no longer", """
== Give
opaque Dry : Prop
axiom dry : Dry
macro_rules | `(tactic| trivial) => `(tactic| exact dry)
def other : Nat := 2
== Used
import Give
theorem used : Dry := by trivial
== Beside
import Give
def beside : Nat := other
""", [("Give", "macro_rules | `(tactic| trivial) => `(tactic| exact dry)\n", "")], {"Used": "`trivial` needs the rule"}, "Used")

case("decreasing", "notation", "the proofs that a function ends are made in one way less", """
== Give
opaque size : Nat → Nat
axiom size_less (n : Nat) : size n < size (n + 1)
macro_rules | `(tactic| decreasing_tactic) => `(tactic| exact size_less _)
def other : Nat := 2
== Used
import Give
def used : Nat → Nat
  | 0 => 0
  | n + 1 => used n
termination_by n => size n
== Beside
import Give
def beside : Nat := other
""", [("Give", "macro_rules | `(tactic| decreasing_tactic) => `(tactic| exact size_less _)\n", "")], {"Used": "needs the rule"}, "Used")

case("library-note", "attribute", "a line above a declaration is gone, and the declaration stands in another line", """
== Give
def other : Nat := 2
def give : Nat := 1
== Used
import Lean.Elab.Command
import Give
open Lean Elab Command
run_cmd logInfo m!"in line {(← findDeclarationRanges? `give).map (·.range.pos.line)}"
== Beside
import Give
def beside : Nat := give
""", [("Give", "def other : Nat := 2\n", "\n")], {})

case("library-line", "attribute", "a declaration above another is gone, with its line", """
== Give
def other : Nat := 2
def give : Nat := 1
== Used
import Lean.Elab.Command
import Give
open Lean Elab Command
run_cmd logInfo m!"in line {(← findDeclarationRanges? `give).map (·.range.pos.line)}"
== Beside
import Give
def beside : Nat := give
""", [("Give", "def other : Nat := 2\n", "")], {"Used": "prints in which line `give` is"})

case("docstring-asked", "attribute", "the text on a whole module is gone", """
== Give
/-! Sow in March. -/
def give : Nat := 1
== Used
import Lean.Elab.Command
import Give
open Lean Elab Command
run_cmd logInfo m!"{((getModuleDoc? (← getEnv) `Losses.DocstringAsked.Give).getD #[]).map (·.doc)}"
== Beside
import Give
def beside : Nat := give
""", [("Give", "/-! Sow in March. -/\n", "")], {"Used": "prints the text"})

case("asked-by-hand", "attribute", "compile-time code asks in many ways for what is lost", """
== Give
def Shed.give : Nat := 1
@[reducible] def size : Type := Nat
def other : Nat := 2
== Space
import Lean.Elab.Command
import Give
open Lean Elab Command
run_cmd logInfo m!"{(← getEnv).isNamespace `Shed}"
== Place
import Lean.Elab.Command
import Give
open Lean Elab Command
run_cmd logInfo m!"{((← getEnv).getModuleIdxFor? `Shed.give).isSome}"
== Kind
import Lean.Elab.Command
import Give
open Lean Elab Command
run_cmd logInfo m!"{((← getEnv).find? `Shed.give).isSome}"
== Status
import Lean.Elab.Command
import Give
open Lean Elab Command
run_cmd logInfo m!"{(← liftCoreM <| getReducibilityStatus `size) matches .reducible}"
== Compiled
import Lean.Elab.Command
import Give
open Lean Elab Command
run_cmd logInfo m!"{(IR.findEnvDecl (← getEnv) `Shed.give).isSome}"
== Table
import Lean.Elab.Command
import Give
open Lean Elab Command
run_cmd logInfo m!"{(← getEnv).header.moduleData.size == 0}"
== Beside
import Give
def beside : Nat := other
""", [("Give", "def Shed.give : Nat := 1\n@[reducible] def", "def")],
     {"Space": "asks for the namespace", "Place": "asks where the name is", "Kind": "asks for the name", "Status": "asks for the mark", "Compiled": "asks for its code"})

# ---- what compiled code takes from an import

case("inline", "code", "a function is inlined no longer", """
== Give
@[inline] def give (n : Nat) : Nat := (n * 3 + 1) * (n + 7)
def other : Nat := 2
== Used
import Give
def used (n : Nat) : Nat := give (n + 5)
== Named
import Give
theorem named : give 0 = 7 := rfl
== Beside
import Give
def beside : Nat := other
""", [("Give", "@[inline] def", "def")], {"Used": "its code holds the body of `give`", "Named": DIGEST.format("give")})

case("specialize", "code", "a function is copied no longer for each function that is passed to it", """
== Give
@[specialize] def each (f : Nat → Nat) : List Nat → Nat
  | [] => 0
  | x :: xs => f x + each f xs
def other : Nat := 2
== Used
import Give
def used (xs : List Nat) : Nat := each (fun n => 3 * n) xs
== Beside
import Give
def beside : Nat := other
""", [("Give", "@[specialize] def", "def")], {"Used": "its code holds a copy of `each`"})

case("specialized-copy", "code", "a module leaves a copy of a function no longer that its importers' code calls", """
== Each
@[specialize] def each (f : Nat → Nat) : List Nat → Nat
  | [] => 0
  | x :: xs => f x + each f xs
== Give
import Each
def give (xs : List Nat) : Nat := each (fun n => 3 * n) xs
def other : Nat := 2
== Used
import Give
def used (xs : List Nat) : Nat := each (fun n => 3 * n) xs
== Beside
import Give
def beside : Nat := other
""", [("Give", "def give (xs : List Nat) : Nat := each (fun n => 3 * n) xs\n", "")], {"Used": "has to make the copy itself"})

case("export", "code", "a function has a name of its own in C no longer", """
== Give
@[noinline, export garden_give] def give (n : Nat) : Nat := n * 3 + 1
def other : Nat := 2
== Used
import Give
def used (n : Nat) : Nat := give (n + 5)
== Named
import Give
theorem named : give 0 = 1 := rfl
== Beside
import Give
def beside : Nat := other
""", [("Give", "@[noinline, export garden_give] def", "@[noinline] def")], {"Used": "its code calls `garden_give`", "Named": DIGEST.format("give")})

case("extern", "code", "a function is one of C no longer", """
== Give
@[extern "lean_nat_add"] def give (a b : Nat) : Nat := a + b
def other : Nat := 2
== Used
import Give
def used (n : Nat) : Nat := give n 5
== Named
import Give
theorem named : give 1 1 = 2 := rfl
== Beside
import Give
def beside : Nat := other
""", [("Give", '@[extern "lean_nat_add"] def', "def")], {"Used": "its code calls `lean_nat_add`", "Named": DIGEST.format("give")})

case("implemented-by", "code", "another function does the work of one no longer", """
== Give
def fast (n : Nat) : Nat := n * 2 + n * n
@[implemented_by fast] def give (n : Nat) : Nat := n + n + n * n
def other : Nat := 2
== Used
import Give
def used (n : Nat) : Nat := give (n + 5)
== Named
import Give
theorem named : give 1 = 3 := rfl
== Beside
import Give
def beside : Nat := other
""", [("Give", "@[implemented_by fast] def", "def")], {"Used": "its code calls `fast`", "Named": DIGEST.format("give")})

case("compiler-rule-lost", "code", "a rule of the compiler is gone that names no user", """
== Num
def slow (n : Nat) : Nat := n + n + n * n
def fast (n : Nat) : Nat := n * 2 + n * n
== Give
import Num
@[csimp] theorem give : @slow = @fast := by funext n; unfold slow fast; omega
def other : Nat := 2
== Used
import Give
def used (n : Nat) : Nat := slow (n + 5)
== Beside
import Give
theorem beside : slow 1 = 3 := rfl
""", [("Give", "@[csimp] theorem", "theorem")], {"Used": "its code calls `fast`"})

case("noncomputable", "code", "a definition has no code any more, and means the same", """
== Give
def give : Nat := 1
def other : Nat := 2
== Used
import Give
def used : Nat := give + 1
== Named
import Give
theorem named : give = 1 := rfl
== Beside
import Give
def beside : Nat := other
""", [("Give", "def give", "noncomputable def give")], {"Used": "its code calls `give`", "Named": DIGEST.format("give")}, "Used")

case("needless-argument", "code", "the compiler leaves an argument of a function in place that it left out before", """
== Give
@[noinline] def give (n m : Nat) : Nat := n * 3 + 1
def other : Nat := 2
== Used
import Give
def used (n : Nat) : Nat := give n (n * n)
== Beside
import Give
def beside : Nat := other
""", [("Give", "def give (n m : Nat) : Nat := n * 3 + 1", "def give (n m : Nat) : Nat := n * 3 + m")],
     {"Used": "its code calls `give` with one argument"})

CODE_NAME = """
== Num
@[noinline] def each (f : Nat → Nat) : Nat := f 3
== First
import Num
def rake (n : Nat) : Nat := each (fun x => x * n)
def far : Nat := 7
== Second
def rake._lam_0 : Nat := 5
def other : Nat := 2
== Used
import Lean.Elab.Command
import First
import Second
open Lean Elab Command
def used : Nat := rake._lam_0
run_cmd do
  let env ← getEnv
  logInfo m!"{(env.getModuleIdxFor? `rake._lam_0).map (env.allImportedModuleNames[·]!)}"
== After
import Lean.Elab.Command
import Second
import First
open Lean Elab Command
def after : Nat := rake._lam_0
run_cmd do
  let env ← getEnv
  logInfo m!"{(env.getModuleIdxFor? `rake._lam_0).map (env.allImportedModuleNames[·]!)}"
== Beside
import First
import Second
def beside : Nat := other + far
"""

case("code-name", "code", "the code of one module has a function no longer whose name is a definition of another", CODE_NAME,
     [("First", "each (fun x => x * n)", "n")], {"Used": "asks which module has the name"})

case("code-name-definition", "code", "a definition is gone, and the code of another module still has a function of that name", CODE_NAME,
     [("Second", "def rake._lam_0 : Nat := 5\n", "")], {"Used": "names the definition", "After": "the same"}, "Used After")

case("pass-lost", "code", "a step of the compiler is gone that a module had added for its importers", """
== Give
import Lean.Compiler.LCNF.PassManager
open Lean Compiler LCNF
@[cpass] def give : PassInstaller := .append .base #[{ name := `garden, phase := .base, run := fun decls => do Lean.logInfo "compiled"; return decls }]
def other : Nat := 2
== Mid
import Give
theorem mid : other = 2 := rfl
== Used
import Mid
def used : Nat := 1
""", [("Give", "@[cpass] def", "def")], {"Used": "the step speaks no longer"})

RUN = """
== Far
def fast (n : Nat) : Nat := n + 100
@[implemented_by fast] def far (n : Nat) : Nat := n + 1
def other : Nat := 2
== Give
import Far
@[noinline] def give (n : Nat) : Nat := far n
== Used
import Give
#eval give 3
== Beside
import Give
def beside : Nat := other
"""

case("run", "code", "a function two imports away is done by another one no longer, and the importer runs it", RUN,
     [("Far", "@[implemented_by fast] def", "def")], {"Used": "prints another number", "Give": "its code calls `fast`"})

case("run-precompiled", "code", "the same, where the compiles of importers run the machine code of the modules", RUN,
     [("Far", "@[implemented_by fast] def", "def")], {"Used": "prints another number", "Give": "its code calls `fast`"},
     lakefile="precompileModules = true\n", needs="ld.lld")

# ---- what Lean makes beside the declarations

case("equation-lemma", "made", "a module makes a lemma no longer that its importers' proofs use", """
== Num
def double (n : Nat) : Nat := n + n
== Give
import Num
theorem give (n : Nat) (h : n = 1) : double n = 2 := by simp [double, h]
def other : Nat := 2
== Used
import Give
theorem used (n : Nat) (h : n = 0) : double n = 0 := by simp [double, h]
== Beside
import Give
def beside : Nat := other
""", [("Give", "theorem give (n : Nat) (h : n = 1) : double n = 2 := by simp [double, h]\n", "")],
     {"Used": "has to make the lemma about `double` itself"})

case("matcher", "made", "a module has a `match` no longer that is the same as one of its importers", """
== Give
def give (n : Nat) : Nat := match n with
  | 0 => 1
  | n + 1 => n
def other : Nat := 2
== Used
import Give
def used (n : Nat) : Nat := match n with
  | 0 => 1
  | n + 1 => n
== Beside
import Give
def beside : Nat := other
""", [("Give", "def give (n : Nat) : Nat := match n with\n  | 0 => 1\n  | n + 1 => n\n", "")], {})

case("induction-made", "made", "a module makes a principle of induction no longer that its importers name", """
== Num
def half : Nat → Nat
  | 0 => 0
  | 1 => 0
  | n + 2 => half n + 1
== Give
import Num
theorem give (n : Nat) : half n ≤ n := by
  induction n using half.induct <;> simp_all [half] <;> omega
def other : Nat := 2
== Used
import Give
theorem used (n : Nat) : half n ≤ n := by
  induction n using half.induct <;> simp_all [half] <;> omega
== Beside
import Give
def beside : Nat := other
""", [("Give", """theorem give (n : Nat) : half n ≤ n := by
  induction n using half.induct <;> simp_all [half] <;> omega
""", "")], {"Used": "has to make the principle itself"})

case("body-farther", "made", "a definition two imports away has another body, which compile-time code of the importer runs", """
== Far
@[noinline] def far (n : Nat) : Nat := n + 1
@[noinline] def other : Nat := 2
== Give
import Far
@[noinline] def give (n : Nat) : Nat := far n
== Used
import Give
#eval give 3
== Beside
import Give
theorem beside : other = 2 := rfl
""", [("Far", "n + 1", "n + 2")], {"Used": "prints another number", "Give": DIGEST.format("far")})

case("axiom-lost", "made", "a theorem rests on an axiom no longer, and says the same", """
== Give
axiom luck : 1 + 1 = 2
theorem give : 1 + 1 = 2 := luck
def other : Nat := 2
== Mid
import Give
theorem mid : 1 + 1 = 2 := give
== Used
import Mid
theorem used : 1 + 1 = 2 := mid
#print axioms used
== Beside
import Mid
def beside : Nat := other
""", [("Give", "theorem give : 1 + 1 = 2 := luck", "theorem give : 1 + 1 = 2 := rfl")], {"Used": "lists the axioms", "Mid": DIGEST.format("give")})

case("body-lost", "made", "a definition shows its body no longer", """
== Give
def give : Nat := 1
def other : Nat := 2
== Used
import Give
theorem used : give = 1 := rfl
== Beside
import Give
def beside : Nat := other
""", [("Give", "def give : Nat := 1", "opaque give : Nat")], {"Used": "looks into `give`"}, "Used")

case("twin-theorem", "made", "one of two modules that state the same theorem states it no longer", """
== First
theorem twin : 1 = 1 := rfl
def other : Nat := 2
== Second
theorem twin : 1 = 1 := rfl
== Used
import First
import Second
theorem used : 1 = 1 := twin
== Beside
import First
import Second
def beside : Nat := other
""", [("First", "theorem twin : 1 = 1 := rfl\n", "")], {"Used": "its `.ilean` names the module of `twin`"})

# ---- namespaces, `export` and `open`

case("namespace", "namespace", "the last name of a namespace is gone", """
== Give
def Shed.give : Nat := 1
def other : Nat := 2
== Used
import Give
open Shed
def used : Nat := other
== Beside
import Give
def beside : Nat := other
""", [("Give", "def Shed.give : Nat := 1\n", "")], {"Used": "opens `Shed`"}, "Used")

case("namespace-empty", "namespace", "a namespace is gone that never had a name", """
== Give
namespace Shed.Door
end Shed.Door
def other : Nat := 2
== Used
import Give
open Shed.Door
def used : Nat := other
== Beside
import Give
def beside : Nat := other
""", [("Give", "namespace Shed.Door\nend Shed.Door\n", "")], {"Used": "opens `Shed.Door`"}, "Used")

case("namespace-still", "namespace", "a module gives a namespace no longer that another one still gives", """
== Far
def Shed.far : Nat := 1
== Give
def Shed.give : Nat := 1
def other : Nat := 2
== Used
import Give
import Far
open Shed
def used : Nat := far
== Beside
import Give
import Far
def beside : Nat := other
""", [("Give", "def Shed.give : Nat := 1\n", "")], {})

case("namespace-passed-on", "namespace", "a module gives a namespace no longer, and one above it has a name in it too", """
== Give
def Shed.give : Nat := 1
def other : Nat := 2
== Mid
import Give
def Shed.mid : Nat := 2
== Used
import Mid
open Shed
def used : Nat := mid
== Beside
import Mid
def beside : Nat := other
""", [("Give", "def Shed.give : Nat := 1\n", "")], {})

case("namespace-farther", "namespace", "a namespace is gone that `open` opens, and one of that name is farther away", """
== Give
def Shed.Door.give : Nat := 1
def Door.give : Nat := 2
def other : Nat := 3
== Used
import Give
namespace Shed
open Door
def used : Nat := give
#eval used
end Shed
== Beside
import Give
def beside : Nat := other
""", [("Give", "def Shed.Door.give : Nat := 1\n", "")], {"Used": "`open Door` opens the other one now"})

case("overload", "namespace", "one of the two names is gone that an open one can mean", """
== Give
def Shed.give (n : Nat) : Nat := n
def Lane.give (s : String) : Nat := s.length
def Shed.other : Nat := 3
== Used
import Give
open Shed Lane
def used : Nat := give "bean"
#eval used
== Beside
import Give
open Shed Lane
def beside : Nat := other
""", [("Give", "def Shed.give (n : Nat) : Nat := n\n", "")], {})

case("export-lost", "namespace", "a name is exported no longer", """
== Give
def Shed.give : Nat := 1
def other : Nat := 2
export Shed (give)
== Used
import Give
def used : Nat := give
== Beside
import Give
def beside : Nat := Shed.give + other
""", [("Give", "export Shed (give)\n", "")], {"Used": "names `give`"}, "Used")

case("export-lost-farther", "namespace", "a name is exported no longer, and now finds another one farther away", """
== Give
def Shed.give : Nat := 1
def give : Nat := 2
def Lane.other : Nat := 3
namespace Lane
export Shed (give)
end Lane
== Used
import Give
namespace Lane
def used : Nat := give
#eval used
end Lane
== Beside
import Give
def beside : Nat := give + Lane.other
""", [("Give", "namespace Lane\nexport Shed (give)\nend Lane\n", "")], {"Used": "`give` is `_root_.give` now"})

case("open-only", "namespace", "a name is gone that `open` lists", """
== Give
def Shed.give : Nat := 1
def Shed.other : Nat := 2
== Used
import Give
open Shed (give)
def used : Nat := 1
== Beside
import Give
open Shed (other)
def beside : Nat := other
""", [("Give", "def Shed.give : Nat := 1\n", "")], {"Used": "opens `give`"}, "Used")

case("open-hiding", "namespace", "a name is gone that `open` hides", """
== Give
def Shed.give : Nat := 1
def Shed.other : Nat := 2
== Used
import Give
open Shed hiding give
def used : Nat := other
== Beside
import Give
open Shed
def beside : Nat := other
""", [("Give", "def Shed.give : Nat := 1\n", "")], {"Used": "hides `give`"}, "Used")

case("open-renaming", "namespace", "a name is gone that `open` gives another name", """
== Give
def Shed.give : Nat := 1
def Shed.other : Nat := 2
== Used
import Give
open Shed renaming give → got
def used : Nat := 1
== Beside
import Give
open Shed renaming other → else_
def beside : Nat := else_
""", [("Give", "def Shed.give : Nat := 1\n", "")], {"Used": "renames `give`"}, "Used")

# ---- the import lines, and nothing that a module holds

case("import-dropped", "import", "a module drops an import on which its importer relied", """
== Give
def give : Nat := 1
== Mid
import Give
def mid : Nat := 2
== Used
import Mid
def used : Nat := give
== Beside
import Mid
def beside : Nat := mid
""", [("Mid", "import Give\n", "")], {"Used": "names `give`"}, "Used")

case("import-dropped-still-there", "import", "a module drops an import that its importer has by another way too", """
== Give
def give : Nat := 1
instance give' : Inhabited Nat := ⟨5⟩
== Mid
import Give
def mid : Nat := 2
== Side
import Give
instance side : Inhabited Nat := ⟨6⟩
== Used
import Mid
import Side
def used : Nat := give + mid + default
#eval used
== Beside
import Mid
import Side
def beside : Nat := mid
""", [("Mid", "import Give\n", "")], {})

case("import-dropped-order", "import", "a module drops an import that its importer has by another way too, after another module", """
== Give
instance give : Inhabited Nat := ⟨5⟩
== Mid
import Give
def mid : Nat := 2
== Far
instance far : Inhabited Nat := ⟨6⟩
== Used
import Mid
import Far
import Give
def used : Nat := default
#eval used
== Beside
import Mid
import Far
import Give
def beside : Nat := mid
""", [("Mid", "import Give\n", "")], {"Used": "`give` comes last now"})

case("import-dropped-library", "import", "a module drops an import of Lean's library on which its importer relied", """
== Mid
import Std.Data.HashMap
def mid : Nat := 2
== Used
import Mid
def used : Std.HashMap Nat Nat := {}
== Beside
import Mid
def beside : Nat := mid
""", [("Mid", "import Std.Data.HashMap\n", "")], {"Used": "names `Std.HashMap`"}, "Used")

case("import-listed", "import", "a module drops an import, and another prints the list of all modules", """
== Give
def give : Nat := 1
== Mid
import Give
def mid : Nat := 2
== Used
import Lean.Elab.Command
import Mid
open Lean Elab Command
run_cmd logInfo m!"{(← getEnv).allImportedModuleNames.filter (·.getRoot == `Losses)}"
== Beside
import Lean.Elab.Command
import Mid
open Lean Elab Command
run_cmd logInfo m!"{mid}"
""", [("Mid", "import Give\n", "")], {"Used": "prints the modules"})

case("twin-other", "import", "a module drops an import of one of two that say other things under one name, and the user has both now", """
== First
theorem twin : 1 = 1 := rfl
== Second
theorem twin : 1 = 1 := rfl
== Mid
import First
import Second
def mid : Nat := 3
== Used
import Mid
import Second
def used : Nat := mid
== Beside
import Mid
def beside : Nat := mid
""", [("Mid", "import Second\n", ""), ("Second", "theorem twin : 1 = 1 := rfl", "theorem twin : 2 = 2 := rfl")],
     {"Used": "has two theorems of one name that say other things"}, "Used")

case("twin-lost-below", "import", "the first of two modules that state the same theorem states it no longer, and the user's import has only that one", """
== First
theorem twin : 1 = 1 := rfl
def other : Nat := 2
== Second
theorem twin : 1 = 1 := rfl
== Mid
import First
theorem mid : 1 = 1 := twin
== Used
import Second
import First
theorem used : 1 = 1 := twin
== Beside
import First
def beside : Nat := other
""", [("First", "theorem twin : 1 = 1 := rfl\n", "")], {"Mid": "names `twin`", "Used": "its `.olean` has a digest of all that states `twin`"}, "Mid")

# Two modules declare one name, which the import takes only where it can keep one of the two (`checkImportConflicts` in Lean). Who
# imports both compiles again where that is no longer so, or where it uses the name and another one is kept.
TWO_AXIOMS = """
== Fair
def fair (n : Nat) : Prop := n = n
== First
import Fair
axiom same : fair 0
def first : Nat := 1
== Second
import Fair
axiom same : fair 0
== Used
import First
import Second
theorem used : fair 0 := same
== Beside
import First
import Second
def beside : Nat := 3
"""
TWO_THEOREMS = """
== First
theorem twin : 1 = 1 := rfl
def other : Nat := 2
== Second
theorem twin : 1 = 1 := rfl
== Third
def third : Nat := 3
== Mid
import First
import Second
import Third
def mid : Nat := 4
== Used
import Mid
theorem used : 1 = 1 := twin
== Beside
import Mid
def beside : Nat := other
"""
case("same-axiom-value-beside", "same", "one of two modules that state the same axiom has another value beside it", TWO_AXIOMS,
     [("First", "def first : Nat := 1", "def first : Nat := 2")], {})
case("same-axiom-other-statement", "same", "one of two modules that state the same axiom states another one", TWO_AXIOMS,
     [("First", "axiom same : fair 0", "axiom same : fair 1")],
     {"Used": "has two axioms of one name that say other things", "Beside": "has them too"}, "Used Beside")
case("same-axiom-definition", "same", "one of two modules that state the same axiom defines the name", TWO_AXIOMS,
     [("First", "axiom same : fair 0", "def same : Nat := 0")],
     {"Used": "has an axiom and a definition of one name", "Beside": "has them too"}, "Used Beside")
case("same-theorem-proof", "same", "one of two modules that state the same theorem proves it in another way", TWO_THEOREMS,
     [("First", "theorem twin : 1 = 1 := rfl", "theorem twin : 1 = 1 := by decide")], {})
case("same-theorem-definition", "same", "one of two modules that state the same theorem has a definition of that name", TWO_THEOREMS,
     [("First", "theorem twin : 1 = 1 := rfl", "def twin : 1 = 1 := rfl")],
     {"Mid": "has a theorem and a definition of one name", "Used": "what it imports fails", "Beside": "what it imports fails"}, "Mid")
case("same-theorem-axiom", "same", "one of two modules that state the same theorem has an axiom of it, and the import takes both", TWO_THEOREMS,
     [("First", "theorem twin : 1 = 1 := rfl", "axiom twin : 1 = 1")], {"Used": "its `.olean` has a digest of all that states `twin`"})
case("same-theorem-last-axiom", "same", "the same with the second of the two", TWO_THEOREMS,
     [("Second", "theorem twin : 1 = 1 := rfl", "axiom twin : 1 = 1")], {"Used": "its `.olean` has a digest of all that states `twin`"})
case("same-theorem-third", "same", "a third module states the same theorem", TWO_THEOREMS,
     [("Third", "def third : Nat := 3\n", "def third : Nat := 3\ntheorem twin : 1 = 1 := rfl\n")],
     {"Used": "its `.olean` has a digest of all that states `twin`"})
case("same-theorem-third-other", "same", "a third module has a theorem of that name that says something else", TWO_THEOREMS,
     [("Third", "def third : Nat := 3\n", "def third : Nat := 3\ntheorem twin : 2 = 2 := rfl\n")],
     {"Mid": "has two theorems of one name that say other things", "Used": "what it imports fails", "Beside": "what it imports fails"}, "Mid")
case("same-theorem-turned", "same", "the imports of two modules that state the same theorem change places", TWO_THEOREMS,
     [("Mid", "import First\nimport Second\n", "import Second\nimport First\n")], {"Used": "its `.ilean` names the module of `twin`"})
case("same-axiom-turned", "same", "the imports of a theorem and an axiom of one name change places", TWO_THEOREMS.replace(
     "== Third", "== Other\naxiom twin : 1 = 1\n== Third").replace("import Second", "import Other"),
     [("Mid", "import First\nimport Other\n", "import Other\nimport First\n")], {"Used": "its `.ilean` names the module of `twin`"})

case("same-axiom-type", "same", "what two axioms of one name state is a proposition by another name", TWO_AXIOMS.replace("def fair", "def Truth : Type := Prop\ndef fair"),
     [("Fair", "(n : Nat) : Prop", "(n : Nat) : Truth")],
     {"First": "names `fair`", "Second": "names `fair`", "Used": "has two axioms of which Lean does not see that they are propositions", "Beside": "has them too"},
     "Used Beside")

# A file with the `module` header sees a theorem of its imports as an axiom. Lean takes two of one name only where the statement ends
# in something that gives `Prop`, and `p` in this one does not. A file without the header sees the theorems themselves.
VARIABLE = "theorem twin (p : Prop) (h : p) : p := h\n"


def second_theorem(first, second, headed=""):
    """Two modules, and one that imports both. The second gets the theorem `second`. Those named in `headed` have the header."""
    said = lambda name, text: "\n".join("public " + line if name in headed.split() and line.startswith(("theorem", "def")) else line for line in text.split("\n"))
    texts = {"First": first, "Second": "def other : Nat := 2\n", "Used": "import First\nimport Second\ndef used : Nat := other\n"}
    text = "\n" + "".join(f"== {name}\n{'module' + chr(10) if name in headed.split() else ''}{said(name, one)}" for name, one in texts.items())
    return text, [("Second", said("Second", texts["Second"]), said("Second", texts["Second"] + second))]


REFUSED = {"Used": "its import refuses the two"}
case("same-late", "same", "a second module states a theorem that ends in a variable", *second_theorem(VARIABLE, VARIABLE), {})
case("same-late-module", "same", "the same, and all have the header", *second_theorem(VARIABLE, VARIABLE, "First Second Used"), REFUSED, "Used")
case("same-late-mixed", "same", "the same, and only the first has the header", *second_theorem(VARIABLE, VARIABLE, "First"), {})
case("same-late-below", "same", "the same, and the two have the header, and who imports them has not", *second_theorem(VARIABLE, VARIABLE, "First Second"), {})
EQUATION = "theorem twin (n : Nat) : n = n := rfl\n"
case("same-late-prop", "same", "all have the header, and the theorem is an equation", *second_theorem(EQUATION, EQUATION, "First Second Used"), {})
case("same-late-level", "same", "a second module states a theorem with another name for the universe",
     *second_theorem("theorem twin.{u} (a : Type u) (x : a) : x = x := rfl\n", "theorem twin.{v} (a : Type v) (x : a) : x = x := rfl\n"), REFUSED, "Used")
TOGETHER = """mutual
theorem twin (n : Nat) : n = n := by
  cases n with
  | zero => rfl
  | succ n => exact congrArg Nat.succ (twin.two n)
theorem twin.two (n : Nat) : n = n := by
  cases n with
  | zero => rfl
  | succ n => exact congrArg Nat.succ (twin n)
end
"""
case("same-late-block", "same", "a second module proves a theorem together with another one", *second_theorem(EQUATION, TOGETHER), REFUSED, "Used")
AXIOM, EQUAL = "axiom twin (p : Prop) (h : p) : p\n", "axiom twin (n : Nat) : n = n\n"
case("same-late-axiom", "same", "a second module has an axiom that states what the theorem of the first does", *second_theorem(VARIABLE, AXIOM), {})
case("same-late-theorem", "same", "the same, and the theorem is in the second", *second_theorem(AXIOM, VARIABLE), {})
case("same-late-axioms", "same", "a second module states the same axiom, which ends in a variable", *second_theorem(AXIOM, AXIOM), REFUSED, "Used")
case("same-late-axiom-block", "same", "a second module proves what an axiom states together with another theorem", *second_theorem(EQUAL, TOGETHER), REFUSED, "Used")

case("module-renamed", "import", "a module has another name, and the one that imports it follows", """
== Give
def give : Nat := 1
== Mid
import Give
def mid : Nat := 2
== Used
import Mid
def used : Nat := give
== Beside
import Mid
def beside : Nat := mid
""", [("Give", "def give : Nat := 1\n", None), ("Gave", None, "def give : Nat := 1\n"), ("Mid", "import Give\n", "import Gave\n")],
     {"Used": "its `.ilean` names the module of `give`"})

ORDER = """
== Far
class Tall (α : Type) where
  tall : Nat
def f (n : Nat) : Nat := n + n
syntax "water!" : term
== First
import Far
instance first : Tall Nat := ⟨1⟩
@[simp] theorem first' : f 0 = 0 := by unfold f; omega
macro_rules | `(water!) => `(1)
== Second
import Far
instance second : Tall Nat := ⟨2⟩
@[simp] theorem second' : f 0 = 0 := by unfold f; omega
macro_rules | `(water!) => `(2)
== Mid
import First
import Second
def mid : Nat := 3
== Used
import Mid
def used : Nat := Tall.tall Nat
#eval used
== Simp
import Mid
theorem simp : f 0 + 1 = 1 := by simp
== Macro
import Mid
def macro' : Nat := water!
#eval macro'
== Beside
import Mid
def beside : Nat := mid
"""

case("places-changed", "import", "two modules that give the same change places", ORDER,
     [("Mid", "import First\nimport Second\n", "import Second\nimport First\n")],
     {"Used": "the last instance is taken", "Simp": "one of the two lemmas is tried first", "Macro": "the last rule is taken"})

case("places-changed-twin", "import", "two modules that state the same theorem change places", """
== First
theorem twin : 1 = 1 := rfl
== Second
theorem twin : 1 = 1 := rfl
== Mid
import First
import Second
def mid : Nat := 3
== Used
import Mid
theorem used : 1 = 1 := twin
== Beside
import Mid
def beside : Nat := mid
""", [("Mid", "import First\nimport Second\n", "import Second\nimport First\n")],
     {"Used": "its `.ilean` names the first module that has `twin`"})

case("places-changed-tables", "import", "two modules that give something to the same tables change places", """
== Table
import Lean
open Lean Elab Command
initialize rows : SimplePersistentEnvExtension Nat (List Nat) ← registerSimplePersistentEnvExtension {
  addEntryFn := fun s n => s ++ [n]
  addImportedFn := fun es => es.foldl (fun s e => s ++ e.toList) [] }
elab "#row " n:num : command => modifyEnv fun env => rows.addEntry env n.getNat
syntax (name := sip) "sip!" : term
structure Plant where
  height : Nat
def f (n : Nat) : Nat := n + n
== First
import Table
open Lean Elab Term
#row 1
def One.seed : Nat := 1
export One (seed)
elab_rules : term | `(sip!) => return mkNatLit 1
@[app_unexpander f] def showOne : PrettyPrinter.Unexpander | `($_ $n) => `(one $n) | _ => throw ()
infixl:65 (name := plus) " ⊞ " => Nat.add
@[ext] theorem Plant.one (a b : Plant) (h : a.height = b.height) : a = b := by cases a; cases b; simp_all
== Second
import Table
open Lean Elab Term
#row 2
def Two.seed : Nat := 2
export Two (seed)
elab_rules : term | `(sip!) => return mkNatLit 2
@[app_unexpander f] def showTwo : PrettyPrinter.Unexpander | `($_ $n) => `(two $n) | _ => throw ()
infixl:65 (name := times) " ⊞ " => Nat.ble
@[ext] theorem Plant.two (a b : Plant) (h : b.height = a.height) : a = b := by cases a; cases b; simp_all
== Mid
import First
import Second
def mid : Nat := 3
== Rows
import Mid
open Lean Elab Command
run_cmd logInfo m!"{rows.getState (← getEnv)}"
== Seed
import Mid
#check_failure (seed : Nat)
== Sip
import Mid
#eval sip!
== Shown
import Mid
#check f 3
== Signs
import Mid
#check_failure 1 ⊞ 2
== Ext
import Mid
theorem ext (a b : Plant) (h : a.height = b.height) : a = b := by ext; first | exact h | exact h.symm
== Beside
import Mid
def beside : Nat := mid
""", [("Mid", "import First\nimport Second\n", "import Second\nimport First\n")],
     {"Rows": "prints the entries in their order", "Seed": "an error names both in their order",
      "Sip": "the last elaborator is taken", "Shown": "the last way to show it is taken", "Signs": "an error names both in their order",
      "Ext": "the last theorem is taken"})

case("places-changed-start-up", "import", "two modules that do something at the start change places", """
== Far
initialize gate : IO.Ref (List Nat) ← IO.mkRef []
== First
import Far
initialize gate.modify (· ++ [1])
== Second
import Far
initialize gate.modify (· ++ [2])
== Mid
import First
import Second
def mid : Nat := 3
== Used
import Lean.Elab.Command
import Mid
open Lean Elab Command
run_cmd logInfo m!"{← gate.get}"
""", [("Mid", "import First\nimport Second\n", "import Second\nimport First\n")], {"Used": "prints what the two did at the start"})


case("native-argument", "code", "the project gives the C compiler another argument, on which the machine code of a module hangs, and its C code is the same", """
== Give
@[extern c inline "lean_box(GARDEN_WIDTH)"] opaque width : Unit → Nat
def give (_ : Unit) : Nat := width ()
== Used
import Give
#eval give ()
== Beside
def beside : Nat := 1
""", [("lakefile", "-DGARDEN_WIDTH=3", "-DGARDEN_WIDTH=4")], {"Used": "runs the machine code"},
     lakefile='precompileModules = true\nmoreLeancArgs = ["-DGARDEN_WIDTH=3"]\n', needs="ld.lld")


case("derived-name", "code", "a module gets by hand what Lean else derives from a definition, by which it unfolds that", """
== Give
def f (n : Nat) : Nat := n + n
def other : Nat := 2
== Used
import Give
theorem used (n : Nat) : f n = n + n := rfl
== Named
import Give
def named (n : Nat) : Nat := f n
== Beside
import Give
def beside : Nat := other
""", [("Give", "def other", "def f._sunfold (n : Nat) : Nat := n\ndef other")], {"Used": "Lean unfolds `f` in another way"}, "Used")


# ---- what a command asks of a module, and not of what it declares

ASKS = """
== Give
def give : Nat := 1
== Other
def other : Nat := 1
== Mid
import Give
def mid : Nat := 2
== Used
import Lean
import Mid
open Lean Elab Command
run_cmd do
  let env ← getEnv
  let some it := env.getModuleHandleFor? `give | throwError "it is gone"
  logInfo m!"{SAYS}"
== Beside
import Mid
def beside : Nat := mid
"""

case("module-place", "asked", "a module has another place among all, since one more comes before it", ASKS.replace("SAYS", "it"),
     [("Mid", "import Give", "import Other\nimport Give")], {"Used": "says the place"})

case("module-names", "asked", "a module declares one more name", ASKS.replace("SAYS", "(env.header.constNamesOf it).size"),
     [("Give", "def give", "def more : Nat := 1\ndef give")], {"Used": "says how many names it declares"})

case("module-line", "asked", "the line that imports a module gets `meta`", """
== Give
module
public def give : Nat := 1
== Mid
module
public import Give
public def mid : Nat := 2
== Used
import Lean
import Mid
open Lean Elab Command
run_cmd do
  let env ← getEnv
  let some it := env.getModuleHandleFor? `give | throwError "it is gone"
  logInfo m!"{(env.header.importOf it).isMeta}"
== Beside
import Mid
def beside : Nat := mid
""", [("Mid", "public import Give", "public meta import Give")], {"Used": "says whether it is `meta`"})

case("table-reference", "asked", "what a reference in a table holds is another number, for which no digest can vouch", """
== Table
import Lean
open Lean Elab Command
initialize boxes : SimplePersistentEnvExtension (IO.Ref Nat) (Array (IO.Ref Nat)) ← registerSimplePersistentEnvExtension {
  addEntryFn := Array.push
  addImportedFn := fun es => es.foldl (· ++ ·) #[] }
elab "#box " n:num : command => do
  let box ← IO.mkRef n.getNat
  modifyEnv (boxes.addEntry · box)
== Give
import Table
#box 1
== Used
import Give
open Lean Elab Command
run_cmd
  for box in boxes.getState (← getEnv) do logInfo m!"{← box.get}"
== Beside
import Give
def beside : Nat := 1
""", [("Give", "#box 1", "#box 2")], {"Used": "says the number"})


# ---- how an import sees a module: the module system

PASSED = """
== Give
module
public def give : Nat := 1
== Mid
module
public import Give
public def mid : Nat := 2
== Used
module
import Mid
def used : Nat := give
== Beside
module
import Mid
def beside : Nat := mid
== Plain
import Mid
def plain : Nat := give
"""

case("public-import-lost", "form", "a module passes an import on no longer", PASSED,
     [("Mid", "public import Give", "import Give")], {"Used": "names `give`"}, "Used")

case("all-import-lost", "form", "a module imports all of another one no longer; its own line changes", """
== Give
module
def hidden : Nat := 4
public def other : Nat := 2
== Used
module
import all Give
def used : Nat := hidden
== Beside
module
import all Give
def beside : Nat := other
""", [("Used", "import all Give", "import Give")], {}, "Used")

case("all-import-lost-above", "form", "a module imports all of another one no longer, which it didn't use", """
== Give
module
def hidden : Nat := 4
public def other : Nat := 2
== Mid
module
import all Give
public def mid : Nat := 3
== Used
module
import Mid
import Give
def used : Nat := other
== All
module
import all Mid
def all : Nat := mid
== Beside
module
import Mid
def beside : Nat := mid
""", [("Mid", "import all Give", "import Give")], {})

PASSING = """
== Give
def give : Nat := 1
== Mid
import Give
== Used
import Mid
def used : Nat := give
== Beside
import Mid
def beside : Nat := 2
"""

case("module-header-passing", "form", "a file that only imports becomes one of the module system, and a plain file above it sees all the same what it imports", PASSING.replace("def give", "module\npublic def give"),
     [("Mid", "import Give\n", "module\nimport Give\n")], {})

case("module-header-passing-still", "form", "the same, with a public import", PASSING.replace("def give", "module\npublic def give"),
     [("Mid", "import Give\n", "module\npublic import Give\n")], {})

case("meta-import-lost", "form", "a module passes an import on for compile time no longer", """
== Give
module
public def give : Nat := 1
== Mid
module
public meta import Give
public def mid : Nat := 2
== Used
module
import Mid
public meta import Lean.Elab.Command
open Lean Elab Command
run_cmd logInfo m!"{give}"
== Beside
module
import Mid
public meta import Lean.Elab.Command
open Lean Elab Command
run_cmd logInfo m!"here"
""", [("Mid", "public meta import Give", "public import Give")], {"Used": "runs `give`"}, "Used")

case("meta-path-lost", "form", "a module passes an import on for compile time no longer, and another one still passes it on for the rest", """
== Give
module
public def give : Nat := 1
== Mid
module
public meta import Give
public def mid : Nat := 2
== Side
module
public import Give
public def side : Nat := 3
== Used
module
import Mid
import Side
public meta import Lean.Elab.Command
open Lean Elab Command
run_cmd logInfo m!"{give}"
== Beside
module
import Mid
import Side
def beside : Nat := give + mid
""", [("Mid", "public meta import Give\n", "")], {"Used": "runs `give`"}, "Used")

case("start-up-behind", "form", "a module starts with another value, and a file has only its code, for what runs while that compiles", """
== Give
module
public initialize gate : IO.Ref Nat ← IO.mkRef 1
public def other : Nat := 2
== Mid
module
import Give
public def look : IO Nat := gate.get
public def mid : Nat := 3
== Used
module
meta import Mid
public meta import Lean.Elab.Command
open Lean Elab Command
run_cmd logInfo m!"the gate stands at {← look}"
== Beside
module
import Mid
def beside : Nat := mid
""", [("Give", "IO.mkRef 1", "IO.mkRef 2")], {"Used": "reads what the start-up left"})

case("meta-start-up-behind", "form", "the same with `meta` and an initializer that has a name: the module exports both names, which stay", """
== Far
module
public initialize gate : IO.Ref Nat ← IO.mkRef 1
== Give
module
public meta import Far
meta def setUp : IO Nat := do gate.modify (· + 1); return 5
@[init setUp] public meta opaque mark : Nat
== Mid
module
import Give
public def mid : Nat := 3
== Used
module
meta import Far
meta import Mid
public meta import Lean.Elab.Command
open Lean Elab Command
run_cmd logInfo m!"the gate stands at {← gate.get}"
== Beside
module
import Mid
def beside : Nat := mid
""", [("Give", "(· + 1)", "(· + 2)")], {"Used": "reads what the start-up left"})

# With this option the import of a file with the header loads the code of each module below it, also of `Give`.
case("server-start-up-behind", "form", "the same with the option by which an editor compiles, behind an import that is not passed on", """
== Far
module
public initialize gate : IO.Ref Nat ← IO.mkRef 1
== Give
module
import Far
initialize gate.modify (· + 1)
== Mid
module
import Give
public def mid : Nat := 3
== Used
module
meta import Far
import Mid
public meta import Lean.Elab.Command
open Lean Elab Command
run_cmd logInfo m!"the gate stands at {← gate.get}"
== Plain
import Far
import Mid
import Lean.Elab.Command
open Lean Elab Command
run_cmd logInfo m!"the gate stands at {← gate.get}"
== Beside
module
import Far
def beside : Nat := 3
""", [("Give", "(· + 1)", "(· + 2)")], {"Used": "reads what the start-up left", "Plain": "reads what the start-up left"},
     lakefile="\n[leanOptions]\nElab.inServer = true\n")

# Without the option a file with the header has no such texts, and `Plain` has them in any case.
case("server-doc", "form", "with that option, the text that explains a definition is another one", """
== Give
module
/-- one -/
public def give : Nat := 1
== Used
module
import Give
public meta import Lean.DocString
public meta import Lean.Elab.Command
open Lean Elab Command
run_cmd logInfo m!"{← findDocString? (← getEnv) ``give}"
== Plain
import Give
import Lean.Elab.Command
open Lean Elab Command
run_cmd logInfo m!"{← findDocString? (← getEnv) ``give}"
== Beside
module
import Give
def beside : Nat := give
""", [("Give", "/-- one -/", "/-- two -/")], {"Used": "shows the text", "Plain": "shows the text"},
     lakefile="\n[leanOptions]\nElab.inServer = true\n")

case("all-import-chain", "form", "a module drops an import of its own that `import all` of it shows", """
== Give
module
public def give : Nat := 1
== Mid
module
import Give
public def mid : Nat := 2
== Used
module
import all Mid
def used : Nat := give
== Beside
module
import all Mid
def beside : Nat := mid
== Outside
module
import Mid
def outside : Nat := mid
""", [("Mid", "import Give\n", "")], {"Used": "names `give`"}, "Used")

case("section-lost", "form", "all that a module declares is public no longer", """
== Give
module
public section
def give : Nat := 1
instance : Inhabited String := ⟨"bean"⟩
end
public def other : Nat := 2
== Used
module
import Give
def used : Nat := give
== Default
module
import Give
def default' : String := default
#eval default'
== Beside
module
import Give
def beside : Nat := other
""", [("Give", "public section\n", "section\n")], {"Used": "names `give`", "Default": "Lean finds its own default now"}, "Used")

case("exposed-code", "form", "a function that is inlined shows its body no longer", """
== Give
module
@[inline, expose] public def give (n : Nat) : Nat := (n * 3 + 1) * (n + 7)
public def other : Nat := 2
== Used
module
import Give
public def used (n : Nat) : Nat := give (n + 5)
== Beside
module
import Give
def beside : Nat := other
""", [("Give", "@[inline, expose] public def", "@[expose] public def")], {"Used": "its code holds the body of `give`"})

case("module-header-lost", "form", "a file is one of the module system no longer", """
== Give
module
public def give : Nat := 1
public def other : Nat := 2
== Used
module
import Give
def used : Nat := give
== Plain
import Give
def plain : Nat := give
""", [("Give", "module\npublic def give : Nat := 1\npublic def other", "def give : Nat := 1\ndef other")],
     {"Used": "a file of the module system can't import a plain one", "Plain": DIGEST.format("give")}, "Used")

case("module-header-added", "form", "a file becomes one of the module system, and nothing in it is public", GIVE,
     [("Give", "def give : Nat := 1\n", "module\ndef give : Nat := 1\n")],
     {"Used": "names `give`, which is private to the module now", "Beside": "the same with `other`"}, "Used Beside")

case("module-header-added-above", "form", "the same, one import further away", """
== Give
def give : Nat := 1
def other : Nat := 2
== Mid
import Give
def mid : Nat := 2
== Used
import Mid
def used : Nat := give
== Beside
import Mid
def beside : Nat := mid
""", [("Give", "def give : Nat := 1\n", "module\ndef give : Nat := 1\n")],
     {"Used": "names `give`, which is private to the module now"}, "Used")

case("public-lost", "form", "a definition is public no longer", """
== Give
module
public def give : Nat := 1
public def other : Nat := 2
== Used
module
import Give
def used : Nat := give
== All
module
import all Give
def all : Nat := give
== Plain
import Give
def plain : Nat := give
== Beside
module
import Give
def beside : Nat := other
== BesidePlain
import Give
def besidePlain : Nat := other
""", [("Give", "public def give", "def give")],
     {"Used": "names `give`", "All": "`give` is the module's own name now", "Plain": "names `give`"}, "Used Plain")

case("public-instance-lost", "form", "an instance is public no longer, and another one takes its place", """
== Far
module
public class Tall (α : Type) where
  tall : Nat
public instance far : Tall Nat := ⟨1⟩
== Give
module
public import Far
public instance give : Tall Nat := ⟨2⟩
public def other : Nat := 2
== Used
module
import Give
def used : Nat := Tall.tall Nat
== Beside
module
import Give
def beside : Nat := other
""", [("Give", "public instance", "instance")], {"Used": "Lean finds `far` now"})

case("exposed-lost", "form", "a definition shows its body to other modules no longer", """
== Give
module
@[expose] public def give : Nat := 1
public def other : Nat := 2
== Used
module
public import Give
public theorem used : give = 1 := rfl
== Beside
module
import Give
def beside : Nat := other
== All
module
import all Give
theorem all : give = 1 := rfl
""", [("Give", "@[expose] public def", "public def")], {"Used": "looks into `give`", "All": DIGEST.format("give")}, "Used")

case("meta-lost", "form", "a definition is one for compile time no longer", """
== Give
module
public meta def give : Nat := 1
public def other : Nat := 2
== Used
module
import Give
public meta import Lean.Elab.Command
open Lean Elab Command
run_cmd logInfo m!"{give}"
== Beside
module
import Give
def beside : Nat := other
""", [("Give", "public meta def", "public def")], {"Used": "runs `give`"}, "Used")

# ---- the project's own file

case("project-option", "import", "the project gives an option no longer", """
== Used
def used : Nat → Nat := fun n => n
#check fun n : Nat => n
== Beside
def beside : Nat := 1
""", [("lakefile", "[leanOptions]\npp.unicode.fun = true\n", "")], {"Used": "prints `fun` in another way"},
     lakefile="\n[leanOptions]\npp.unicode.fun = true\n")

case("project-arguments", "import", "the project gives Lean an argument no longer", """
== Used
def used : Nat → Nat := fun n => n
#check fun n : Nat => n
== Beside
def beside : Nat := 1
""", [("lakefile", 'moreLeanArgs = ["-Dpp.unicode.fun=true"]\n', "")], {"Used": "prints `fun` in another way"},
     lakefile='moreLeanArgs = ["-Dpp.unicode.fun=true"]\n')

# The difference noted at `import-by-hand-gone` holds here too.
case("no-module-of-the-project", "import", "the library of the project counts a module as its own no longer, whose files are still there", """
== Give
def give : Nat := 1
== Used
import Give
def used : Nat := give
== Above
import Used
def above : Nat := used
== Beside
def beside : Nat := 1
""", [("lakefile", '"Losses.NoModuleOfTheProject.Give", ', "")],
     {"Used": "nobody makes what it imports", "Above": "what it imports fails", "Give": "is no module of the project"}, "Used", lakefile="\n")

# ---- lost and back again

case("back", "back", "a definition was gone, which failed, and is there again as it was", GIVE, [], {}, first=[GONE], first_fails="Used")

case("back-changed", "back", "a definition was gone, which failed, and is there again with another body", GIVE,
     [("Give", "def give : Nat := 1", "def give : Nat := 5")], {"Used": "its code holds the body of `give`"}, first=[GONE], first_fails="Used")

case("back-moved", "back", "a definition was gone, which failed, and is there again in another module", MOVED,
     [GONE, ("Other", "def far : Nat := 7\n", "def far : Nat := 7\ndef give : Nat := 1\n")],
     {"Used": "its `.ilean` names the module of `give`"}, first=[GONE], first_fails="Used")

case("back-conflict", "back", "a module had a definition that another one has too, which failed, and is as it was again", MOVED, [], {},
     first=[("Other", "def far : Nat := 7\n", "def far : Nat := 7\ndef give : Nat := 1\n")], first_fails="Used Beside")

case("back-dropped", "back", "a module dropped an import, which failed, and has it again, with another one gone", """
== Give
def give : Nat := 1
== Far
def far : Nat := 3
== Mid
import Give
import Far
def mid : Nat := 2
== Used
import Mid
def used : Nat := give
== Beside
import Mid
def beside : Nat := mid
""", [("Mid", "import Far\n", "")], {}, first=[("Mid", "import Give\n", "")], first_fails="Used")

case("back-farther", "back", "a nearer definition came, and is gone again", """
== Far
def Shed.give : Nat := 1
== Give
import Far
def Shed.Door.other : Nat := 3
== Used
import Give
namespace Shed.Door
def used : Nat := give
#eval used
end Shed.Door
== Beside
import Give
namespace Shed.Door
def beside : Nat := other
end Shed.Door
""", [], {}, first=[("Give", "def Shed.Door.other : Nat := 3\n", "def Shed.Door.other : Nat := 3\ndef Shed.Door.give : Nat := 2\n")])
