package store

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

func genericRequestPolicies(predicate string) []RowSecurityPolicy {
	return []RowSecurityPolicy{
		{
			Name:       RowSecurityPolicyName,
			Command:    "ALL",
			Permissive: true,
			Roles:      []string{"dispatch_app"},
			Using:      predicate,
			WithCheck:  predicate,
		},
		{
			Name:       "dispatch_other_roles",
			Command:    "ALL",
			Permissive: true,
			Roles:      []string{"public"},
			Using:      "not (select public.dispatch_request_role())",
		},
	}
}

func rowSecurityPoliciesSQL(relation pgx.Identifier, policies []RowSecurityPolicy) (string, error) {
	if len(relation) < 1 || len(relation) > 2 {
		return "", fmt.Errorf("row security: supply a table identifier with an optional schema")
	}
	for _, name := range relation {
		if !rowSecurityPolicyIdentifierValid(name) {
			return "", fmt.Errorf("row security: invalid relation identifier %q", name)
		}
	}
	seen := make(map[string]bool, len(policies))
	for _, policy := range policies {
		if !rowSecurityPolicyIdentifierValid(policy.Name) || seen[policy.Name] {
			return "", fmt.Errorf("row security: invalid or repeated policy name %q", policy.Name)
		}
		seen[policy.Name] = true
		switch policy.Command {
		case "ALL", "UPDATE":
		case "SELECT", "DELETE":
			if policy.WithCheck != "" {
				return "", fmt.Errorf("row security: %s policy %q cannot have WITH CHECK", policy.Command, policy.Name)
			}
		case "INSERT":
			if policy.Using != "" {
				return "", fmt.Errorf("row security: INSERT policy %q cannot have USING", policy.Name)
			}
		default:
			return "", fmt.Errorf("row security: policy %q has unsupported command %q", policy.Name, policy.Command)
		}
		if len(policy.Roles) == 0 {
			return "", fmt.Errorf("row security: policy %q has no roles", policy.Name)
		}
		for _, role := range policy.Roles {
			if !rowSecurityPolicyIdentifierValid(role) {
				return "", fmt.Errorf("row security: policy %q has invalid role %q", policy.Name, role)
			}
		}
		for _, expression := range []string{policy.Using, policy.WithCheck} {
			if expression != "" && (strings.TrimSpace(expression) == "" || !utf8.ValidString(expression) || strings.ContainsRune(expression, 0)) {
				return "", fmt.Errorf("row security: policy %q has an invalid predicate", policy.Name)
			}
		}
	}
	name := relation.Sanitize()
	var sql strings.Builder
	fmt.Fprintf(&sql, "alter table only %s enable row level security;\n", name)
	for _, policy := range policies {
		policyName := pgx.Identifier{policy.Name}.Sanitize()
		if policy.Name == RowSecurityPolicyName || policy.Name == "dispatch_other_roles" {
			policyName = policy.Name
		}
		fmt.Fprintf(&sql, "create policy %s on %s", policyName, name)
		if !policy.Permissive {
			sql.WriteString(" as restrictive")
		}
		if policy.Command != "ALL" {
			fmt.Fprintf(&sql, " for %s", policy.Command)
		}
		if len(policy.Roles) != 1 || policy.Roles[0] != "public" {
			sql.WriteString(" to ")
			for index, role := range policy.Roles {
				if index != 0 {
					sql.WriteString(", ")
				}
				if role == "dispatch_app" || role == "public" {
					sql.WriteString(role)
				} else {
					sql.WriteString(pgx.Identifier{role}.Sanitize())
				}
			}
		}
		if policy.Using != "" {
			fmt.Fprintf(&sql, " using (%s)", policy.Using)
		}
		if policy.WithCheck != "" {
			fmt.Fprintf(&sql, " with check (%s)", policy.WithCheck)
		}
		sql.WriteString(";\n")
	}
	return sql.String(), nil
}

const pgMaxIdentifierBytes = 63

func rowSecurityPolicyIdentifierValid(name string) bool {
	return name != "" && len(name) <= pgMaxIdentifierBytes && utf8.ValidString(name) && !strings.ContainsRune(name, 0)
}
