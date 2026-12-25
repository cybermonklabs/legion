package text

import "strings"

const (
	ArtifactRoleVerification = "verification"
	ArtifactRolePlan         = "plan"
)

var ArtifactRoles = []string{ArtifactRoleVerification, ArtifactRolePlan}

func ArtifactSlug(name string) string {
	var slug strings.Builder
	previousDash := false
	for _, r := range strings.ToLower(name) {
		// Slug readers accept only ASCII [a-z0-9]+(-[a-z0-9]+)*; retaining another letter
		// would store a reference that no reader could resolve.
		if ('a' <= r && r <= 'z') || ('0' <= r && r <= '9') {
			slug.WriteRune(r)
			previousDash = false
			continue
		}
		if slug.Len() > 0 && !previousDash {
			slug.WriteByte('-')
			previousDash = true
		}
	}
	result := strings.Trim(slug.String(), "-")
	if result == "" {
		return "artifact"
	}
	return result
}

var RoleDocumentSlugs = map[string]string{
	ArtifactRoleVerification: "verification-md",
	ArtifactRolePlan:         "plan-md",
}

func RoleOfDocumentSlug(slug string) string {
	for role, named := range RoleDocumentSlugs {
		if named == slug {
			return role
		}
	}
	return ""
}
