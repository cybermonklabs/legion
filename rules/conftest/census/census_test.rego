package main

import rego.v1

# fixtures.json was generated with real git ls-files/check-attr -z and the exact jq constructor
# extracted from census-input.sh. Each test passes a document as input directly, as
# `conftest test --parser json` does without --combine.
fixture := data.census_fixture

test_captured_git_and_jq_fixtures if {
	count(data.census_cases) > 0
	every case in data.census_cases {
		result := deny with input as case.document
		every expected in case.expected {
			some message in result
			contains(message, expected)
		}
		case_has_expected_outcome(result, case.expected)
	}
}

case_has_expected_outcome(result, expected) if count(expected) > 0
else if count(result) == 0

with_fields(fields) := object.union(fixture, fields)

test_pass if {
	result := deny with input as fixture
	count(result) == 0
}

test_each_effective_valueless_state if {
	every value in ["unspecified", "unset", "set", ""] {
		given := with_fields({"attrs": sprintf(".gitattributes\u0000quality-class\u0000config\u0000good.txt\u0000quality-class\u0000%s\u0000", [value])})
		result := deny with input as given
		sprintf("%q: effective quality-class is %q; set a class value in the root .gitattributes", ["good.txt", value]) in result
	}
}

test_path_delimiters_are_not_record_delimiters if {
	every path in ["with spaces.txt", "with:colons.txt", "with\nnewlines.txt", "with\ttabs.txt", "with[*]?.txt"] {
		given := with_fields({"paths": sprintf("%s\u0000", [path]), "attrs": sprintf("%s\u0000quality-class\u0000text\u0000", [path])})
		result := deny with input as given
		count(result) == 0
		bad := with_fields({"paths": sprintf("%s\u0000", [path]), "attrs": sprintf("%s\u0000quality-class\u0000unspecified\u0000", [path])})
		refused := deny with input as bad
		sprintf("%q: effective quality-class is %q; set a class value in the root .gitattributes", [path, "unspecified"]) in refused
	}
}

test_nested_attributes_named_exactly if {
	given := with_fields({"nested": "docs/space :\n/.gitattributes\u0000"})
	result := deny with input as given
	"\"docs/space :\\n/.gitattributes\": tracked .gitattributes outside the root; move its rules into the root .gitattributes" in result
}

test_valueless_declarations_even_when_overridden if {
	every token in ["quality-class", "-quality-class", "!quality-class", "quality-class="] {
		given := with_fields({"gitattributes": sprintf("%splanted.txt %s\nplanted.txt quality-class=text\n", [fixture.gitattributes, token])})
		result := deny with input as given
		sprintf(".gitattributes line %d: %q leaves quality-class with no value", [5, token]) in result
	}
}

test_first_token_is_a_pattern_and_comments_are_ignored if {
	given := with_fields({"gitattributes": concat("", [fixture.gitattributes, "quality-class text\n-quality-class text\n!quality-class text\nquality-class=unknown text\n  # *.txt -quality-class quality-class=unknown\n\"space quality-class=unknown\" quality-class=text\n"])})
	result := deny with input as given
	count(result) == 0
}

test_unknown_overridden_declaration if {
	given := with_fields({"gitattributes": concat("", [fixture.gitattributes, "planted.txt quality-class=unknown\nplanted.txt quality-class=text\n"])})
	result := deny with input as given
	".gitattributes line 5: declared quality-class=unknown is absent from .gitattributes at \"comparison-base\"" in result
}

test_removed_base_class if {
	given := with_fields({"gitattributes": ".gitattributes quality-class=config\n*.txt quality-class=text\n"})
	result := deny with input as given
	".gitattributes at \"comparison-base\" declares quality-class=jq, which no line of the root .gitattributes declares" in result
}

test_base_is_the_allowed_set if {
	given := with_fields({"gitattributes": concat("", [fixture.gitattributes, "*.qrk quality-class=added\n"]), "base_gitattributes": concat("", [fixture.base_gitattributes, "*.qrk quality-class=added\n"])})
	result := deny with input as given
	count(result) == 0
}

test_malformed_or_missing_document if {
	every given in [null, "", [], {}, [fixture], with_fields({"gitattributes": null}), with_fields({"paths": []}), with_fields({"base_ref": ""})] {
		result := deny with input as given
		count(result) > 0
	}
}

test_malformed_git_output if {
	every fields in [{"paths": "not-terminated"}, {"attrs": "not-terminated"}, {"nested": "not-terminated"}, {"attrs": "good.txt\u0000quality-class\u0000"}, {"attrs": ""}, {"paths": "", "attrs": ""}, {"attrs": "wrong.txt\u0000quality-class\u0000text\u0000good.txt\u0000other-attribute\u0000text\u0000"}] {
		given := with_fields(fields)
		result := deny with input as given
		count(result) > 0
	}
}

test_empty_declared_sets if {
	every field in ["gitattributes", "base_gitattributes"] {
		given := with_fields({field: "# no class declarations\n"})
		result := deny with input as given
		count(result) > 0
	}
}

test_empty_base_is_a_preparation_error if {
	given := with_fields({"base_gitattributes": ""})
	result := deny with input as given
	"preparation error: .gitattributes at \"comparison-base\" declares no class value" in result
}

test_exact_path_membership_not_only_triple_count if {
	given := with_fields({"attrs": ".gitattributes\u0000quality-class\u0000config\u0000.gitattributes\u0000quality-class\u0000config\u0000"})
	result := deny with input as given
	"preparation error: git check-attr omitted tracked path \"good.txt\"" in result
	extra := with_fields({"attrs": ".gitattributes\u0000quality-class\u0000config\u0000unlisted.txt\u0000quality-class\u0000text\u0000"})
	refused := deny with input as extra
	"preparation error: git check-attr answered for unlisted path \"unlisted.txt\"" in refused
}

test_wrong_attribute_name_is_a_preparation_error if {
	given := with_fields({"attrs": ".gitattributes\u0000other\u0000config\u0000good.txt\u0000quality-class\u0000text\u0000"})
	result := deny with input as given
	"preparation error: git check-attr record for \".gitattributes\" names attribute \"other\" instead of quality-class" in result
}

test_answer_order_does_not_change_membership if {
	given := with_fields({"attrs": "good.txt\u0000quality-class\u0000text\u0000.gitattributes\u0000quality-class\u0000config\u0000"})
	result := deny with input as given
	count(result) == 0
}

test_missing_keys_have_a_document_preparation_error if {
	every field in {"paths", "attrs", "nested", "gitattributes", "base_gitattributes", "base_ref"} {
		result := deny with input as object.remove(fixture, {field})
		"preparation error: expected one JSON document with string paths, attrs, nested, gitattributes, base_gitattributes and base_ref fields" in result
	}
}

test_incomplete_triples_have_a_count_preparation_error if {
	given := with_fields({"attrs": ".gitattributes\u0000quality-class\u0000config\u0000good.txt\u0000quality-class\u0000"})
	result := deny with input as given
	"preparation error: check-attr did not answer with one NUL triple per path" in result
}

# The census check gives the policy its one JSON document directly as input; the array that
# --combine would make ([{path, contents}]) is malformed input, refused as a preparation error.
test_wrapped_combine_array_is_refused if {
	result := deny with input as [{"path": "census.json", "contents": fixture}]
	"preparation error: expected one JSON document with string paths, attrs, nested, gitattributes, base_gitattributes and base_ref fields" in result
}
