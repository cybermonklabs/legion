package main

import (
	"strconv"
	"strings"
)

// Every actor production's reads answer (issues.created_by and claimed_by, artifacts.created_by,
// each author of a version's authors, artifact_reviews.actor, asks.author, a reply's author) is
// its stored jsonb, answered verbatim, and the read-back's skeleton keeps of it its keys, its JSON
// types and its kind's value (the facts contract, dispatch://INFRA-7290/artifact/facts-contract-md,
// §1). So the census reduces each actor to its
// signature, which holds exactly those (census.sql's actor_sig, actorSignature here), and the
// shapes carry an actor made of the signature (materialiseActor), concrete JSON that
// seed-issue-shape writes as it is given: its skeleton is production's, and it names nothing of
// production's.

// signature is an actor's signature as the census gives it: each top-level key of the actor,
// kind's value as it is, an object value the object of its keys each mapped to its value's JSON
// type name or an array's length, an array value its length, and any other value its JSON type
// name (string, number, boolean, null). A length is a float64, as encoding/json decodes a number
// into an any. An actor that is no object (SQL null, JSON null) has the nil signature.
type signature map[string]any

// authorsSignature is a version's authors as the census gives them: each author's signature in
// order, or nil where the stored authors is no array (JSON null).
type authorsSignature []signature

// actor is a materialised actor, decoded JSON as encoding/json decodes it into an any (an object
// a map[string]any, an array a []any, a number a float64); nil, JSON null, for the nil signature.
type actor map[string]any

// actorSignature is the signature of a decoded JSON actor (or of an actor), as census.sql's
// actor_sig computes it: nil for anything that is no object.
func actorSignature(v any) signature {
	if a, ok := v.(actor); ok {
		v = map[string]any(a)
	}
	object, ok := v.(map[string]any)
	if !ok || object == nil {
		return nil
	}
	s := make(signature, len(object))
	for key, value := range object {
		if key == "kind" {
			s[key] = value
			continue
		}
		nested, isObject := value.(map[string]any)
		if !isObject {
			s[key] = lengthOrType(value)
			continue
		}
		keys := make(map[string]any, len(nested))
		for k, v := range nested {
			keys[k] = lengthOrType(v)
		}
		s[key] = keys
	}
	return s
}

// lengthOrType is an array's length, or any other value's JSON type name.
func lengthOrType(v any) any {
	switch v := v.(type) {
	case []any:
		return float64(len(v))
	case map[string]any:
		return "object"
	case string:
		return "string"
	case bool:
		return "boolean"
	case nil:
		return "null"
	default:
		return "number"
	}
}

// materialiseActor is the actor of signature s and placeholder number n (the facts contract, §1,
// Materialising): kind as s gives it; id actor-<n>, or session-<n> for a session; each other
// string a placeholder of its key's name, <key>-<n> (owner's an address, owner-<n>@example.com);
// a boolean true; a number 1; null null; an array of length k the k placeholders of its key's
// name less a plural s (scopes: scope-1 to scope-k); an object the object of its keys so made.
// The same signature and number give the same actor, whose signature is s; the nil signature
// gives nil.
func materialiseActor(s signature, n int) actor {
	if s == nil {
		return nil
	}
	a := make(actor, len(s))
	for key, value := range s {
		switch {
		case key == "kind":
			a[key] = value
		case key == "id" && value == "string" && s["kind"] == "session":
			a[key] = "session-" + strconv.Itoa(n)
		case key == "id" && value == "string":
			a[key] = "actor-" + strconv.Itoa(n)
		default:
			a[key] = materialisedValue(key, value, n)
		}
	}
	return a
}

// materialisedValue is the value of key that a signature's value stands for (materialiseActor).
// A type name no signature holds, and null, give null.
func materialisedValue(key string, value any, n int) any {
	switch value := value.(type) {
	case map[string]any:
		object := make(map[string]any, len(value))
		for k, v := range value {
			object[k] = materialisedValue(k, v, n)
		}
		return object
	case float64:
		list := make([]any, max(int(value), 0))
		for i := range list {
			list[i] = strings.TrimSuffix(key, "s") + "-" + strconv.Itoa(i+1)
		}
		return list
	}
	switch value {
	case "string":
		if key == "owner" {
			return "owner-" + strconv.Itoa(n) + "@example.com"
		}
		return key + "-" + strconv.Itoa(n)
	case "boolean":
		return true
	case "number":
		return float64(1)
	case "object":
		return map[string]any{}
	}
	return nil
}

// numberedActor is the actor of s numbered by next, which it calls once; nil, and no number taken,
// for the nil signature.
func numberedActor(s signature, next func() int) actor {
	if s == nil {
		return nil
	}
	return materialiseActor(s, next())
}

// materialiseAuthors is a version's authors of their signature: each author the actor of its
// signature, numbered by next; nil, JSON null, where the signature is.
func materialiseAuthors(s authorsSignature, next func() int) []actor {
	if s == nil {
		return nil
	}
	authors := make([]actor, len(s))
	for i, author := range s {
		authors[i] = numberedActor(author, next)
	}
	return authors
}

// materialiseIssueFacts is an issue line's facts as its shape carries them (the facts contract,
// §4): each signature an actor numbered by next, and no artifacts, each of which carries its own.
func materialiseIssueFacts(c censusIssueFacts, next func() int) *seedIssueFacts {
	f := &seedIssueFacts{
		issueFacts: c.issueFacts, CreatedBy: numberedActor(c.CreatedBy, next),
		Children: make([]seedChildGroup, 0, len(c.Children)), Asks: make([]seedAskGroup, 0, len(c.Asks)),
	}
	if c.Claim != nil {
		f.Claim = &seedFactsClaim{Actor: numberedActor(c.Claim.Actor, next), Holder: c.Claim.Holder}
	}
	for _, g := range c.Children {
		f.Children = append(f.Children, seedChildGroup{childGroupFacts: g.childGroupFacts, Claim: numberedActor(g.Claim, next)})
	}
	for _, g := range c.Asks {
		f.Asks = append(f.Asks, seedAskGroup{askGroupFacts: g.askGroupFacts,
			Author: numberedActor(g.Author, next), LastReply: numberedActor(g.LastReply, next)})
	}
	return f
}

// materialiseArtifactFacts is an artifact's facts as its shape carries them (the facts contract,
// §4): its creator, each authors group's authors (one list for the group's versions) and its
// approval's reviewer and requester actors numbered by next.
func materialiseArtifactFacts(c censusArtifactFacts, next func() int) *seedArtifactFacts {
	f := &seedArtifactFacts{versionFacts: c.versionFacts, CreatedBy: numberedActor(c.CreatedBy, next),
		Authors: make([]seedAuthorsGroup, 0, len(c.Authors))}
	for _, g := range c.Authors {
		f.Authors = append(f.Authors, seedAuthorsGroup{N: g.N, Authors: materialiseAuthors(g.Sig, next)})
	}
	if a := c.Approval; a != nil {
		f.Approval = &seedApproval{Reviews: a.Reviews}
		if a.Latest != nil {
			f.Approval.Latest = &seedReview{reviewFacts: a.Latest.reviewFacts, Actor: numberedActor(a.Latest.Actor, next)}
		}
		if a.Request != nil {
			f.Approval.Request = &seedApprovalRequest{approvalRequestFacts: a.Request.approvalRequestFacts,
				Author: numberedActor(a.Request.Author, next)}
		}
	}
	return f
}
