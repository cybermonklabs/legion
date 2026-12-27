package oidc

import (
	"errors"
	"fmt"
	"regexp"
)

// STSRole is the ARN of an IAM role, arn:aws:iam::<account id>:role/<path/><name>, its path and
// name of letters, digits and +.@_- alone. It is never the ARN of a session of that role.
type STSRole string

const stsClaim = "https://sts.amazonaws.com/"

var stsRolePattern = regexp.MustCompile(`^arn:aws:iam::[0-9]{12}:role/(?:[A-Za-z0-9+.@_-]+/)*[A-Za-z0-9+.@_-]{1,64}$`)

var errSTSRole = errors.New("oidc: not an IAM role's ARN")

// ParseSTSRole reads text as an STSRole and refuses every other form.
func ParseSTSRole(text string) (STSRole, error) {
	if !stsRolePattern.MatchString(text) {
		return "", errSTSRole
	}
	return STSRole(text), nil
}

// ReadSTSRole reads the IAM role that an STS web identity token names: the principal_id of its
// https://sts.amazonaws.com/ claim, whatever its sub holds. It verifies nothing: claims are those
// a Verifier of the AWS account's STS issuer decoded from a token it verified.
func ReadSTSRole(claims map[string]any) (STSRole, error) {
	sts, _ := claims[stsClaim].(map[string]any)
	principal, _ := sts["principal_id"].(string)
	role, err := ParseSTSRole(principal)
	if err != nil {
		return "", fmt.Errorf("oidc: the principal_id of the token's %s claim: %w", stsClaim, err)
	}
	return role, nil
}
