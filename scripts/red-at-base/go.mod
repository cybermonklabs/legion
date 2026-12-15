// The Go programs of the red-at-base tools, each built from a copy in a directory of its own:
// scripts/red-at-base.sh's go-verdict and command-launch, whose header says what each does, and
// census.py's census/go-tests, whose docstring says what it reads. No Go workspace of the
// repository lists this module, so a go command run here takes GOWORK=off, as `GOWORK=off go vet ./...`.
module redatbase

go 1.21
