# A fact whose one retry was `placement` or `deadlock` ran again under its own scope
# (treelock.Next), so it did not fall back: 0 of 20 here.
include "census";
healthy, handoffs(10; "placement"; 5), facts("./internal/daemon"; "HandoffComplete"; "shared"; "deadlock"; 5)
