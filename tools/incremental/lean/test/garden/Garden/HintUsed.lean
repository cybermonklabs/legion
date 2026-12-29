import Garden.Hint

namespace Garden

def bagOf {b : Bag} (_ : b.Carrier) : Bag := b

/-- Lean finds the bag. -/
def found : Bag := bagOf (3 : Nat)

end Garden
