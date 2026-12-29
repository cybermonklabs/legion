import Garden.Seeds
import Garden.Shed

namespace Garden

/-- Lean chooses the instance. -/
def firstPlant : Plant := default

#eval firstPlant.name

end Garden
