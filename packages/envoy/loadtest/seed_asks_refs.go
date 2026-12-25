package main

import (
	"context"
	"fmt"
	"strings"

	"golang.org/x/sync/errgroup"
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
		ordinary[i] = seedReferenceCheck("dispatch://"+project+"/artifact/"+doc.Slug, false, []seedCount{p.ordinaryRefs[i].check("references", "edges")})
		return nil
	}); err != nil {
		return err
	}
	targets := make([]largestReferenceTarget, len(p.largestRefs))
	largest := make([]askSeedCheck, len(targets))
	if err := parallelSeedWrites(ctx, len(targets), func(ctx context.Context, i int) error {
		node := p.largestRefs[i]
		target, err := s.writeLargestReferenceTarget(ctx, sf, i, node)
		if err != nil {
			return fmt.Errorf("largest references node %d: %w", i+1, err)
		}
		targets[i] = target
		counts := make([]seedCount, 1, len(node.Edges)+1)
		counts[0] = seedCount{Population: "references", Field: "edges", Want: node.total()}
		var itemBlocks int
		for _, edge := range node.Edges {
			switch edge.Kind {
			case "ask_block", "comment_block", "message_block":
				itemBlocks += edge.Count
			}
		}
		for _, edge := range node.Edges {
			if edge.Kind == "block" {
				// The wire kind "block" includes blocks owned by items, too.
				edge.Count += itemBlocks
			}
			counts = append(counts, seedCount{Population: "references_" + edge.Kind, Field: "edges:" + edge.Kind, Want: edge.Count})
		}
		largest[i] = seedReferenceCheck(target.ref, true, counts)
		return nil
	}); err != nil {
		return err
	}
	var batches []referenceWriteBatch
	// Queue the largest targets' edges first: the independent small batches can fill the tail.
	for i, target := range targets {
		for _, edge := range p.largestRefs[i].Edges {
			batches = append(batches, s.referenceBatch(target, edge))
		}
		ids.LargestRefTargets = append(ids.LargestRefTargets, target.ref)
	}
	for i, check := range ordinary {
		ids.RefTargets = append(ids.RefTargets, check.Member)
		if count := p.ordinaryRefs[i].count; count > 0 {
			docs := "/api/v1/projects/" + sf.Projects[i%len(sf.Projects)] + "/artifacts"
			prefix := fmt.Sprintf("ask-seed-ref-ordinary-%04d-sources", i)
			batches = append(batches, repeatedReferenceBlocks(check.Member, count, func(ctx context.Context, j int, body string) error {
				_, err := s.upload(ctx, docs, fmt.Sprintf("%s-%05d", prefix, j), body)
				return err
			}))
		}
	}
	ids.Checks = append(ids.Checks, ordinary...)
	ids.Checks = append(ids.Checks, largest...)
	return writeReferenceBatches(ctx, batches)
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

type largestReferenceTarget struct {
	name, project, docs, comments, messages string
	ref, owner, id, askBlockOwner           string
}

func (s askSeedWriter) writeLargestReferenceTarget(ctx context.Context, sf seedFile, i int, node referenceCensusNode) (largestReferenceTarget, error) {
	project := sf.Projects[i%len(sf.Projects)]
	baseIssue := sf.Issues[i%len(sf.Issues)].Key
	t := largestReferenceTarget{
		name: fmt.Sprintf("ask-seed-ref-largest-%02d", i+1), project: project,
		docs: "/api/v1/projects/" + project + "/artifacts", comments: "/api/v1/issues/" + baseIssue + "/comments",
		messages: "/api/v1/issues/" + baseIssue + "/messages",
	}
	kind, err := largestRefTargetKind(node)
	if err != nil {
		return t, err
	}
	switch kind {
	case "issue":
		t.id, err = s.referenceSeedIssue(ctx, project, t.name, "")
		t.ref, t.owner = "dispatch://"+t.id, "/api/v1/issues/"+t.id
	case "artifact":
		var doc struct{ ID, Slug string }
		doc, err = s.upload(ctx, t.docs, t.name, "# Largest reference target\n")
		t.id, t.ref, t.owner = doc.ID, "dispatch://"+project+"/artifact/"+doc.Slug, "/api/v1/artifacts/"+doc.ID
	case "message":
		var root struct {
			ID string `json:"id"`
		}
		err = s.request(ctx, "POST", t.messages, who{}, map[string]any{"body": "Largest reference target"}, &root)
		t.id, t.ref = root.ID, "dispatch://"+baseIssue+"/message/"+root.ID
	}
	if err != nil {
		return t, err
	}
	if t.id == "" {
		return t, fmt.Errorf("no %s target id", kind)
	}
	for _, edge := range node.Edges {
		if edge.Kind == "ask_block" {
			doc, err := s.upload(ctx, t.docs, t.name+"-ask_block", "# Reference source questions\n")
			if err != nil {
				return t, err
			}
			t.askBlockOwner = "/api/v1/artifacts/" + doc.ID
		}
	}
	return t, nil
}

type referenceWriteBatch struct {
	count int
	write func(context.Context, int) error
}

func writeReferenceBatches(ctx context.Context, batches []referenceWriteBatch) error {
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(refWorkers)
	for _, batch := range batches {
		for i := range batch.count {
			if ctx.Err() != nil {
				return g.Wait()
			}
			g.Go(func() error { return batch.write(ctx, i) })
		}
	}
	return g.Wait()
}

func repeatedReferenceBlocks(ref string, count int, write func(context.Context, int, string) error) referenceWriteBatch {
	refs := make([]string, min(seedLinkBlocks, count))
	for i := range refs {
		refs[i] = ref
	}
	full := seedReferenceMarkdown(refs)
	last := full
	if tail := count % seedLinkBlocks; count > seedLinkBlocks && tail != 0 {
		last = seedReferenceMarkdown(refs[:tail])
	}
	batches := blockRequests(count)
	return referenceWriteBatch{batches, func(ctx context.Context, i int) error {
		body := full
		if i == batches-1 {
			body = last
		}
		return write(ctx, i, body)
	}}
}

func (s askSeedWriter) referenceBatch(t largestReferenceTarget, edge referenceKindCount) referenceWriteBatch {
	prefix := t.name + "-" + edge.Kind
	switch edge.Kind {
	case "block":
		return repeatedReferenceBlocks(t.ref, edge.Count, func(ctx context.Context, i int, body string) error {
			_, err := s.upload(ctx, t.docs, fmt.Sprintf("%s-%04d", prefix, i), body)
			return err
		})
	case "comment_block", "message_block":
		path := t.comments
		if edge.Kind == "message_block" {
			path = t.messages
		}
		return repeatedReferenceBlocks(t.ref, edge.Count, func(ctx context.Context, _ int, body string) error {
			return s.request(ctx, "POST", path, who{}, map[string]any{"body": body}, nil)
		})
	case "comment":
		return referenceWriteBatch{edge.Count, func(ctx context.Context, _ int) error {
			return s.request(ctx, "POST", t.owner+"/comments", who{}, map[string]any{"body": "An inbound thread."}, nil)
		}}
	case "message":
		return referenceWriteBatch{edge.Count, func(ctx context.Context, _ int) error {
			return s.request(ctx, "POST", t.messages, who{}, map[string]any{"body": "An inbound reply.", "in_reply_to": t.id}, nil)
		}}
	case "issue":
		return referenceWriteBatch{edge.Count, func(ctx context.Context, i int) error {
			_, err := s.referenceSeedIssue(ctx, t.project, fmt.Sprintf("%s-%04d", prefix, i), t.id)
			return err
		}}
	case "artifact":
		return referenceWriteBatch{edge.Count - 1, func(ctx context.Context, i int) error {
			_, err := s.upload(ctx, t.owner+"/artifacts", fmt.Sprintf("%s-%04d", prefix, i), "# Attached reference source\n")
			return err
		}}
	case "ask", "ask_block":
		owner, question := t.owner, "An inbound question."
		if edge.Kind == "ask_block" {
			owner, question = t.askBlockOwner, "A reference to "+t.ref
		}
		return referenceWriteBatch{edge.Count, func(ctx context.Context, _ int) error {
			return s.writeReferenceAsk(ctx, owner, question)
		}}
	default:
		panic("unvalidated reference edge kind: " + edge.Kind)
	}
}

func (s askSeedWriter) writeReferenceAsk(ctx context.Context, owner, question string) error {
	var opened seedAskWrite
	if err := s.request(ctx, "POST", owner+"/asks", who{}, map[string]any{"question": question}, &opened); err != nil {
		return err
	}
	if opened.ID == "" {
		return fmt.Errorf("%s: no source ask id", owner)
	}
	return s.request(ctx, "POST", "/api/v1/asks/"+opened.ID+"/resolve", who{}, map[string]any{"kind": "resolved", "reason": "Seeded reference source."}, nil)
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
