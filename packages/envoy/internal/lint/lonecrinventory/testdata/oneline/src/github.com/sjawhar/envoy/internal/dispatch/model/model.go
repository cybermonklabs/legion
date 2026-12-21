// Package model holds the actor a request body may name.
package model

type Actor struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}
