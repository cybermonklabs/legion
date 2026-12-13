# `aborted` names both 25P02, which moves the fact to the exclusive scope at once, and 40001, which
# tries its scope once more; the line cannot tell them apart, so one `aborted` counts as a fallback.
include "census"; healthy, handoffs(18; "aborted"; 2)
