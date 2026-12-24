"""The packages of Envoy's module whose fault cases of nats-server's LoadLastSeq fault the merge group runs.

FAULT_CASE_PACKAGES are the packages whose Go files declare a lastseqfault.Case, each run on the
hooked build of the release that go.mod links (build (1)); a test of
internal/lastseqfault/window holds the list to the packages that declare one.
SECOND_BUILD_PACKAGES are the packages whose cases the merge group also runs on build (2), the
hooked build without the fix, inside the two-build window: the head judge
(internal/lastseqfault/window) fails a head inside the window where this list is missing, empty
or leaves out a package of FAULT_CASE_PACKAGES. The judge reads both lists as text, so each stays
an assignment at a line's start whose value is a list of strings alone.
"""

FAULT_CASE_PACKAGES = [
    "./cmd/listener/",
    "./internal/lastseqfault/",
]

SECOND_BUILD_PACKAGES = [
    "./cmd/listener/",
    "./internal/lastseqfault/",
]
