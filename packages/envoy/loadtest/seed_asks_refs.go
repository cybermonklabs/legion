package main

import (
	"context"
	"fmt"
	"strings"
)

// Each paragraph is a separate graph block and contributes one inbound edge. Do not substitute
// repeats in one paragraph: the index keys those by the block and the destination together.
func seedReferenceMarkdown(refs []string) string {
	var body strings.Builder
	for i, ref := range refs {
		fmt.Fprintf(&body, "Reference %d: %s\n\n", i+1, ref)
	}
	return body.String()
}

func (s askSeedWriter) writeBlocks(ctx context.Context, projects []string, name string, refs []string) error {
	return parallelSeedWrites(ctx, blockRequests(len(refs)), func(ctx context.Context, i int) error {
		path := "/api/v1/projects/" + projects[i%len(projects)] + "/artifacts"
		_, err := s.upload(ctx, path, fmt.Sprintf("%s-%05d", name, i), seedReferenceMarkdown(refs[i*seedLinkBlocks:min(len(refs), (i+1)*seedLinkBlocks)]))
		return err
	})
}

func (s askSeedWriter) writeReferenceTargets(ctx context.Context, sf seedFile, p askSeedPlan, ids *routeSeedIDs) error {
	ordinary := make([]askSeedCheck, len(p.ordinaryRefs))
	if err := parallelSeedWrites(ctx, len(ordinary), func(ctx context.Context, i int) error {
		project := sf.Projects[i%len(sf.Projects)]
		name := fmt.Sprintf("ask-seed-ref-ordinary-%04d", i)
		doc, err := s.upload(ctx, "/api/v1/projects/"+project+"/artifacts", name, "# A seeded references target\n")
		if err != nil {
			return err
		}
		ref := "dispatch://" + project + "/artifact/" + doc.Slug
		r := p.ordinaryRefs[i]
		refs := make([]string, r.count)
		for j := range refs {
			refs[j] = ref
		}
		if err := s.writeBlocks(ctx, []string{project}, name+"-sources", refs); err != nil {
			return err
		}
		ordinary[i] = seedReferenceCheck(ref, false, []seedCount{r.check("references", "edges")})
		return nil
	}); err != nil {
		return err
	}
	for _, c := range ordinary {
		ids.RefTargets = append(ids.RefTargets, c.Member)
	}
	ids.Checks = append(ids.Checks, ordinary...)
	for i, node := range p.largestRefs {
		ref, err := s.writeLargestReference(ctx, sf, i, node)
		if err != nil {
			return fmt.Errorf("largest references node %d: %w", i+1, err)
		}
		counts := []seedCount{{Population: "references", Field: "edges", Want: node.total()}}
		for _, edge := range node.Edges {
			counts = append(counts, seedCount{Population: "references_" + edge.Kind, Field: "edges:" + edge.Kind, Want: edge.Count})
		}
		ids.LargestRefTargets = append(ids.LargestRefTargets, ref)
		ids.Checks = append(ids.Checks, seedReferenceCheck(ref, true, counts))
	}
	return nil
}

// The structural edge kinds have different target types. A document is the clean default: its
// own parts do not appear in the default inbound read, and comments and asks may be owned by it.
// An issue receives child issues and attached documents; a message receives other messages.
func largestRefTargetKind(node referenceCensusNode) (string, error) {
	var target string
	for _, edge := range node.Edges {
		var needs string
		switch edge.Kind {
		case "issue", "artifact":
			needs = "issue"
		case "ask", "comment":
			needs = "artifact"
		case "message":
			needs = "message"
		case "block", "ask_block", "comment_block", "message_block":
			continue
		default:
			return "", fmt.Errorf("cannot create inbound %s edges through the stack's write routes", edge.Kind)
		}
		if target != "" && target != needs {
			return "", fmt.Errorf("cannot seed %s edges together with edges requiring a %s target", edge.Kind, target)
		}
		target = needs
	}
	if target == "" {
		target = "artifact"
	}
	return target, nil
}

func referenceRequests(node referenceCensusNode) (int, error) {
	target, err := largestRefTargetKind(node)
	if err != nil {
		return 0, err
	}
	requests := 1
	for _, edge := range node.Edges {
		switch edge.Kind {
		case "block", "comment_block", "message_block":
			requests += blockRequests(edge.Count)
		case "ask_block":
			requests += 1 + 2*edge.Count
		case "ask":
			requests += 2 * edge.Count
		case "artifact":
			requests += edge.Count - 1 // the issue's spec is the first attached document
		default:
			requests += edge.Count
		}
	}
	if target == "issue" {
		for _, edge := range node.Edges {
			if edge.Kind == "artifact" {
				return requests, nil
			}
		}
		return 0, fmt.Errorf("an issue target needs an artifact edge for its spec")
	}
	return requests, nil
}

func (s askSeedWriter) writeLargestReference(ctx context.Context, sf seedFile, i int, node referenceCensusNode) (string, error) {
	project := sf.Projects[i%len(sf.Projects)]
	baseIssue := sf.Issues[i%len(sf.Issues)].Key
	name := fmt.Sprintf("ask-seed-ref-largest-%02d", i+1)
	docs := "/api/v1/projects/" + project + "/artifacts"
	comments := "/api/v1/issues/" + baseIssue + "/comments"
	messages := "/api/v1/issues/" + baseIssue + "/messages"
	kind, err := largestRefTargetKind(node)
	if err != nil {
		return "", err
	}
	var ref, owner, id string
	switch kind {
	case "issue":
		id, err = s.referenceSeedIssue(ctx, project, name, "")
		ref, owner = "dispatch://"+id, "/api/v1/issues/"+id
	case "artifact":
		var doc struct{ ID, Slug string }
		doc, err = s.upload(ctx, docs, name, "# Largest reference target\n")
		id, ref, owner = doc.ID, "dispatch://"+project+"/artifact/"+doc.Slug, "/api/v1/artifacts/"+doc.ID
	case "message":
		var root struct {
			ID string `json:"id"`
		}
		err = s.request(ctx, "POST", messages, who{}, map[string]any{"body": "Largest reference target"}, &root)
		id, ref = root.ID, "dispatch://"+baseIssue+"/message/"+root.ID
	}
	if err != nil {
		return "", err
	}
	if id == "" {
		return "", fmt.Errorf("no %s target id", kind)
	}
	for _, edge := range node.Edges {
		prefix := name + "-" + edge.Kind
		switch edge.Kind {
		case "block", "comment_block", "message_block":
			batch := make([]string, min(seedLinkBlocks, edge.Count))
			for j := range batch {
				batch[j] = ref
			}
			for j := range blockRequests(edge.Count) {
				body := seedReferenceMarkdown(batch[:min(len(batch), edge.Count-j*seedLinkBlocks)])
				switch edge.Kind {
				case "block":
					if _, err := s.upload(ctx, docs, fmt.Sprintf("%s-%04d", prefix, j), body); err != nil {
						return "", err
					}
				case "comment_block":
					if err := s.request(ctx, "POST", comments, who{}, map[string]any{"body": body}, nil); err != nil {
						return "", err
					}
				case "message_block":
					if err := s.request(ctx, "POST", messages, who{}, map[string]any{"body": body}, nil); err != nil {
						return "", err
					}
				}
			}
		case "comment":
			for range edge.Count {
				if err := s.request(ctx, "POST", owner+"/comments", who{}, map[string]any{"body": "An inbound thread."}, nil); err != nil {
					return "", err
				}
			}
		case "message":
			for range edge.Count {
				if err := s.request(ctx, "POST", messages, who{}, map[string]any{"body": "An inbound reply.", "in_reply_to": id}, nil); err != nil {
					return "", err
				}
			}
		case "issue":
			for j := range edge.Count {
				if _, err := s.referenceSeedIssue(ctx, project, fmt.Sprintf("%s-%04d", prefix, j), id); err != nil {
					return "", err
				}
			}
		case "artifact":
			for j := range edge.Count - 1 {
				if _, err := s.upload(ctx, owner+"/artifacts", fmt.Sprintf("%s-%04d", prefix, j), "# Attached reference source\n"); err != nil {
					return "", err
				}
			}
		case "ask", "ask_block":
			askOwner, question := owner, "An inbound question."
			if edge.Kind == "ask_block" {
				doc, err := s.upload(ctx, docs, prefix, "# Reference source questions\n")
				if err != nil {
					return "", err
				}
				askOwner, question = "/api/v1/artifacts/"+doc.ID, "A reference to "+ref
			}
			for range edge.Count {
				var opened seedAskWrite
				if err := s.request(ctx, "POST", askOwner+"/asks", who{}, map[string]any{"question": question}, &opened); err != nil {
					return "", err
				}
				if opened.ID == "" {
					return "", fmt.Errorf("%s: no source ask id", askOwner)
				}
				if err := s.request(ctx, "POST", "/api/v1/asks/"+opened.ID+"/resolve", who{}, map[string]any{"kind": "resolved", "reason": "Seeded reference source."}, nil); err != nil {
					return "", err
				}
			}
		}
	}
	return ref, nil
}

func (s askSeedWriter) referenceSeedIssue(ctx context.Context, project, title, parent string) (string, error) {
	body := map[string]any{"project": project, "title": title, "spec": "# Reference target\n", "force": true}
	if parent != "" {
		body["parent"] = parent
	}
	var created struct {
		Key string `json:"key"`
	}
	err := s.request(ctx, "POST", "/api/v1/issues", who{}, body, &created)
	if err == nil && created.Key == "" {
		err = fmt.Errorf("create issue %s: no key", title)
	}
	return created.Key, err
}
