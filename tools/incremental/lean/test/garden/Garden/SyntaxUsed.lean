import Garden.Syntax

namespace Garden

def monday : Nat := water% 4

theorem monday_eq : monday = 8 := rfl

def grown : Plant := ⟨"leek", 1⟩ ⊕⊕ 2

end Garden
