module

import Lean
meta import Lean

public theorem Garden.Late.used : True := trivial

open Lean Elab Command in
run_cmd recordIndirectModUse "garden" `Garden.Late.used
