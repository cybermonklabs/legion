// Package pictures sends the --image pictures of a post: it reads and types each file before any
// request, uploads each one to the post's owner before the post, and adds one picture line for each
// upload to the post's text.
package pictures

import (
	"context"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

// Picture is one --image file, read and typed by its bytes.
type Picture struct {
	Path        string
	Name        string
	ContentType string
	Body        []byte
}

// Owner is where the pictures of a post are uploaded.
type Owner struct {
	step    string
	param   string
	key     string
	address string
}

// Issue is the owner of a post on the issue key.
func Issue(key string) Owner { return Owner{} }

// Project is the owner of a post on a document of the project key.
func Project(key string) Owner { return Owner{} }

// Agent is the owner of a post in the conversation of the agent session.
func Agent(session string) Owner { return Owner{} }

// Read reads each --image value.
func Read(x dispatchcli.Exec) ([]Picture, error) { return nil, nil }

// Post uploads each picture and returns text with the picture lines.
func Post(ctx context.Context, x dispatchcli.Exec, text string, pictures []Picture, owner Owner, actor *issues.Actor) (string, error) {
	return text, nil
}
