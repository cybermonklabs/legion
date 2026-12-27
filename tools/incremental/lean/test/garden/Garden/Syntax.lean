import Garden.Num

namespace Garden

/-- `water% n` is what a plant gets on a day. -/
macro "water% " n:term : term => `(Garden.double $n)

infixl:65 " ⊕⊕ " => Plant.grow

end Garden
