module

import all Garden.Box.A

namespace Garden.Box

/-- `import all` shows how `lid` is computed. -/
theorem lid_one : lid 1 = 4 := by simp [lid, screws]

end Garden.Box
