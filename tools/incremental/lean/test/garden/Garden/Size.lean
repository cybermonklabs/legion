import Garden.Basic

namespace Garden

class Size (α : Type) where
  size : α → Nat

export Size (size)

instance : Size Nat := ⟨id⟩

instance : Size Plant := ⟨Plant.height⟩

end Garden
