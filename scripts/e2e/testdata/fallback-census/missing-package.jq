# The census of ./internal/api is gone, though its go test ended ok.
include "census"; healthy | select(startswith("./internal/api\t") | not)
