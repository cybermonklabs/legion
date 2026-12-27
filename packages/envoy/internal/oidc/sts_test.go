package oidc

import (
	"strings"
	"testing"
)

func TestAnSTSRoleIsReadFromThePrincipalAndNeverTheSubject(t *testing.T) {
	t.Parallel()
	const role = "arn:aws:iam::111122223333:role/example-path/example-role"
	const another = "arn:aws:iam::111122223333:role/another-role"
	principal := func(value any) map[string]any {
		return map[string]any{"aws_account": "111122223333", "source_region": "us-east-1", "principal_id": value}
	}
	for _, c := range []struct {
		name    string
		subject string
		sts     any
		want    STSRole
	}{
		{name: "the role beside another subject", subject: "ada@example.com", sts: principal(role), want: role},
		{name: "another role than the subject's", subject: role, sts: principal(another), want: another},
		{name: "an assumed-role session of the subject's role", subject: role, sts: principal("arn:aws:sts::111122223333:assumed-role/example-role/example-session")},
		{name: "a number", subject: role, sts: principal(111122223333)},
		{name: "no principal_id", subject: role, sts: map[string]any{"aws_account": "111122223333"}},
		{name: "an STS claim of no object", subject: role, sts: role},
		{name: "no STS claim", subject: role},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims := map[string]any{"sub": c.subject}
			if c.sts != nil {
				claims["https://sts.amazonaws.com/"] = c.sts
			}
			got, err := ReadSTSRole(claims)
			if got != c.want || (err == nil) != (c.want != "") {
				t.Fatalf("ReadSTSRole = %q, %v; want %q, and an error where that is no role", got, err, c.want)
			}
		})
	}
}

func TestParseSTSRoleTakesAnIAMRolesARNAlone(t *testing.T) {
	t.Parallel()
	for _, role := range []string{
		"arn:aws:iam::111122223333:role/example-role",
		"arn:aws:iam::111122223333:role/a.path/deeper/Example_1+.@-",
		"arn:aws:iam::111122223333:role/" + strings.Repeat("a", 64),
	} {
		if got, err := ParseSTSRole(role); err != nil || string(got) != role {
			t.Errorf("ParseSTSRole(%q) = %q, %v; want that role", role, got, err)
		}
	}
	for _, text := range []string{
		"",
		"arn:aws-cn:iam::111122223333:role/example-role",
		"arn:aws:iam::1111:role/example-role",
		"arn:aws:iam::111122223333:user/example-user",
		"arn:aws:sts::111122223333:assumed-role/example-role/example-session",
		"arn:aws:iam::111122223333:role/",
		"arn:aws:iam::111122223333:role//example-role",
		"arn:aws:iam::111122223333:role/example=role",
		"arn:aws:iam::111122223333:role/example,role",
		"arn:aws:iam::111122223333:role/" + strings.Repeat("a", 65),
		"arn:aws:iam::111122223333:role/example-role\n",
		"x arn:aws:iam::111122223333:role/example-role",
	} {
		if got, err := ParseSTSRole(text); err == nil || got != "" {
			t.Errorf("ParseSTSRole(%q) = %q, %v; want no role and an error", text, got, err)
		}
	}
}
