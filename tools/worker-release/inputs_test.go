package main

import (
	"strings"
	"testing"
)

func TestInputs(t *testing.T) {
	docker := `FROM scratch AS base
COPY source /src
COPY first\
  second /more/
ADD ["assets/*.tgz", "/pkgs/"]
RUN --mount=type=bind,src=licenses,dst=/in \
    --mount=type=bind,source=examples,target=/other \
    cat /in
RUN cat <<'END'
COPY ignored /fake
END
FROM base
COPY --from=base /src /new
COPY --from=base /opt/node_modules/@scope/package/LICENSE /licenses/package
`
	inputs, err := parseInputs(strings.NewReader(docker), strings.NewReader("source/**/testdata/**\n!source/a/testdata/pin\n"))
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{
		"source/file": true, "source/a/testdata/test": false, "source/a/testdata/pin": true,
		"assets/one.tgz": true, "assets/one.txt": false, "licenses": true,
		"examples/file": true, "ignored": false, "src": false, "README.md": false,
		"first": true, "second": true, "firstsecond": false,
		"opt/node_modules/@scope/package/LICENSE": false,
	} {
		got, err := inputs.includes(path)
		if err != nil || got != want {
			t.Errorf("%s: %v, %v; want %v", path, got, err, want)
		}
	}
}

func TestUnresolvedInputCannotBeSkipped(t *testing.T) {
	for _, s := range []string{
		"COPY $SRC /in", "RUN --mount=src=$SRC,target=/in cat /in", "COPY --from=unknown foo /bar",
		"RUN --mount=src=one,source=two,target=/in cmd", "RUN --mount=src=one cmd",
		"RUN --mount=from=unknown,target=/in cmd", "RUN --mount=src=one,target=/in,dst=/two cmd",
		"FROM scratch AS base", "FROM $DYNAMIC AS stage", "COPY --from=base --from=other file /out",
		"RUN cat <<'UNFINISHED'", "ONBUILD COPY new /out", "# escape=`", "COPY source /out \\",
		"RUN --mount=type=tmpfs,src=one,target=/in cmd", "RUN --mount=type=bind,source=one,target=$OUT cmd",
		"FROM scratch AS BASE", "RUN --mount=type=bind,source=one,ro,readonly,target=/in cmd",
		"ADD --from=base file /in", "COPY --chmod=0644 --chmod=0755 file /in",
		"COPY --chmod=$MODE file /in", "COPY --from=base $SRC /in", "COPY source $OUT",
		"COPY --from=base /opt/@scope/$PKG /out", "COPY --from=base /opt/@scope/../other /out",
		"COPY --from=base /opt/@scope/** /out", "COPY --from=unknown /opt/@scope/tool /out",
		"COPY @scope/package /out", "COPY source /out/@scope",
		"RUN --mount=from=base,source=$SRC,target=/in cmd", "RUN --mount=from=,target=/in cmd",
		"RUN --mount=source=one,target=/in --mount=src=two,target=/in cmd",
		"RUN echo # <<EOF\nCOPY invisible /in\nEOF", "FROM scratch AS 0",
	} {
		if _, err := parseInputs(strings.NewReader("FROM scratch AS base\nCOPY existing /out\n"+s+"\n"), strings.NewReader("")); err == nil {
			t.Errorf("accepted unresolved %q", s)
		}
	}
}
