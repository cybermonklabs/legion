# A type above 5% in the lines that are there, and no lines of ./internal/api: the FAIL stands,
# and the verdict also names what could not be read.
include "census"; (healthy | select(startswith("./internal/api\t") | not)), handoffs(37; "fence"; 3)
