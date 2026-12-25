package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/text"
	"golang.org/x/net/html"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	repairMarkdownMaxBytes = 256 << 10
	repairPRNumberMax      = 1<<53 - 1
	repairRepository       = `[A-Za-z0-9-]{1,39}/[A-Za-z0-9_.-]{1,100}`
)

var (
	repairMarkdown   = goldmark.New(goldmark.WithExtensions(extension.GFM, extension.Footnote))
	repairRepoName   = regexp.MustCompile(`^` + repairRepository + `$`)
	repairLinePrefix = regexp.MustCompile(`(?m)^(?:Reverts|Fixes|Repairs)[ \t]`)
	repairRevertLine = regexp.MustCompile(`^Reverts[ \t]+(` + repairRepository + `)?#([1-9][0-9]*)$`)
	repairFixLine    = regexp.MustCompile(`^(?:Fixes|Repairs)[ \t]+https://github\.com/(` + repairRepository + `)/pull/([1-9][0-9]*)$`)
)

type repairDeclaration struct {
	kind   string
	number int64
}

type repairRepo struct {
	FullName string `json:"full_name"`
}

type repairDelivery struct {
	Number      int64      `json:"number"`
	Repository  repairRepo `json:"repository"`
	PullRequest struct {
		Number      int64     `json:"number"`
		Merged      bool      `json:"merged"`
		MergedAt    time.Time `json:"merged_at"`
		MergeCommit string    `json:"merge_commit_sha"`
		State       string    `json:"state"`
		Base        struct {
			Repo repairRepo `json:"repo"`
		} `json:"base"`
		Body string `json:"body"`
	} `json:"pull_request"`
}

func githubRepairFromDelivery(event string, payload map[string]any, raw []byte) repairDeclaration {
	pr, _ := payload["pull_request"].(map[string]any)
	body, _ := pr["body"].(string)
	if event != "pull_request" || payload["action"] != "closed" || pr["merged"] != true || len(body) == 0 || len(body) > repairMarkdownMaxBytes {
		return repairDeclaration{}
	}
	var delivery repairDelivery
	if err := jsonv2.Unmarshal(raw, &delivery); err != nil {
		return repairDeclaration{}
	}
	pull := delivery.PullRequest
	repo := delivery.Repository.FullName
	if !pull.Merged || pull.State != "closed" || pull.MergedAt.IsZero() ||
		!commitid.Valid(pull.MergeCommit) || commitid.Zero(pull.MergeCommit) ||
		pull.Number < 1 || pull.Number > repairPRNumberMax || pull.Number != delivery.Number ||
		!repairRepoName.MatchString(repo) || !repairRepoName.MatchString(pull.Base.Repo.FullName) ||
		!strings.EqualFold(repo, pull.Base.Repo.FullName) {
		return repairDeclaration{}
	}
	return readRepairDeclaration(pull.Body, repo, pull.Number)
}

func readRepairDeclaration(body, repo string, currentPR int64) repairDeclaration {
	source := []byte(strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n"))
	if !repairLinePrefix.Match(source) {
		return repairDeclaration{}
	}
	doc := repairMarkdown.Parser().Parse(text.NewReader(source))
	var found repairDeclaration
	_ = ast.Walk(doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := node.(type) {
		case *ast.HTMLBlock:
			raw := node.Lines().Value(source)
			if node.HasClosure() {
				raw = append(raw, node.ClosureLine.Value(source)...)
			}
			if !selfContainedRepairHTML(raw) {
				found = repairDeclaration{}
				return ast.WalkStop, nil
			}
		case *ast.RawHTML:
			if !selfContainedRepairHTML(node.Segments.Value(source)) {
				found = repairDeclaration{}
				return ast.WalkStop, nil
			}
		case *ast.Paragraph, *ast.TextBlock:
			if !repairParagraphVisible(node) {
				return ast.WalkContinue, nil
			}
			unparsedComment := false
			for child := node.FirstChild(); child != nil; child = child.NextSibling() {
				plain, ok := child.(*ast.Text)
				if !ok || plain.IsRaw() {
					continue
				}
				if bytes.Contains(plain.Value(source), []byte("<!--")) {
					unparsedComment = true
				}
				candidate := repairOnSourceLine(source, plain, repo, currentPR)
				if candidate.number == 0 {
					continue
				}
				if unparsedComment || found.number != 0 {
					found = repairDeclaration{}
					return ast.WalkStop, nil
				}
				found = candidate
			}
		}
		return ast.WalkContinue, nil
	})
	return found
}

func repairParagraphVisible(node ast.Node) bool {
	for parent := node.Parent(); parent != nil; parent = parent.Parent() {
		switch parent.Kind() {
		case ast.KindDocument, ast.KindList, ast.KindListItem:
		default:
			return false
		}
	}
	return true
}

func repairOnSourceLine(source []byte, node *ast.Text, repo string, currentPR int64) repairDeclaration {
	segment := node.Segment
	if segment.Padding != 0 || (segment.Start > 0 && source[segment.Start-1] != '\n') {
		return repairDeclaration{}
	}
	line, _, _ := bytes.Cut(source[segment.Start:], []byte{'\n'})
	line = bytes.TrimRight(line, " \t")
	kind, match := "revert", repairRevertLine.FindSubmatch(line)
	if match == nil {
		kind, match = "fix", repairFixLine.FindSubmatch(line)
	}
	if match == nil || (len(match[1]) != 0 && !strings.EqualFold(string(match[1]), repo)) {
		return repairDeclaration{}
	}
	end, covered := segment.Start+len(line), segment.Stop
	next := node.NextSibling()
	for covered < end {
		part, ok := next.(*ast.Text)
		if !ok || part.IsRaw() || part.Segment.Padding != 0 || part.Segment.Start != covered || part.Segment.Stop <= covered {
			break
		}
		covered, next = part.Segment.Stop, part.NextSibling()
	}
	if covered < end {
		link, ok := next.(*ast.AutoLink)
		if kind != "fix" || !ok || (link.Pos() != covered && link.Pos()+1 != covered) ||
			!bytes.Equal(link.URL(source), bytes.TrimLeft(source[covered:end], " \t")) {
			return repairDeclaration{}
		}
	}
	number, err := strconv.ParseInt(string(match[2]), 10, 64)
	if err != nil || number > repairPRNumberMax || number == currentPR {
		return repairDeclaration{}
	}
	return repairDeclaration{kind: kind, number: number}
}

func selfContainedRepairHTML(raw []byte) bool {
	tokens := html.NewTokenizer(bytes.NewReader(raw))
	var tags []string
	for {
		switch tokens.Next() {
		case html.ErrorToken:
			return tokens.Err() == io.EOF && len(tokens.Raw()) == 0 && len(tags) == 0
		case html.StartTagToken:
			name, hasAttributes := tokens.TagName()
			tag := string(name)
			if hasAttributes || (tag != "details" && tag != "summary") {
				return false
			}
			tags = append(tags, tag)
		case html.EndTagToken:
			name, hasAttributes := tokens.TagName()
			if hasAttributes || len(tags) == 0 || tags[len(tags)-1] != string(name) {
				return false
			}
			tags = tags[:len(tags)-1]
		case html.CommentToken:
			comment := tokens.Raw()
			if len(comment) < 7 || !bytes.HasPrefix(comment, []byte("<!--")) || !bytes.HasSuffix(comment, []byte("-->")) ||
				bytes.Contains(comment[4:len(comment)-3], []byte("--")) {
				return false
			}
		case html.TextToken:
		default:
			return false
		}
	}
}

func (r repairDeclaration) withinPayload(ctx context.Context, publisher Publisher, item contracts.Envelope) contracts.Envelope {
	if r.number == 0 || item.GithubBody == "" {
		return item
	}
	version := int64(1)
	withRepair := item
	withRepair.RepairDeclarationVersion = &version
	withRepair.RepairDeclarationKind = r.kind
	withRepair.RepairDeclarationPrNumber = &r.number
	if maxPayload, known := publisher.MaxPayload(ctx); known {
		encoded, err := json.Marshal(withRepair)
		if err != nil || int64(len(encoded)) > maxPayload-contracts.GithubBodyHeadroom {
			return item
		}
	}
	return withRepair
}
