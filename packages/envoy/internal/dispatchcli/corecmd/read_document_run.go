package corecmd

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/docref"
)

type artifactApproval = documents.ArtifactApprovalWithTree[issues.Actor, json.RawMessage, json.RawMessage]
type artifactAsk = documents.TextAskWithTrees[json.RawMessage]
type artifactBlock = documents.ArtifactBlock[json.RawMessage, json.RawMessage, json.RawMessage]
type artifactRow = documents.ArtifactV2[issues.Actor, artifactApproval, json.RawMessage, artifactAsk, artifactBlock]
type artifactRead = documents.ArtifactReadV2[issues.Actor, artifactApproval, json.RawMessage, artifactAsk, artifactBlock, documents.Version[issues.Actor]]
type artifactRef = documents.ArtifactReferenceV2[artifactRow, json.RawMessage]

type readNode struct {
	Kind      string     `json:"kind"`
	Ref       string     `json:"ref"`
	Parent    string     `json:"parent,omitempty"`
	MadeBy    string     `json:"made_by,omitempty"`
	MadeAt    *time.Time `json:"made_at,omitempty"`
	ChangedBy []string   `json:"changed_by,omitempty"`
	ChangedAt *time.Time `json:"changed_at,omitempty"`
}

type readFileOutput struct {
	Name    string `json:"name"`
	MIME    string `json:"mime"`
	Version int    `json:"version"`
	Path    string `json:"path,omitempty"`
	Content []byte `json:"content,omitempty"`
}

type documentReadOutput struct {
	Node         readNode          `json:"node"`
	Markdown     *string           `json:"markdown,omitempty"`
	File         *readFileOutput   `json:"file,omitempty"`
	Handoff      *string           `json:"handoff,omitempty"`
	Versions     int               `json:"versions"`
	Links        int               `json:"links"`
	ReferencedBy int               `json:"referenced_by"`
	References   []string          `json:"references,omitempty"`
	Token        *string           `json:"token,omitempty"`
	DeleteCount  *int64            `json:"delete_count,omitempty"`
	Version      *int              `json:"version,omitempty"`
	Approval     *artifactApproval `json:"approval,omitempty"`
	Asks         []artifactAsk     `json:"asks,omitempty"`
	Blocks       *[]artifactBlock  `json:"blocks,omitempty"`
	OpenThreads  []string          `json:"open_threads,omitempty"`
	SHA256       string            `json:"sha256,omitempty"`
}

func readDocument(ctx context.Context, x dispatchcli.Exec, target readTarget, options readOptions) error {
	parsed := target.doc
	id := parsed.ID
	if id == "" {
		resolved, err := docref.ResolveRef(ctx, x, parsed, options.asOf, docref.Steps{})
		if err != nil {
			return err
		}
		id = resolved.ID
	}
	target.version = readValue(parsed.Version)
	query := documents.ArtifactReadV2Query{AsOfQuery: dispatchwire.AsOfQuery{AsOf: options.asOf}, Include: []string{"text"}}
	if target.version > 0 {
		query.Version = &target.version
	}
	if options.blocks {
		query.Include = append(query.Include, "blocks")
	}
	path := map[string]string{"id": id}
	var record artifactRead
	_, err := x.Step(ctx, "read-artifact", dispatchcli.StepInput{Path: path, Query: query.Values()}, &record)
	if err != nil {
		return err
	}
	if record.ID != id || parsed.Issue != "" && parsed.Issue != readValue(record.IssueKey) || parsed.Project != "" && (record.IssueKey != nil || parsed.Project != record.Project) || parsed.Session != "" && parsed.Session != readValue(record.SessionID) {
		return readFailure("ARTIFACT_NOT_FOUND", "Dispatch did not return the requested artifact.")
	}
	out := documentReadOutput{Node: documentNode(record, target), Markdown: record.Markdown, Versions: record.VersionCount, Token: record.Token, DeleteCount: record.DeleteCount, Version: record.Version, Approval: record.Approval, Asks: record.Asks, Blocks: record.Blocks}
	if record.SelectedVersion != nil {
		out.Version = &record.SelectedVersion.Number
		out.SHA256 = readValue(record.SelectedVersion.SHA256)
	}
	for _, direction := range []string{"in", "out"} {
		total, refs, err := readArtifactReferences(ctx, x, path, direction, direction == options.direction)
		if err != nil {
			return err
		}
		out.References = append(out.References, refs...)
		if direction == "in" {
			out.ReferencedBy = total
		} else {
			out.Links = total
		}
	}
	if record.Kind == "file" || record.Kind == "image" || record.Markdown == nil && out.SHA256 != "" {
		if options.blocks {
			return readFailure("ARTIFACT_HAS_NO_BLOCKS", "This artifact stores bytes. Read it without --blocks.")
		}
		return readUploadedArtifact(ctx, x, record, options, out)
	}
	if record.Markdown == nil {
		return readFailure("ARTIFACT_TEXT_MISSING", "Dispatch did not return the document text.")
	}
	if out.SHA256 == "" {
		out.SHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(*record.Markdown)))
	}
	if options.asOf == "" && !record.Retired {
		out.OpenThreads, err = readOpenArtifactThreads(ctx, x, record)
		if err != nil {
			return err
		}
	}
	content := *record.Markdown
	if options.output == "-" {
		return printReadContent(x, []byte(content))
	}
	if options.output != "" {
		if err := saveReadOutput(options.output, []byte(content)); err != nil {
			return err
		}
		content = ""
	}
	var text strings.Builder
	if content != "" {
		text.WriteString(content)
		if !strings.HasSuffix(content, "\n") {
			text.WriteByte('\n')
		}
		text.WriteByte('\n')
	}
	if options.blocks && out.Blocks != nil {
		for _, block := range *out.Blocks {
			fmt.Fprintf(&text, "Block %s (%s)\n", block.ID, block.Type)
		}
	}
	text.WriteString(formatDocumentLines(out, record.Retired, options.blocks))
	return printReadDocument(x, out, text.String())
}

func readArtifactReferences(ctx context.Context, x dispatchcli.Exec, path map[string]string, direction string, whole bool) (int, []string, error) {
	limit := 1
	if whole {
		limit = 200
	}
	query := documents.ArtifactReferencesV2Query{PageQuery: dispatchwire.PageQuery{Limit: limit}, Direction: direction}
	var refs []string
	for {
		var page dispatchwire.Page[artifactRef]
		if _, err := x.Step(ctx, "list-artifact-reference", dispatchcli.StepInput{Path: path, Query: query.Values()}, &page); err != nil {
			return 0, nil, err
		}
		if !whole {
			return page.Total, nil, nil
		}
		for _, ref := range page.Items {
			refs = append(refs, artifactReferenceAddress(ref))
		}
		query.Offset += len(page.Items)
		if query.Offset >= page.Total {
			return page.Total, refs, nil
		}
		if len(page.Items) == 0 {
			return 0, nil, readFailure("REFERENCES_INCOMPLETE", "Dispatch returned an empty reference page before the reported total.")
		}
	}
}

func artifactReferenceAddress(ref artifactRef) string {
	if strings.HasPrefix(ref.RefKey, "dispatch://") {
		return ref.RefKey
	}
	if ref.Artifact != nil {
		return documentNode(artifactRead{ArtifactV2: *ref.Artifact}, readTarget{slug: ref.Artifact.Slug}).Ref
	}
	if strings.HasPrefix(ref.ToID, "dispatch://") {
		return ref.ToID
	}
	owner := readValue(ref.IssueKey)
	if owner == "" {
		owner = ref.Project
	}
	if ref.Kind == "issue" && owner != "" {
		return "dispatch://" + owner
	}
	if owner != "" && ref.ID != "" {
		return "dispatch://" + owner + "/" + ref.Kind + "/" + ref.ID
	}
	if ref.ToID != "" {
		return ref.ToID
	}
	return ref.ID
}

func documentNode(record artifactRead, target readTarget) readNode {
	owner := readValue(record.IssueKey)
	if owner == "" {
		owner = record.Project
	}
	if owner == "" {
		owner = target.owner
	}
	if record.SessionID != nil {
		owner = "agent/" + *record.SessionID
	} else if target.scope == "agent" {
		owner = "agent/" + target.owner
	}
	slug := record.Slug
	if slug == "" {
		slug = target.slug
	}
	ref := "dispatch://" + owner + "/artifact/" + slug
	if owner == "" {
		ref = "dispatch://artifact/" + record.ID
	}
	node := readNode{Kind: "artifact", Ref: ref, MadeBy: record.CreatedBy.ID, ChangedAt: record.LatestVersionAt}
	if owner != "" {
		node.Parent = "dispatch://" + owner
	}
	if !record.CreatedAt.IsZero() {
		node.MadeAt = &record.CreatedAt
	}
	if record.SelectedVersion != nil {
		for _, actor := range record.SelectedVersion.Authors {
			if actor.ID != "" {
				node.ChangedBy = append(node.ChangedBy, actor.ID)
			}
		}
		if !record.SelectedVersion.CreatedAt.IsZero() {
			node.ChangedAt = &record.SelectedVersion.CreatedAt
		}
	}
	return node
}

func readUploadedArtifact(ctx context.Context, x dispatchcli.Exec, record artifactRead, options readOptions, out documentReadOutput) error {
	version := record.LatestVersion
	if out.Version != nil {
		version = out.Version
	}
	if version == nil {
		return readFailure("VERSION_NOT_FOUND", "This file has no stored version.")
	}
	answer, err := x.Step(ctx, "read-version", dispatchcli.StepInput{Path: map[string]string{"id": record.ID, "number": strconv.Itoa(*version)}}, nil)
	if err != nil {
		return err
	}
	if out.SHA256 == "" {
		out.SHA256 = fmt.Sprintf("%x", sha256.Sum256(answer.Body))
	}
	mime := answer.Header.Get("Content-Type")
	if record.SelectedVersion != nil && record.SelectedVersion.MIME != nil {
		mime = *record.SelectedVersion.MIME
	}
	out.File = &readFileOutput{Name: record.Name, MIME: mime, Version: *version}
	content := string(answer.Body)
	if options.output == "-" {
		return printReadContent(x, answer.Body)
	}
	if options.output != "" {
		if err := saveReadOutput(options.output, answer.Body); err != nil {
			return err
		}
		out.File.Path = options.output
		content = ""
	} else if record.Kind == "image" || strings.HasPrefix(mime, "image/") {
		file, err := os.CreateTemp("", "dispatch-picture-*"+filepath.Ext(filepath.Base(record.Name)))
		if err != nil {
			return readFailure("OUTPUT_FAILED", err.Error())
		}
		if _, err = file.Write(answer.Body); err != nil {
			_ = file.Close()
			_ = os.Remove(file.Name())
			return readFailure("OUTPUT_FAILED", err.Error())
		}
		if err = file.Close(); err != nil {
			_ = os.Remove(file.Name())
			return readFailure("OUTPUT_FAILED", err.Error())
		}
		out.File.Path = file.Name()
		content = ""
	} else {
		out.File.Content = answer.Body
	}
	heading := fmt.Sprintf("File %s: %s, version %d, %d bytes.\n", record.Name, mime, *version, len(answer.Body))
	if out.File.Path != "" {
		heading += "Saved to " + out.File.Path + "\n"
	}
	text := heading + formatDocumentLines(out, record.Retired, false)
	if content != "" {
		text += "\n" + content
	}
	return printReadDocument(x, out, text)
}

func saveReadOutput(path string, body []byte) error {
	if err := os.WriteFile(path, body, 0600); err != nil {
		return readFailure("OUTPUT_FAILED", err.Error())
	}
	return nil
}

func printReadContent(x dispatchcli.Exec, body []byte) error {
	return x.Print(clikit.Bytes, body, string(body))
}

func printReadDocument(x dispatchcli.Exec, out documentReadOutput, text string) error {
	body, err := json.Marshal(out)
	if err != nil {
		return err
	}
	return x.Print(clikit.Composite, body, text)
}

func readValue[T any](value *T) T {
	if value != nil {
		return *value
	}
	var zero T
	return zero
}
