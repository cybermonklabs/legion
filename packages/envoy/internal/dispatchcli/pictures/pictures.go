// Package pictures sends the --image pictures of a post: it reads and types each file before any
// request, uploads each one to the post's owner before the post, and adds one picture line for each
// upload to the post's text.
package pictures

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/pflag"
)

// Flag is the name of the repeatable flag that names the pictures of a post.
const Flag = "image"

// MaxBytes is the most one Dispatch upload takes, 25 MiB: files.MaxObjectSize of the server.
const MaxBytes = 25 * 1024 * 1024

// Picture is one --image file, read and typed by its bytes.
type Picture struct {
	Path        string
	Name        string
	ContentType string
	Body        []byte
}

// Owner is where the pictures of a post are uploaded: the upload step, its path parameter and the
// owner part of each picture's dispatch:// address.
type Owner struct {
	step    string
	param   string
	key     string
	address string
}

// Issue is the owner of a post on the issue key.
func Issue(key string) Owner {
	return Owner{step: "upload-issue-image", param: "key", key: key, address: key}
}

// Project is the owner of a post on a document of the project key.
func Project(key string) Owner {
	return Owner{step: "upload-project-image", param: "key", key: key, address: key}
}

// Agent is the owner of a post in the conversation of the agent session.
func Agent(session string) Owner {
	return Owner{step: "upload-agent-image", param: "session_id", key: session, address: "agent/" + session}
}

// Read reads each value of --image through Exec.ReadFile with the upload bound and types it by its
// bytes, before any request. It skips an empty value, and refuses with exit 2, in one refusal, each
// file that cannot be read, is over MaxBytes or is not a PNG, JPEG, GIF or WebP picture.
func Read(x dispatchcli.Exec) ([]Picture, error) {
	paths := flagValues(x)
	var pictures []Picture
	var problems []string
	for _, path := range paths {
		if path == "" {
			continue
		}
		body, err := x.ReadFile(Flag, path, MaxBytes)
		if err != nil {
			var refusal *clikit.CommandError
			if !errors.As(err, &refusal) || refusal.Exit != clikit.BadUsage {
				return nil, err
			}
			problems = append(problems, refusal.Problem.Problems...)
			continue
		}
		contentType := sniff(body)
		if contentType == "" {
			problems = append(problems, fmt.Sprintf("--%s: %s is not a PNG, JPEG, GIF or WebP picture (judged by its bytes, not its name)", Flag, path))
			continue
		}
		pictures = append(pictures, Picture{Path: path, Name: filepath.Base(path), ContentType: contentType, Body: body})
	}
	if len(problems) > 0 {
		return nil, clikit.Usage(problems...)
	}
	return pictures, nil
}

func sniff(body []byte) string {
	at := func(offset int, want ...byte) bool {
		return len(body) >= offset+len(want) && bytes.Equal(body[offset:offset+len(want)], want)
	}
	switch {
	case at(0, 0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a):
		return "image/png"
	case at(0, 0xff, 0xd8, 0xff):
		return "image/jpeg"
	case at(0, 0x47, 0x49, 0x46, 0x38) && (at(4, 0x37) || at(4, 0x39)) && at(5, 0x61):
		return "image/gif"
	case at(0, 0x52, 0x49, 0x46, 0x46) && at(8, 0x57, 0x45, 0x42, 0x50, 0x56, 0x50):
		return "image/webp"
	}
	return ""
}

// Post uploads each picture to owner in order, one step call for each, and returns text with one
// picture line for each upload after a blank line. It returns text unchanged when there is no
// picture. An upload that fails stops the call before the post: the Dispatch error keeps its code
// and outcome, and its detail names the picture, whether it was uploaded, and the pictures uploaded
// before it.
func Post(ctx context.Context, x dispatchcli.Exec, text string, pictures []Picture, owner Owner, actor *issues.Actor) (string, error) {
	if len(pictures) == 0 {
		return text, nil
	}
	var actorField []dispatchcli.FormField
	if actor != nil {
		encoded, err := json.Marshal(actor)
		if err != nil {
			return "", err
		}
		actorField = []dispatchcli.FormField{{Name: "actor", Value: string(encoded)}}
	}
	var lines, addresses []string
	for _, picture := range pictures {
		form := &dispatchcli.Multipart{
			Fields: append([]dispatchcli.FormField{{Name: "name", Value: picture.Name}}, actorField...),
			Files:  []dispatchcli.FormFile{{Field: "file", Name: picture.Name, ContentType: picture.ContentType, Body: picture.Body}},
		}
		var uploaded documents.PictureUpload
		if _, err := x.Step(ctx, owner.step, dispatchcli.StepInput{Path: map[string]string{owner.param: owner.key}, Body: form}, &uploaded); err != nil {
			return "", uploadFailure(err, picture, addresses)
		}
		address := fmt.Sprintf("dispatch://%s/artifact/%s@v%d", owner.address, uploaded.Artifact.Slug, uploaded.Version.Number)
		addresses = append(addresses, address)
		lines = append(lines, "!["+caption(picture.Name)+"]("+address+")")
	}
	head := strings.TrimRightFunc(text, jsSpace)
	if head == "" {
		return strings.Join(lines, "\n"), nil
	}
	return head + "\n\n" + strings.Join(lines, "\n"), nil
}

func uploadFailure(err error, picture Picture, earlier []string) error {
	var remote *dispatchclient.Error
	if !errors.As(err, &remote) {
		return err
	}
	said := strings.TrimSuffix(remote.Problem.Detail, ".")
	if said == "" {
		said = strings.TrimSuffix(remote.Problem.Error, ".")
	}
	before := ""
	if len(earlier) > 0 {
		before = "; the pictures before it are uploaded (" + strings.Join(earlier, ", ") + ")"
	}
	var detail string
	switch remote.Outcome {
	case dispatchclient.AnswerLost:
		detail = fmt.Sprintf("--%s: %s was uploaded: %s. That was a picture uploaded before this call's own write, so nothing else was written: run the call again, which uploads it as its next version. Nothing was posted%s.", Flag, picture.Path, said, before)
	case dispatchclient.NotApplied, dispatchclient.Conflict:
		detail = fmt.Sprintf("--%s: %s was not uploaded: %s. Nothing was posted%s.", Flag, picture.Path, said, before)
	default:
		detail = fmt.Sprintf("--%s: %s may or may not have been uploaded: %s. Nothing was posted%s: check whether the picture was uploaded before you run the call again, which uploads it again.", Flag, picture.Path, said, before)
	}
	failure := *remote
	failure.Problem.Detail = detail
	return &failure
}

func caption(name string) string {
	var out strings.Builder
	space := false
	for _, r := range name {
		if jsSpace(r) {
			space = true
			continue
		}
		if space {
			out.WriteByte(' ')
			space = false
		}
		if r == '\\' || r == '[' || r == ']' || r == '`' {
			out.WriteByte('\\')
		}
		out.WriteRune(r)
	}
	if space {
		out.WriteByte(' ')
	}
	return out.String()
}

func jsSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

func flagValues(x dispatchcli.Exec) []string {
	flag := x.Command().Flags().Lookup(Flag)
	if flag == nil {
		return nil
	}
	if values, ok := flag.Value.(pflag.SliceValue); ok {
		return values.GetSlice()
	}
	return nil
}
