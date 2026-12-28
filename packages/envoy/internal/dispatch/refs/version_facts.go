package refs

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unique"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const versionFactsHeld = 1 << 20

type blockVersionFact struct {
	id       unique.Handle[string]
	sum      [sha256.Size]byte
	from, to int32
	valid    bool
}

type blockVersionFacts []blockVersionFact

type blockVersionFactsEntry struct {
	key   versionKey
	facts blockVersionFacts
}

func versionFactsOf(blocks versionBlocks) blockVersionFacts {
	if !blocks.aligned {
		return nil
	}
	facts := make(blockVersionFacts, 0, len(blocks.texts))
	for id, body := range blocks.texts {
		if _, repeated := blocks.repeated[id]; !repeated {
			facts = append(facts, blockVersionFact{id: unique.Make(id), sum: sha256.Sum256([]byte(body)), valid: true})
		}
	}
	sortVersionFacts(facts)
	return facts
}

func sortVersionFacts(facts blockVersionFacts) {
	slices.SortFunc(facts, func(a, b blockVersionFact) int { return strings.Compare(a.id.Value(), b.id.Value()) })
}

func (f blockVersionFacts) find(id string) (blockVersionFact, bool) {
	at, found := slices.BinarySearchFunc(f, id, func(a blockVersionFact, b string) int { return strings.Compare(a.id.Value(), b) })
	if !found {
		return blockVersionFact{}, false
	}
	return f[at], true
}

func (c *VersionTexts) heldVersionFacts(key versionKey) (blockVersionFacts, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element := c.facts[key]
	if element == nil {
		return nil, false
	}
	c.factsOrder.MoveToFront(element)
	return element.Value.(blockVersionFactsEntry).facts, true
}

func (c *VersionTexts) holdVersionFacts(key versionKey, facts blockVersionFacts) blockVersionFacts {
	c.mu.Lock()
	defer c.mu.Unlock()
	if element := c.facts[key]; element != nil {
		c.factsOrder.MoveToFront(element)
		return element.Value.(blockVersionFactsEntry).facts
	}
	if c.facts == nil {
		c.facts = make(map[versionKey]*list.Element)
		c.listings = make(map[string]map[versionKey]struct{})
	}
	c.facts[key] = c.factsOrder.PushFront(blockVersionFactsEntry{key: key, facts: facts})
	if key.revision != "" {
		if c.listings[key.artifactID] == nil {
			c.listings[key.artifactID] = make(map[versionKey]struct{})
		}
		c.listings[key.artifactID][key] = struct{}{}
	}
	c.factCount += max(cap(facts), 1)
	for c.factCount > versionFactsHeld && c.factsOrder.Len() > 1 {
		last := c.factsOrder.Remove(c.factsOrder.Back()).(blockVersionFactsEntry)
		delete(c.facts, last.key)
		if keys := c.listings[last.key.artifactID]; last.key.revision != "" {
			delete(keys, last.key)
			if len(keys) == 0 {
				delete(c.listings, last.key.artifactID)
			}
		}
		c.factCount -= max(cap(last.facts), 1)
	}
	return facts
}

func (c *VersionTexts) versionFacts(ctx context.Context, q store.Queryer, artifactID string, version int) (blockVersionFacts, error) {
	key, err := textVersionKey(ctx, q, artifactID, version)
	var blocks versionBlocks
	if err == nil && key.source != "" {
		if facts, found := c.heldVersionFacts(key); found {
			return facts, nil
		}
	}
	if err == nil {
		var found bool
		if key.source != "" {
			blocks, found = c.get(key)
		}
		if !found {
			key, blocks, err = c.loadBlocks(ctx, q, key)
		}
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	factKey := "facts:" + artifactID + "@" + strconv.Itoa(version) + "/" + strconv.Itoa(key.schema) + "/" + key.source
	parsed, _, _ := c.parsing.Do(factKey, func() (any, error) {
		if facts, found := c.heldVersionFacts(key); found {
			return facts, nil
		}
		return c.holdVersionFacts(key, versionFactsOf(blocks)), nil
	})
	return parsed.(blockVersionFacts), nil
}

func (c *VersionTexts) unchangedThrough(ctx context.Context, q store.Queryer, artifactID, blockID, text string, from, through int) (bool, error) {
	sum := sha256.Sum256([]byte(text))
	listed, err := c.listedFacts(ctx, q, artifactID, from, through)
	if err != nil {
		return false, err
	}
	known := make(map[int]struct{}, len(listed))
	for _, version := range listed {
		fact, found := version.facts.find(blockID)
		if !version.admitted || !found || !version.carried && (!fact.valid || fact.sum != sum) {
			return false, nil
		}
		known[version.number] = struct{}{}
	}
	for version := through; version > from; version-- {
		if _, held := known[version]; held {
			continue
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		facts, err := c.versionFacts(ctx, q, artifactID, version)
		fact, found := facts.find(blockID)
		if err != nil || !found || !fact.valid || fact.sum != sum {
			return false, err
		}
	}
	return true, nil
}

type listedVersionFacts struct {
	number   int
	carried  bool
	admitted bool
	source   string
	digest   *string
	declared int
	facts    blockVersionFacts
}

func factsFromListing(encoded []byte) (blockVersionFacts, error) {
	var rows []struct {
		ID   string `json:"id"`
		Sum  string `json:"sum"`
		From int32  `json:"from"`
		To   int32  `json:"to"`
	}
	if err := json.Unmarshal(encoded, &rows); err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(rows))
	facts := make(blockVersionFacts, 0, len(rows))
	for _, row := range rows {
		if _, repeated := seen[row.ID]; repeated {
			continue
		}
		seen[row.ID] = struct{}{}
		fact := blockVersionFact{id: unique.Make(row.ID), from: row.From, to: row.To}
		if len(row.Sum) == hex.EncodedLen(sha256.Size) {
			_, err := hex.Decode(fact.sum[:], []byte(row.Sum))
			fact.valid = err == nil
		}
		facts = append(facts, fact)
	}
	sortVersionFacts(facts)
	return facts, nil
}

func (c *VersionTexts) cachedListings(artifactID string, from, through int) (map[versionKey]blockVersionFacts, []int, []string, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	held := make(map[versionKey]blockVersionFacts, len(c.listings[artifactID]))
	numbers, revisions, sources := []int{}, []string{}, []string{}
	for key := range c.listings[artifactID] {
		if key.version <= from || key.version > through {
			continue
		}
		held[key] = c.facts[key].Value.(blockVersionFactsEntry).facts
		numbers = append(numbers, key.version)
		revisions = append(revisions, key.revision)
		sources = append(sources, key.source)
	}
	return held, numbers, revisions, sources
}

func (c *VersionTexts) listedFacts(ctx context.Context, q store.Queryer, artifactID string, from, through int) ([]listedVersionFacts, error) {
	if from >= through {
		return nil, nil
	}
	held, numbers, revisions, sources := c.cachedListings(artifactID, from, through)
	rows, err := q.Query(ctx, `
		select l.version, l.carried, listing.revision,
		       coalesce(v.id is not null and `+versions.IsDocument("v")+`, false),
		       source.declared, source.identity, l.markdown_sha256,
		       coalesce(l.carried or (
		           l.schema_version = source.declared
		           and case when cached.version is not null and source.identity <> '' then true
		             else l.markdown_sha256 = artifact_version_text_sha256(l.artifact_id, l.version) end
		       ), false),
		       case when cached.version is null then l.blocks end
		from document_version_listings l
		left join artifact_versions v on v.artifact_id = l.artifact_id and v.number = l.version
		cross join lateral (
			select coalesce(`+versions.SchemaVersionOf("v")+`, 0) as declared, `+versions.TextSourceOf("v")+` as identity
		) source
		cross join lateral (select l.xmin::text || '/' || l.ctid::text as revision) listing
		left join unnest($4::int[], $5::text[], $6::text[]) cached (version, revision, identity)
		  on cached.version = l.version and cached.revision = listing.revision and cached.identity = source.identity
		where l.artifact_id = $1::uuid and l.version > $2 and l.version <= $3
		order by l.version`, artifactID, from, through, numbers, revisions, sources)
	if err != nil {
		return nil, fmt.Errorf("read version listings for %s: %w", artifactID, err)
	}
	defer rows.Close()
	var answer []listedVersionFacts
	for rows.Next() {
		key := versionKey{artifactID: artifactID}
		var carried, document, sameSource bool
		var digest *string
		var declared int
		var encoded []byte
		if err := rows.Scan(&key.version, &carried, &key.revision, &document, &declared, &key.source, &digest, &sameSource, &encoded); err != nil {
			return nil, err
		}
		if !document || pmdoc.AdmitDeclared(declared) != nil {
			answer = append(answer, listedVersionFacts{number: key.version})
			continue
		}
		if !sameSource {
			continue
		}
		facts, found := held[key]
		if !found {
			if facts, err = factsFromListing(encoded); err != nil {
				return nil, fmt.Errorf("decode listing for %s version %d: %w", artifactID, key.version, err)
			}
			facts = c.holdVersionFacts(key, facts)
		}
		answer = append(answer, listedVersionFacts{number: key.version, carried: carried, admitted: true,
			source: key.source, digest: digest, declared: declared, facts: facts})
	}
	return answer, rows.Err()
}

// OwedBlockText reports whether a write's listing establishes the presence or absence of a block.
func (c *VersionTexts) OwedBlockText(ctx context.Context, q store.Queryer, artifactID string, version int, blockID string) (text string, held, listed bool, err error) {
	facts, err := c.listedFacts(ctx, q, artifactID, version-1, version)
	if err != nil {
		return "", false, false, err
	}
	if len(facts) != 0 && !facts[0].admitted {
		return "", false, false, nil
	}
	if len(facts) != 0 && !facts[0].carried {
		block, found := facts[0].facts.find(blockID)
		if !found {
			return "", false, true, nil
		}
		stored, source, err := versions.TextWithSource(ctx, q, artifactID, version)
		if err != nil {
			return "", false, true, err
		}
		if stored.SchemaVersion != facts[0].declared ||
			(source == "" || source != facts[0].source) && (facts[0].digest == nil || BlockTextSum(stored.Text) != *facts[0].digest) {
			// A concurrent replacement may have invalidated the listing since it was
			// read. Interpret the exact bytes just read, rather than using its offsets.
			_, blocks := c.readBlocks(versionKey{artifactID: artifactID, version: version, schema: pmdoc.SchemaVersion()}, source, stored)
			text, held := blocks.texts[blockID]
			return text, held, false, nil
		}
		if stored.File || stored.Admit() != nil || block.from < 0 || block.to < block.from || int(block.to) > len(stored.Text) {
			return "", false, false, nil
		}
		body := stored.Text[block.from:block.to]
		if !block.valid || sha256.Sum256([]byte(body)) != block.sum {
			return "", false, false, nil
		}
		return body, true, true, nil
	}
	text, held, err = c.BlockText(ctx, q, artifactID, version, blockID)
	return text, held, false, err
}

// BlockMissingInListing reports absence only when the version's writer named all of its blocks.
func (c *VersionTexts) BlockMissingInListing(ctx context.Context, q store.Queryer, artifactID string, version int, blockID string) (bool, error) {
	facts, err := c.listedFacts(ctx, q, artifactID, version-1, version)
	if err != nil || len(facts) == 0 || !facts[0].admitted || facts[0].carried {
		return false, err
	}
	_, found := facts[0].facts.find(blockID)
	return !found, nil
}

// LatestHolder finds where an owed deletion will be recorded among the versions with listings.
func LatestHolder(ctx context.Context, q store.Queryer, texts *VersionTexts, artifactID, blockID string, owed int) (holder, removed int, recorded bool, err error) {
	var indexed, priorRemoval, priorHolder *int
	var present bool
	if err := q.QueryRow(ctx, `
		with latest as (
			select max(version) as version from document_indexed_versions where artifact_id = $1::uuid
		), removal as (
			select max(t.version) as version from document_block_texts t, latest
			where t.artifact_id = $1::uuid and t.block_id = $2 and t.text is null and t.version <= latest.version
		)
		select latest.version,
		       exists (select 1 from document_blocks where artifact_id = $1::uuid and block_id = $2),
		       removal.version, `+indexedBelowSQL("$1::uuid", "removal.version")+`
		from latest cross join removal`,
		artifactID, blockID).Scan(&indexed, &present, &priorRemoval, &priorHolder); err != nil {
		return 0, 0, false, err
	}
	if indexed == nil || *indexed >= owed {
		return 0, 0, false, nil
	}
	listed, err := texts.listedFacts(ctx, q, artifactID, *indexed, owed-1)
	if err != nil {
		return 0, 0, false, err
	}
	removed = owed
	if present {
		holder = *indexed
	} else if priorHolder != nil && priorRemoval != nil {
		holder, removed = *priorHolder, *priorRemoval
	}
	for _, version := range listed {
		if !version.admitted || version.carried {
			continue
		}
		if _, found := version.facts.find(blockID); found {
			holder, removed = version.number, owed
		} else if removed == owed {
			removed = version.number
		}
	}
	return holder, removed, holder != 0, nil
}
