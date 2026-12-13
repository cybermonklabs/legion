# The write path of the 9 placements

`zz_write_probe_test.go`, copied into `packages/envoy/internal/dispatch/pmdoc`, prints for each of
R1's 9 placements of the shape of `generated-indented-code-g22-g1471-round6`, and for micromark's
pull request 273's own two cases, whether `Parse` reads it and what `ParseForWrite` answers.
Run with `go test -count=1 -run '^TestZZWriteProbe$' -v ./internal/dispatch/pmdoc/` from
`packages/envoy` (with `GOWORK=off` in an archive that holds no `go.work` members beside it).

- `main-9e78cb99.txt`: at `main`, both read all 11 texts.
- `head-c4249cd5.txt`: at the product head (the confined Go change), `Parse` reads all 11, and
  `ParseForWrite` refuses 7 of the 9 placements: the read-back of the rendering it would store
  differs (an outer item's spread) or is refused (`emptyItemEndsOuterItem`). Go's writer writes the
  indented code fenced, and writes the outer item without the blank line after the empty item it
  holds, so the rendering no longer stands past indented code, where the confined reader reads
  that shape.
