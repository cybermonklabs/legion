# A second `placement` retry moves the fact to the exclusive scope (treelock.Next), so it fell
# back: 2 of 20.
include "census"; healthy, handoffs(18; "placement,placement"; 2)
