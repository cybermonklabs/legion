import Garden.Size

namespace Garden

instance [Size α] : Size (List α) := ⟨fun l => (l.map size).sum⟩

instance [Size α] [Size β] : Size (α × β) := ⟨fun p => size p.1 + size p.2⟩

end Garden
