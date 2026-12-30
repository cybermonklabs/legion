import Garden.Syntax

namespace Garden

def monday : Nat := water% 4

theorem monday_eq : monday = 8 := rfl

def grown : Plant := ⟨"leek", 1⟩ ⊕⊕ 2

/-- The plant grows by the sum, since `+` binds more strongly. -/
def taller : Plant := ⟨"leek", 1⟩ ⊕⊕ 1 + 2

end Garden
