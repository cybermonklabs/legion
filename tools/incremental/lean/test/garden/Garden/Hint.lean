/-! Two bags for the same things, and a hint for Lean which of them to take. -/

namespace Garden

structure Bag where
  Carrier : Type

def seedBag : Bag := ⟨Nat⟩

def bulbBag : Bag := ⟨Nat⟩

unif_hint (b : Bag) where
  b ≟ seedBag
  |- b.Carrier ≟ Nat

end Garden
