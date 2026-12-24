package search

import (
	"encoding/json"
	"errors"
	"html"
	"log/slog"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const HeadlineOptions = "MaxWords=24, MinWords=12, MaxFragments=1"

func ScanRows(rows pgx.Rows, q string, limit, offset int, trees bool) (displaymodel.SearchResponse, error) {
	response := displaymodel.SearchResponse{Results: []displaymodel.SearchResult{}, Limit: limit, Offset: offset}
	for rows.Next() {
		var result displaymodel.SearchResult
		var kind, ownerKind, id, headline, source *string
		var start, stop string
		var pairFree bool
		var windowStart int
		var originText *string
		var originPieces []string
		var headlineParts, textParts *string
		var ownerKey, ownerTitle, ownerStatus, ownerProject, ownerSlug, ownerArtifactID, ownerName, slug, name *string
		var primary bool
		var blockID *string
		var matchBlockID *string
		var rank *float64
		if err := rows.Scan(
			&response.Total,
			&response.Reachable,
			&kind,
			&ownerKind,
			&ownerKey,
			&ownerTitle,
			&ownerStatus,
			&ownerProject,
			&ownerSlug,
			&ownerArtifactID,
			&ownerName,
			&slug,
			&name,
			&primary,
			&id,
			&blockID,
			&matchBlockID,
			&rank,
			&headline,
			&source,
			&start,
			&stop,
			&pairFree,
			&windowStart,
			&originText,
			&originPieces,
			&headlineParts,
			&textParts,
			&response.TotalCapped,
		); err != nil {
			return displaymodel.SearchResponse{}, err
		}
		if kind == nil {
			continue
		}
		result.Kind, result.ID, result.Rank, result.BlockID = *kind, *id, *rank, matchBlockID
		if *ownerKind == "issue" {
			result.Owner = model.SearchOwner{Kind: *ownerKind, Key: *ownerKey, Title: stringOrEmpty(ownerTitle), Status: stringOrEmpty(ownerStatus)}
			result.Issue = &model.SearchIssue{Key: *ownerKey, Title: stringOrEmpty(ownerTitle), Status: stringOrEmpty(ownerStatus)}
		} else {
			result.Owner = model.SearchOwner{
				Kind:       *ownerKind,
				Project:    stringOrEmpty(ownerProject),
				Slug:       *ownerSlug,
				ArtifactID: *ownerArtifactID,
				Name:       *ownerName,
			}
		}
		if slug != nil {
			result.Artifact = &model.SearchArtifact{Slug: *slug, Name: *name}
		}
		headlineText := stringOrEmpty(headline)
		mode := texttrees.ModeOfKind(result.Kind)
		setBackInto := stringOrEmpty(source)
		if !pairFree {
			setBackInto = ""
		}
		if headlineParts != nil && textParts != nil && pairFree && strings.Contains(*headlineParts, start) {
			if parts, ok := pmdoc.PartsHeadline(*headlineParts, *textParts, setBackInto, start, stop); ok {
				headlineText = parts
			}
		}
		snippet := pmdoc.SearchSnippet(headlineText, setBackInto, start, stop, mode)
		result.Snippet = MarkSnippet(snippet.Markdown, start, stop)
		if trees {
			var tree json.RawMessage
			var eligible []int
			var err error
			if result.Kind == "ask" && originText != nil && originPieces == nil {
				err = errors.New("search snippet origin: ask source has no authored pieces")
			} else {
				tree, eligible, err = pmdoc.DisplaySearchSnippetJSON(snippet, stringOrEmpty(source), start, stop, mode,
					pmdoc.SearchSource{Text: stringOrEmpty(originText), WindowStart: windowStart, Pieces: originPieces})
			}
			if err != nil {
				slog.Warn(SnippetOriginMissEvent, "kind", result.Kind, "id", result.ID, "error", err)
				tree, eligible = pmdoc.DisplaySnippetJSON(snippet.Markdown, start, stop, mode), nil
			}
			result.SnippetTree = displaymodel.DisplayTree(tree)
			result.SnippetTreeTaskComments = eligible
		}
		result.Href = Href(result.Kind, result.Owner, result.Artifact, primary, result.ID, blockID, matchBlockID, q)
		response.Results = append(response.Results, result)
	}
	if err := rows.Err(); err != nil {
		return displaymodel.SearchResponse{}, err
	}
	return response, nil
}

func MarkSnippet(headline, start, stop string) string {
	return strings.NewReplacer(start, "<mark>", stop, "</mark>").Replace(html.EscapeString(headline))
}

func issueDocumentHref(issueHref, slug string, primary bool) string {
	if primary {
		return issueHref + "/spec"
	}
	return issueHref + "/artifacts/" + url.PathEscape(slug)
}

func projectDocumentHref(project, slug string) string {
	return "/projects/" + url.PathEscape(project) + "/documents/" + url.PathEscape(slug)
}

func Href(kind string, owner model.SearchOwner, artifact *model.SearchArtifact, primary bool, id string, blockID, matchBlock *string, query string) string {
	issueHref := "/issues/" + owner.Key
	documentHref := ""
	if owner.Kind == "document" {
		documentHref = projectDocumentHref(owner.Project, owner.Slug)
	} else if artifact != nil {
		documentHref = issueDocumentHref(issueHref, artifact.Slug, primary)
	}

	switch kind {
	case "issue":
		return issueHref
	case "document":
		href := documentHref
		href += "?q=" + url.QueryEscape(query)
		if matchBlock != nil {
			href += "#b-" + text.EncodeBlockID(*matchBlock)
		}
		return href
	case "comment":
		if documentHref == "" {
			return issueHref + "/comments/" + id
		}
		return documentHref + "?comment=" + url.QueryEscape(id)
	case "ask":
		if documentHref == "" {
			return issueHref + "/asks/" + id
		}
		if blockID != nil {
			return documentHref + "#b-" + text.EncodeBlockID(*blockID)
		}
		return documentHref + "?ask=" + url.QueryEscape(id)
	case "message":
		return issueHref + "/messages/" + id
	default:
		return ""
	}
}

const SnippetOriginMissEvent = "dispatch: a search snippet's source could not be traced"

func stringOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
