# The two boot repairs, and the two facts whose own transaction runs an admission pass, begin
# exclusive, as the spec lists them (Verification v34).
include "census"; healthy, facts("./internal/daemon"; "OwnersAcceptanceRepair"; "exclusive"; "-"; 2),
  facts("./internal/daemon"; "CutoverMergerRepair"; "exclusive"; "-"; 2),
  facts("./internal/daemon"; "CatchUpApplied"; "exclusive"; "-"; 1),
  facts("./internal/admit"; "ProjectUpdated"; "exclusive"; "-"; 1)
