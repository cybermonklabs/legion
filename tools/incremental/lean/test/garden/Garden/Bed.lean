import Garden.SizeList

namespace Garden

def bed : List Plant := [⟨"bean", 3⟩, ⟨"pea", 2⟩]

theorem size_bed : size bed = 5 := rfl

end Garden
