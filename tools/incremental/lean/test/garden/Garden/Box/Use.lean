module

import Garden.Box.A
public import Garden.Box.B

namespace Garden.Box

/-- A public statement may name `lid` only because `Garden.Box.B` passes `Garden.Box.A` on. -/
public theorem lid_nothing : lid 0 = 0 := lid_zero

end Garden.Box
