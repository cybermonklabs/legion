//go:build testhooks

package model

// AccessGroup is a named list of people, full or restricted members, that an access list can name:
// its one owner, the full member who made it or was given it, and its members, sorted and never null.
type AccessGroup struct {
	Name        string   `json:"name"`
	Owner       string   `json:"owner"`
	Members     []string `json:"members"`
	NotSignedIn []string `json:"not_signed_in"`
}

// MaxGroupsPerOwner is how many groups one owner holds at most: a write that would make, or give
// them, one more is refused (access.PutGroup).
const MaxGroupsPerOwner = 100
