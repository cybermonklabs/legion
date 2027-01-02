package artifactcmd

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/advice"
	"github.com/sjawhar/envoy/internal/dispatchcli/docref"
	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
	"github.com/sjawhar/envoy/internal/dispatchcli/subscribe"
	"github.com/sjawhar/envoy/internal/dispatchcli/wholelist"
)

var externalIssue = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+#[1-9][0-9]*$`)

type uploadArgs struct {
	Issue        *string                       `json:"issue,omitempty"`
	Project      *string                       `json:"project,omitempty"`
	Name         string                        `json:"name"`
	Path         *string                       `json:"path,omitempty"`
	Content      *string                       `json:"content,omitempty"`
	Force        *bool                         `json:"force,omitempty"`
	Precondition *documents.UploadPrecondition `json:"precondition,omitempty"`
	DeleteCount  *int64                        `json:"delete_count,omitempty"`
	Summary      *string                       `json:"summary,omitempty"`
}

func runUpload(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	args, err := parseUpload(x)
	if err != nil {
		return err
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	if x.DryRun() {
		body, err := json.MarshalIndent(args, "", "  ")
		if err != nil {
			return err
		}
		return x.Print(clikit.Resource, body, string(body))
	}
	force := args.Force != nil && *args.Force
	blank := args.Content == nil || strings.TrimSpace(*args.Content) == ""
	document := uploadIsDocument(args)
	var fileBytes []byte
	if args.Path != nil {
		if fileBytes, err = x.ReadFile("path", *args.Path, pathReadLimit); err != nil {
			return err
		}
		if document {
			if len(fileBytes) > markdownMaxBytes {
				return clikit.Failure(clikit.Problem{Code: "CAP_EXCEEDED", Detail: markdownTooLarge, Applied: clikit.AppliedNo})
			}
			if err := unstorableBytes("file", fileBytes); err != nil {
				return err
			}
		}
	}
	var sent *string
	var reordered []string
	switch {
	case args.Content != nil:
		check, err := storedTextCheck(ctx, x, args.Name, *args.Content, force)
		if err != nil {
			return err
		}
		sent, reordered = &check.sent, check.reordered
	case args.Path != nil && document:
		if err := storedFileCheck(ctx, x, fileBytes, force); err != nil {
			return err
		}
	}
	owner := uploadOwner{project: value(args.Project)}
	if owner.project == "" {
		owner.issue = value(args.Issue)
		if externalIssue.MatchString(owner.issue) {
			if owner.issue, err = docref.ResolveIssue(ctx, x, docref.Ref{External: owner.issue}, "", "resolve-issue"); err != nil {
				return err
			}
		}
	}
	var held *documents.ArtifactRow
	if force && args.DeleteCount == nil && document && (args.Path != nil || !blank) {
		if held, err = artifactUnderName(ctx, x, owner, args.Name); err != nil {
			return err
		}
	}
	deleteCount := args.DeleteCount
	if deleteCount == nil && held != nil && held.Kind == "doc" {
		deleteCount = liveDeleteCount(ctx, x, held.ID)
	}
	var form *dispatchcli.Multipart
	var input *documents.ArtifactUploadInput[*issues.Actor]
	if args.Path != nil {
		form = uploadForm(args, deleteCount, actor, fileBytes, document)
	} else {
		input = &documents.ArtifactUploadInput[*issues.Actor]{Name: args.Name, Summary: args.Summary, Precondition: args.Precondition, Actor: actor, DeleteCount: deleteCount, Content: sent}
	}
	var answer documents.ArtifactUploadAnswer
	step, path := "upload-issue-artifact", map[string]string{"key": owner.issue}
	if owner.project != "" {
		step, path = "upload-project-artifact", map[string]string{"key": owner.project}
	}
	ctx = context.WithValue(ctx, uploadCheckKey{}, &uploadCheck{
		owner:  owner,
		name:   args.Name,
		kind:   uploadKindOf(args, fileBytes),
		size:   len(fileBytes),
		capped: args.Path != nil && !document && len(fileBytes) > pictureUploadMax,
		named:  !force && (args.Path != nil || !blank),
	})
	var reply dispatchclient.Answer
	if form != nil {
		reply, err = x.Step(ctx, step, dispatchcli.StepInput{Path: path, Body: form}, &answer)
	} else {
		reply, err = x.Step(ctx, step, dispatchcli.StepInput{Path: path, Body: input}, &answer)
	}
	if err != nil {
		return err
	}
	return printUpload(ctx, x, args, owner, answer, reply.Body, reordered)
}

type uploadCheckKey struct{}

type uploadCheck struct {
	owner  uploadOwner
	name   string
	kind   string
	size   int
	capped bool
	named  bool
	ran    bool
	err    error
}

func guardUpload(ctx context.Context, x dispatchcli.Exec, _ dispatchcli.StepInput) error {
	check, ok := ctx.Value(uploadCheckKey{}).(*uploadCheck)
	if !ok {
		return clikit.Failure(clikit.Problem{Code: "GUARD_UNPREPARED", Detail: "dispatch artifact upload sent its upload without the state its guard checks.", Applied: clikit.AppliedNo})
	}
	if !check.ran {
		check.ran, check.err = true, check.run(ctx, x)
	}
	return check.err
}

func (c *uploadCheck) run(ctx context.Context, x dispatchcli.Exec) error {
	if c.capped {
		if err := fileCapRefusal(ctx, x, c.size); err != nil {
			return err
		}
	}
	if !c.named {
		return nil
	}
	held, err := artifactUnderName(ctx, x, c.owner, c.name)
	if err != nil || held == nil {
		return err
	}
	problem, err := nameExistsProblem(ctx, x, *held, c.owner.label(), c.kind)
	if err != nil {
		return err
	}
	return clikit.Usage(problem)
}

func parseUpload(x dispatchcli.Exec) (uploadArgs, error) {
	cmd := x.Command()
	var args uploadArgs
	args.Name, _ = stringFlag(cmd, "name")
	if issue, ok := stringFlag(cmd, "issue"); ok {
		args.Issue = &issue
	}
	if project, ok := stringFlag(cmd, "project"); ok {
		args.Project = &project
	}
	if args.Issue == nil && args.Project == nil {
		if issue := x.Getenv("LEGION_ISSUE"); issue != "" {
			args.Issue = &issue
		}
	}
	if path, ok := stringFlag(cmd, "path"); ok {
		args.Path = &path
	}
	if force, _ := cmd.Flags().GetBool("force"); force {
		args.Force = &force
	}
	if cmd.Flags().Changed("delete-count") {
		count, _ := cmd.Flags().GetInt64("delete-count")
		if count < 0 {
			return args, clikit.Usage("--delete-count must be 0 or more.")
		}
		args.DeleteCount = &count
	}
	inline, inlineSet := stringFlag(cmd, "content")
	file, fileSet := stringFlag(cmd, "content-file")
	if problem := uploadProblem(args, inlineSet || fileSet); problem != "" {
		return args, clikit.Usage(problem)
	}
	if inlineSet || fileSet {
		content, err := readContent(x, inline, file)
		if err != nil {
			return args, err
		}
		args.Content = &content
	}
	summary, summarySet := stringFlag(cmd, "summary")
	summaryFile, summaryFileSet := stringFlag(cmd, "summary-file")
	if summarySet || summaryFileSet {
		text, err := x.ReadText("summary", summary, summaryFile)
		if err != nil {
			return args, err
		}
		args.Summary = &text
	}
	precondition, preconditionSet := stringFlag(cmd, "precondition-json")
	preconditionFile, preconditionFileSet := stringFlag(cmd, "precondition-json-file")
	if preconditionSet || preconditionFileSet {
		text, err := x.ReadText("precondition-json", precondition, preconditionFile)
		if err != nil {
			return args, err
		}
		if args.Precondition, err = parseUploadPrecondition(text); err != nil {
			return args, err
		}
	}
	return args, nil
}

func uploadProblem(args uploadArgs, content bool) string {
	var broken []string
	if args.Name == "" || (args.Issue == nil) == (args.Project == nil) {
		broken = append(broken, artifactOwnerRule)
	}
	if args.Path != nil && content {
		broken = append(broken, artifactSourceRule)
	}
	if args.Path == nil && args.Name != "" && uploadTypeFrom(args.Name) == typeName {
		broken = append(broken, fmt.Sprintf("%s, and %s is not a Markdown name. Upload the file under the same name with %s; a document takes a name whose extension is .md or .markdown, or one with no extension.", documentIsMarkdown, jsQuote(args.Name), pathKeepsBytes))
	}
	return strings.Join(broken, " ")
}

func readContent(x dispatchcli.Exec, inline, file string) (string, error) {
	if file == "" && len(inline) > markdownMaxBytes {
		return "", clikit.Failure(clikit.Problem{Code: "CAP_EXCEEDED", Detail: markdownTooLarge, Applied: clikit.AppliedNo})
	}
	return dispatchcli.ReadTextValue("content", inline, file, func(flag, path string, _ int64) ([]byte, error) {
		body, err := x.ReadFile(flag, path, contentFileLimit)
		if err != nil {
			return nil, err
		}
		if len(body) > markdownMaxBytes {
			return nil, clikit.Failure(clikit.Problem{Code: "CAP_EXCEEDED", Detail: markdownTooLarge, Applied: clikit.AppliedNo})
		}
		return body, nil
	})
}

func parseUploadPrecondition(text string) (*documents.UploadPrecondition, error) {
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.DisallowUnknownFields()
	var precondition documents.UploadPrecondition
	if err := decoder.Decode(&precondition); err != nil || decoder.More() || precondition.Document == "" {
		return nil, clikit.Usage(`--precondition-json must be one JSON object {"document":"<token>"} whose document is the token that dispatch read prints.`)
	}
	return &precondition, nil
}

func value(ptr *string) string {
	if ptr == nil {
		return ""
	}
	return *ptr
}

func uploadIsDocument(args uploadArgs) bool {
	if args.Content != nil {
		return true
	}
	if args.Path == nil {
		return false
	}
	switch uploadTypeFrom(args.Name) {
	case typeMarkdown:
		return true
	case typeName:
		return false
	}
	lower := strings.ToLower(*args.Path)
	return strings.HasSuffix(lower, ".md") || strings.HasSuffix(lower, ".markdown")
}

func unstorableBytes(field string, body []byte) error {
	position := 1
	for at := 0; at < len(body); {
		r, width := decodeRune(body[at:])
		switch {
		case r == 0:
			return clikit.Failure(clikit.Problem{Code: "NUL_CHARACTER", Detail: fmt.Sprintf("%s holds a NUL character (U+0000) at character %d, which Dispatch cannot store", field, position), Applied: clikit.AppliedNo})
		case r < 0:
			return clikit.Failure(clikit.Problem{Code: "INVALID_UTF8", Detail: fmt.Sprintf("%s holds a byte that is not UTF-8 (0x%02X) at character %d, which Dispatch cannot store", field, body[at], position), Applied: clikit.AppliedNo})
		case r > 0xffff:
			position++
		}
		position++
		at += width
	}
	return nil
}

func decodeRune(b []byte) (rune, int) {
	r, width := utf8.DecodeRune(b)
	if r == utf8.RuneError && width == 1 {
		return -1, 1
	}
	return r, width
}

type uploadOwner struct {
	issue, project string
}

func (o uploadOwner) label() string {
	if o.project != "" {
		return "project " + o.project
	}
	return "issue " + o.issue
}

type roundTripFailure struct {
	refusal     error
	routeAbsent bool
	failure     string
	status      int
}

func roundTripResult(route, stored string, err error) (string, *roundTripFailure) {
	if err == nil {
		return stored, nil
	}
	var refusal *dispatchclient.Error
	status := 0
	if errors.As(err, &refusal) {
		status = refusal.Problem.Status
	}
	absent := status == 404 || status == 405
	if !absent && (status == 400 || status == 413 || status == 422) {
		return "", &roundTripFailure{refusal: err}
	}
	return "", &roundTripFailure{routeAbsent: absent, status: status, failure: fmt.Sprintf("%s failed with %s", route, strings.TrimSuffix(err.Error(), "."))}
}

type textCheck struct {
	sent      string
	reordered []string
}

func storedTextCheck(ctx context.Context, x dispatchcli.Exec, name, content string, force bool) (textCheck, error) {
	kept := textCheck{sent: content}
	if content == "" {
		return kept, nil
	}
	var trip documents.MarkdownRoundTrip
	_, err := x.Step(ctx, "round-trip-markdown", dispatchcli.StepInput{Body: &documents.MarkdownRoundTripInput{Markdown: content, NewDocument: !force}}, &trip)
	stored, failed := roundTripResult("POST /api/v2/markdown-round-trips", trip.Markdown, err)
	blank := strings.TrimSpace(content) == ""
	switch {
	case failed != nil && failed.refusal != nil:
		return kept, failed.refusal
	case failed != nil && (blank || failed.routeAbsent):
		return kept, nil
	case failed != nil:
		again := "Send the upload again once that call is answered."
		if failed.status == 401 || failed.status == 403 {
			again = "Dispatch refused this session's credential, so each upload is refused until that credential changes."
		}
		return kept, clikit.Failure(clikit.Problem{Code: "STORED_TEXT_UNKNOWN", Applied: clikit.AppliedNo,
			Detail: fmt.Sprintf("Dispatch could not say how it would store this text, so nothing was uploaded: %s. %s", failed.failure, again)})
	case blank:
		return kept, nil
	}
	upload := storedUpload(content, stored, name)
	if upload.refusal != "" {
		return kept, clikit.Usage(upload.refusal)
	}
	return textCheck{sent: upload.sent, reordered: upload.reordered}, nil
}

func storedFileCheck(ctx context.Context, x dispatchcli.Exec, body []byte, force bool) error {
	var trip documents.MarkdownRoundTrip
	_, err := x.Step(ctx, "round-trip-file", dispatchcli.StepInput{Body: &documents.FileRoundTripInput{File: base64.StdEncoding.EncodeToString(body), NewDocument: !force}}, &trip)
	_, failed := roundTripResult("POST /api/v2/markdown-file-round-trips", trip.Markdown, err)
	if failed != nil && failed.refusal != nil {
		return failed.refusal
	}
	return nil
}

func fileCapRefusal(ctx context.Context, x dispatchcli.Exec, size int) error {
	var limits documents.LimitSet
	if _, err := x.Step(ctx, "read-limit-set", dispatchcli.StepInput{}, &limits); err != nil || int64(size) <= limits.FileBytes {
		return nil
	}
	return clikit.Failure(clikit.Problem{Code: "CAP_EXCEEDED", Detail: limits.FileTooLarge, Applied: clikit.AppliedNo})
}

func artifactUnderName(ctx context.Context, x dispatchcli.Exec, owner uploadOwner, name string) (*documents.ArtifactRow, error) {
	written := uploadStoredName(name)
	step, path, query := "list-issue-artifact", map[string]string{"key": owner.issue}, documents.LookupQuery{}
	if owner.project != "" {
		step, path = "list-project-artifact", map[string]string{"key": owner.project}
		query.Issue, query.Reference = "none", written
	}
	rows, err := wholelist.Read(ctx, func(ctx context.Context, limit, offset int) (wholelist.Page[documents.ArtifactRow], error) {
		query.Limit, query.Offset = limit, offset
		var page wholelist.Page[documents.ArtifactRow]
		_, err := x.Step(ctx, step, dispatchcli.StepInput{Path: path, Query: query.Values()}, &page)
		return page, err
	}, func(row documents.ArtifactRow) string { return row.ID }, wholelist.KeptChanging)
	if err != nil {
		return nil, err
	}
	for _, match := range []func(documents.ArtifactRow) bool{
		func(row documents.ArtifactRow) bool { return row.Slug == written },
		func(row documents.ArtifactRow) bool { return row.Name == written },
	} {
		for i := range rows {
			if match(rows[i]) {
				return &rows[i], nil
			}
		}
	}
	return nil, nil
}

func uploadKindOf(args uploadArgs, fileBytes []byte) string {
	if args.Path == nil || uploadIsDocument(args) {
		return "doc"
	}
	if sniffPicture(fileBytes) {
		return "image"
	}
	return "file"
}

func sniffPicture(b []byte) bool {
	at := func(offset int, want ...byte) bool {
		return len(b) >= offset+len(want) && bytes.Equal(b[offset:offset+len(want)], want)
	}
	return at(0, 0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a) || at(0, 0xff, 0xd8, 0xff) ||
		at(0, 0x47, 0x49, 0x46, 0x38) && len(b) > 5 && (b[4] == 0x37 || b[4] == 0x39) && b[5] == 0x61 ||
		at(0, 0x52, 0x49, 0x46, 0x46) && at(8, 0x57, 0x45, 0x42, 0x50, 0x56, 0x50)
}

func kindWord(kind string) string {
	switch kind {
	case "doc":
		return "document"
	case "file":
		return "file"
	case "image":
		return "picture"
	}
	return kind
}

func actorText(actor documents.ArtifactActor) string {
	if actor.Kind == "session" && actor.Service != "" {
		return fmt.Sprintf("%s %s (as %s)", actor.Kind, actor.ID, actor.Service)
	}
	return actor.Kind + " " + actor.ID
}

const artifactNameExistsRule = `Use dispatch artifact edit to edit an existing document. To replace it with a CLI upload, use --force and the token from dispatch read: --precondition-json '{"document":"sha256:…"}'.`

func fileNameExistsRule(kind string, statesToken bool) string {
	what := kindWord(kind)
	head := "Uploading under this name replaces the existing " + what + " with a new version."
	if !statesToken {
		return head + " This version has no token. Read it again with dispatch read, then use --force alone if it still has no token."
	}
	return fmt.Sprintf(`%s Use --force and pass the token from your own dispatch read in --precondition-json '{"document":"<token>"}'. On PRECONDITION_FAILED, read the %s again before replacing it.`, head, what)
}

func nameExistsProblem(ctx context.Context, x dispatchcli.Exec, held documents.ArtifactRow, owner, upload string) (string, error) {
	var newest *documents.ArtifactVersionRow
	if held.LatestVersion != nil {
		var read documents.ArtifactVersionRead
		query := documents.ArtifactReadV2Query{Version: held.LatestVersion}.Values()
		if _, err := x.Step(ctx, "read-artifact", dispatchcli.StepInput{Path: map[string]string{"id": held.ID}, Query: query}, &read); err != nil {
			return "", err
		}
		held.CreatedBy, newest = read.CreatedBy, read.SelectedVersion
	}
	var rule string
	switch {
	case upload == "doc" && held.Kind != "doc" && held.IssueKey != nil && *held.IssueKey != "" && (held.Slug == "plan-md" || held.Slug == "verification-md"):
		what := "file"
		if held.Kind == "image" {
			what = "picture"
		}
		rule = fmt.Sprintf("An upload under the name of a %[1]s the owner already holds is refused. This one is Markdown, and the %[1]s's slug, %[2]s, is that of one of the documents an issue holds beside its spec (its plan or Verification document), so Dispatch takes the upload as the %[1]s's next version and makes the %[1]s that document, over the bytes it holds. To write that version, send the upload again with force (--force) alone: no document stands under the name yet, so Dispatch refuses a token on this upload 409 PRECONDITION_FAILED.", what, held.Slug)
	case upload != held.Kind:
		rule = fmt.Sprintf("Choose another name. The name holds a %s and this upload is a %s.", kindWord(held.Kind), kindWord(upload))
	case held.Kind == "doc":
		rule = artifactNameExistsRule
	default:
		rule = fileNameExistsRule(held.Kind, newest != nil && newest.Token != nil)
	}
	if newest == nil {
		return fmt.Sprintf("%s already holds %s (slug %s, kind %s), which has no version yet and which %s created. %s", owner, held.Name, held.Slug, held.Kind, actorText(held.CreatedBy), rule), nil
	}
	wrote := actorText(held.CreatedBy)
	if len(newest.Authors) > 0 {
		names := make([]string, len(newest.Authors))
		for i, author := range newest.Authors {
			names[i] = actorText(author)
		}
		wrote = strings.Join(names, " and ")
	}
	return fmt.Sprintf("%s already holds %s (slug %s, kind %s) at version %d, which %s wrote. %s", owner, held.Name, held.Slug, held.Kind, newest.Number, wrote, rule), nil
}

func liveDeleteCount(ctx context.Context, x dispatchcli.Exec, id string) *int64 {
	var text documents.LiveTextCount
	query := documents.ArtifactReadV2Query{Include: []string{"text"}}.Values()
	if _, err := x.Step(ctx, "read-artifact-text", dispatchcli.StepInput{Path: map[string]string{"id": id}, Query: query}, &text); err != nil {
		return nil
	}
	return text.DeleteCount
}

func uploadForm(args uploadArgs, deleteCount *int64, actor *issues.Actor, body []byte, document bool) *dispatchcli.Multipart {
	form := &dispatchcli.Multipart{Fields: []dispatchcli.FormField{{Name: "name", Value: args.Name}}}
	if args.Summary != nil {
		form.Fields = append(form.Fields, dispatchcli.FormField{Name: "summary", Value: *args.Summary})
	}
	if args.Precondition != nil {
		encoded, _ := json.Marshal(args.Precondition)
		form.Fields = append(form.Fields, dispatchcli.FormField{Name: "precondition", Value: string(encoded)})
	}
	if deleteCount != nil {
		form.Fields = append(form.Fields, dispatchcli.FormField{Name: "delete_count", Value: strconv.FormatInt(*deleteCount, 10)})
	}
	encoded, _ := json.Marshal(actor)
	form.Fields = append(form.Fields, dispatchcli.FormField{Name: "actor", Value: string(encoded)})
	form.Files = []dispatchcli.FormFile{{Field: "file", Name: args.Name, ContentType: uploadContentType(args, document), Body: body}}
	return form
}

func uploadContentType(args uploadArgs, document bool) string {
	if document {
		return "text/markdown"
	}
	extension, ok := uploadExtensionOf(args.Name)
	if !ok {
		path := *args.Path
		if dot := strings.LastIndexByte(path, '.'); dot >= 0 && !strings.ContainsRune(path[dot:], '/') {
			extension, ok = path[dot+1:], true
		}
	}
	kind := ""
	if ok {
		kind = mime.TypeByExtension("." + strings.ToLower(extension))
	}
	base, _, _ := strings.Cut(kind, ";")
	if kind == "" || strings.EqualFold(strings.TrimSpace(base), "text/markdown") {
		return "application/octet-stream"
	}
	return kind
}

var storedKindWords = map[string]string{"doc": "a document", "file": "a file", "image": "a picture"}

func printUpload(ctx context.Context, x dispatchcli.Exec, args uploadArgs, owner uploadOwner, answer documents.ArtifactUploadAnswer, raw []byte, reordered []string) error {
	artifact := answer.Artifact
	ownerKey, label := owner.issue, owner.issue
	if owner.project != "" {
		ownerKey, label = owner.project, owner.project+"/"+artifact.Slug
	}
	ref := "dispatch://" + ownerKey + "/artifact/" + artifact.Slug
	var head string
	if args.Path == nil && args.Content == nil {
		head = fmt.Sprintf("Made %s as an empty document (artifact slug %s; %s). Write in it with dispatch artifact edit.%s", artifact.Name, artifact.Slug, ref, notSubscribed(ctx, x, owner, artifact))
	} else {
		head = fmt.Sprintf("Uploaded %s as version %d, %s (kind %s; artifact slug %s; %s)%s", artifact.Name, answer.Version.Number, storedKindWords[artifact.Kind], artifact.Kind, artifact.Slug, ref, notSubscribed(ctx, x, owner, artifact))
	}
	x.Written(head)
	var writeAdvice *advice.Advice
	if len(answer.Advice) > 0 && string(answer.Advice) != "null" {
		writeAdvice = new(advice.Advice)
		if err := json.Unmarshal(answer.Advice, writeAdvice); err != nil {
			writeAdvice = nil
		}
	}
	lines := append([]string{head}, reordered...)
	lines = append(lines, advice.Lines(uploadTool, label, writeAdvice, advice.Options{
		PrimarySpec: artifact.Primary || artifact.Name == "spec.md",
		Plan:        artifact.Role == "plan" || artifact.Role == "" && artifact.IssueKey != nil && artifact.Slug == "plan-md",
	})...)
	details := map[string]any{"artifact": artifact.ID, "version": answer.Version.Number}
	if owner.project != "" {
		details["project"], details["document"] = artifact.Project, artifact.Project+"/"+artifact.Slug
	} else {
		details["issue"] = owner.issue
	}
	if writeAdvice != nil {
		details["advice"] = answer.Advice
	}
	body, err := json.Marshal(details)
	if err != nil {
		return err
	}
	return x.Print(clikit.Resource, body, recipients.Append(strings.Join(lines, "\n"), raw))
}

func notSubscribed(ctx context.Context, x dispatchcli.Exec, owner uploadOwner, artifact documents.ArtifactRow) string {
	if owner.project != "" {
		return subscribe.NotSubscribed(ctx, x, subscribe.DocumentTopic(owner.project, artifact.Slug))
	}
	return subscribe.NotSubscribed(ctx, x, subscribe.IssueTopic(owner.issue))
}
