import Garden.Shed

namespace Garden.Shed.Door

/-- `rake` is looked for in `Garden.Shed.Door`, then in `Garden.Shed`, and found in `Garden`. -/
def raked : Nat := rake 4

#eval raked

end Garden.Shed.Door
