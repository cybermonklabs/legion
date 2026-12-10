package ci_tools.pairing

import rego.v1

fixture_rows := [
	{"name":"quint","version":"0.35.0","pairing_read_from":"0.35.0","evaluator_version":"0.8.0","apalache_version":"0.62.4"},
	{"name":"quint-aarch64","version":"0.35.0","pairing_read_from":"0.35.0","evaluator_version":"0.8.0","apalache_version":"0.62.4"},
	{"name":"quint-evaluator","version":"0.8.0"},
	{"name":"quint-evaluator-aarch64","version":"0.8.0"},
	{"name":"apalache","version":"0.62.4"},
]
given(rows) := [{"path":manifest_path,"contents":{"tools":rows}}]
evaluate(rows) := result if result := deny with input as given(rows)
changed(n, patch) := [object.union(r, patch) | some r in fixture_rows; r.name == n]
updated(n, patch) := array.concat([r | some r in fixture_rows; r.name != n], changed(n, patch))
refuses(rows, fragment) if { some p in evaluate(rows); contains(p.msg,fragment) }

test_matching_pairing if count(evaluate(fixture_rows)) == 0

test_missing_canonical_identity if {
	result := deny with input as [{"path":"elsewhere/ci-tools.yaml","contents":{"tools":fixture_rows}}]
	some p in result
	contains(p.msg,"exactly one native object")
}
test_explicit_duplicate_records if {
	result := deny with input as array.concat(given(fixture_rows),given(fixture_rows))
	some p in result
	contains(p.msg,"exactly one native object")
}
test_nonobject_manifest if {
	result := deny with input as [{"path":manifest_path,"contents":[]}]
	some p in result
	contains(p.msg,"native object")
}
test_missing_tools if {
	result := deny with input as [{"path":manifest_path,"contents":{}}]
	some p in result
	contains(p.msg,"native array")
}
test_missing_quint if refuses([r | some r in fixture_rows; r.name != "quint"],"quint row is missing")
test_missing_arm_quint if refuses([r | some r in fixture_rows; r.name != "quint-aarch64"],"quint-aarch64 row is missing")
test_missing_evaluator if refuses([r | some r in fixture_rows; r.name != "quint-evaluator"],"evaluator_version requires version 0.8.0")
test_missing_arm_evaluator if refuses([r | some r in fixture_rows; r.name != "quint-evaluator-aarch64"],"quint-evaluator-aarch64 row is missing")
test_missing_apalache if refuses([r | some r in fixture_rows; r.name != "apalache"],"apalache_version requires version 0.62.4")
test_bad_quint_version if refuses(updated("quint",{"version":"999.0.0"}),"pairing_read_from pins 0.35.0")
test_bad_quint_release_class if refuses(updated("quint",{"version":35}),"version must be a release version")
test_multiline_quint if refuses(updated("quint",{"version":"0.35.0\n0.36.0"}),"must be a release version")
test_bad_pairing_source if refuses(updated("quint",{"pairing_read_from":null}),"pairing_read_from must be a release version")
test_bad_evaluator_pin if refuses(updated("quint",{"evaluator_version":""}),"evaluator_version must be a release version")
test_bad_apalache_pin if refuses(updated("quint",{"apalache_version":false}),"apalache_version must be a release version")
test_bad_evaluator_version if refuses(updated("quint-evaluator",{"version":"0.9.0"}),"evaluator_version pins 0.8.0")
test_bad_arm_evaluator_version if refuses(updated("quint-evaluator-aarch64",{"version":"0.9.0"}),"quint-aarch64 row's evaluator_version pins 0.8.0")
test_bad_apalache_version if refuses(updated("apalache",{"version":"0.63.0"}),"apalache_version pins 0.62.4")
test_architecture_version if refuses(updated("quint-aarch64",{"version":"0.36.0","pairing_read_from":"0.36.0"}),"quint row pins 0.35.0")
test_first_of_trimmed_duplicate_name if {
	rows := array.concat(fixture_rows,[{"name":" quint ","version":"999.0.0"}])
	result := evaluate(rows)
	some p in result
	contains(p.msg,"also the name")
	not some_mismatch(result)
}
some_mismatch(result) if { some p in result; contains(p.msg,"999.0.0") }
test_bad_row_shape if refuses(array.concat(fixture_rows,[7]),"nonblank string name")
test_unicode_blank_name if refuses(array.concat(fixture_rows,[{"name":"\u3000"}]),"nonblank string name")
test_diagnostic_is_one_line if {
	result := evaluate(updated("quint",{"version":"tab\tnewline\n"}))
	some p in result
	contains(p.msg,"version must be a release version")
	every p in result { not contains(p.msg,"\n"); not contains(p.msg,"\t") }
}
