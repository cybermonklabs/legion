package ci_tools

import rego.v1

# Rule 6 of ci_tools.rego holds YAML's reading of each row of .github/ci-tools.yaml to its own
# line reading (line_first and line_reading), which stands for tools/bazelci/pins's ParseRows and
# bazel/bun/repositories.bzl's _tool_row. TestRowsGolden and //bazel/bun:tool_row_test hold those
# two readers to tools/bazelci/pins/testdata/rows.yaml and rows.golden.json, and this test holds
# rule 6's reader to the same two files: a change to how a row is read that rule 6 does not follow
# fails here, rather than leave rule 6 comparing YAML with a reading no build makes. Each name the
# golden lists must read as the golden reads it, and a null golden means no row of that name is
# read; a golden that names no row fails.
#
# conftest verify loads no plain text file as data, so //rules/conftest/ci-tools:rows_golden_test
# hands both files to this test as one JSON document: data.ci_tools_rows_golden.rows, the text of
# rows.yaml, and data.ci_tools_rows_golden.golden, the object of rows.golden.json. The test puts
# that text in place of the manifest's decoded bytes (decoded_text), the one input the reader
# reads, and runs the reader itself. Data that lacks either file fails the test by name.

rows_given if is_string(data.ci_tools_rows_golden.rows)

golden_given if is_object(data.ci_tools_rows_golden.golden)

rows_text := data.ci_tools_rows_golden.rows if rows_given else := ""

golden := data.ci_tools_rows_golden.golden if golden_given else := {}

# The fields rule 6 reads for the first row of the name, undefined where it reads no row of it.
line_row(name) := data.main.line_reading(data.main.line_first(name))

golden_failures contains "the test's data holds no text of rows.yaml; run it through //rules/conftest/ci-tools:rows_golden_test" if {
	not rows_given
}

golden_failures contains "the test's data holds no object of rows.golden.json; run it through //rules/conftest/ci-tools:rows_golden_test" if {
	not golden_given
}

golden_failures contains "rows.golden.json names no row" if {
	golden_given
	count(golden) == 0
}

golden_failures contains sprintf("row %s: line_reading reads %v, and the golden reads no row of that name", [name, got]) if {
	some name, want in golden
	want == null
	got := line_row(name)
}

golden_failures contains sprintf("row %s: line_reading reads no row, and the golden reads %v", [name, want]) if {
	some name, want in golden
	want != null
	not line_row(name)
}

golden_failures contains sprintf("row %s: line_reading reads %v, and the golden reads %v", [name, got, want]) if {
	some name, want in golden
	want != null
	got := line_row(name)
	got != want
}

test_line_reader_reads_each_golden_row if {
	failures := golden_failures with data.main.decoded_text as {data.main.ci_tools: rows_text}
	every failure in sort(failures) {
		print(failure)
	}
	count(failures) == 0
}
