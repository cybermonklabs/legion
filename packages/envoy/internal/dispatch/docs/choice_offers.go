package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/text/cases"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ErrChoiceConflict reports that the registered study offer cannot take this action.
var ErrChoiceConflict = errors.New("choice offer conflict")

func choiceConflict(reason string) error { return fmt.Errorf("%w: %s", ErrChoiceConflict, reason) }

// ChoiceOfferWords is the public question and ordered option labels of the pinned presentation.
type ChoiceOfferWords struct {
	Question string   `json:"question" required:"true"`
	Options  []string `json:"options" required:"true"`
}

func (words ChoiceOfferWords) matches(block askBlock) bool {
	if words.Question != block.question || len(words.Options) != len(block.options) {
		return false
	}
	for i, option := range block.options {
		if words.Options[i] != option.Label {
			return false
		}
	}
	return true
}

type heldChoiceOffer struct {
	model.ChoiceOffer
	wording string
	state   string
	ask     *string
	stopped bool
}

const choiceOpeningScope = `opening.type = 'ask.opened' and opening.issue_key = c.issue_key
	and opening.payload->>'id' = c.ask_id::text
	and opening.payload->'opened_event_id' = to_jsonb(opening.id)
	and opening.payload->>'scope_artifact_id' = c.artifact_id::text
	and opening.payload->>'block_id' = c.block_id
	and opening.payload->'choice_offer' @> jsonb_build_object(
		'study_id', c.study_id, 'generation', c.generation, 'artifact_id', c.artifact_id,
		'block_id', c.block_id, 'presentation_sha256', c.presentation_sha256)`

func stoppedChoiceStudies(ctx context.Context, tx pgx.Tx, issueKey string, studies []string) (map[string]bool, error) {
	stopped := make(map[string]bool, len(studies))
	if len(studies) == 0 {
		return stopped, nil
	}
	rows, err := tx.Query(ctx, `select c.study_id::text, c.wording_sha256, reply.created_at, reply.payload
		from choice_offers c
		join events reply on reply.issue_key = c.issue_key and reply.payload->>'id' = c.ask_id::text
		join events opening on opening.id = (reply.payload->>'opened_event_id')::bigint and `+choiceOpeningScope+`
		where c.issue_key = $1 and c.study_id::text = any($2)
			and reply.type = 'ask.answered' and reply.id > opening.id
			and reply.payload->>'scope_artifact_id' = c.artifact_id::text
			and reply.payload->>'block_id' = c.block_id
			and reply.payload->>'restored' is null
			and reply.actor->>'kind' = 'user' and reply.actor->>'act' is null
			and reply.actor->>'id' <> '' and reply.actor->>'id' = reply.payload->'answer'->>'user'
			and reply.payload->'answer'->>'act' is null`, issueKey, studies)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var study, wording string
		var at time.Time
		var reply model.AskEventPayload
		if err := rows.Scan(&study, &wording, &at, &reply); err != nil {
			return nil, err
		}
		words := askBlock{question: reply.Question, options: reply.Options, multiple: reply.Multiple, urgency: reply.Urgency}
		if !stopped[study] && reply.Answer != nil && reply.Answer.At.Equal(at) &&
			choiceBlockFingerprint(words) == wording && choiceAnswerStops(*reply.Answer) {
			stopped[study] = true
		}
	}
	return stopped, rows.Err()
}

func choiceAnswerStops(answer model.AskAnswer) bool {
	if slices.Contains(answer.Selected, "Stop without choosing") {
		return true
	}
	if answer.Text == nil {
		return false
	}
	fold := cases.Fold()
	// Match the Choice client's Python splitlines, strip and casefold.
	for _, line := range strings.FieldsFunc(*answer.Text, func(r rune) bool {
		return strings.ContainsRune("\n\r\v\f\x1c\x1d\x1e\u0085\u2028\u2029", r)
	}) {
		word := strings.TrimFunc(line, func(r rune) bool {
			return unicode.IsSpace(r) || r == '\x1f'
		})
		if strings.TrimSuffix(fold.String(word), ".") == "stop" {
			return true
		}
	}
	return false
}

// ChoiceAskStops reports the registered asks among askIDs and whether their studies stopped.
func ChoiceAskStops(ctx context.Context, tx pgx.Tx, issueKey string, askIDs []string) (map[string]bool, error) {
	if len(askIDs) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select ask_id::text, study_id::text
		from choice_offers where issue_key = $1 and ask_id = any($2::uuid[])`, issueKey, askIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	studyOf := make(map[string]string)
	var studies []string
	for rows.Next() {
		var ask, study string
		if err := rows.Scan(&ask, &study); err != nil {
			return nil, err
		}
		studyOf[ask] = study
		if !slices.Contains(studies, study) {
			studies = append(studies, study)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	stopped, err := stoppedChoiceStudies(ctx, tx, issueKey, studies)
	if err != nil {
		return nil, err
	}
	asks := make(map[string]bool, len(studyOf))
	for ask, study := range studyOf {
		asks[ask] = stopped[study]
	}
	return asks, nil
}

func documentChoiceOffers(ctx context.Context, tx pgx.Tx, issueKey, artifactID string) (map[string]heldChoiceOffer, error) {
	rows, err := tx.Query(ctx, `select study_id::text, generation, block_id, presentation_sha256,
		wording_sha256, state, ask_id::text
		from choice_offers where issue_key = $1 and artifact_id = $2`, issueKey, artifactID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	held := map[string]heldChoiceOffer{}
	var studies []string
	for rows.Next() {
		var offer heldChoiceOffer
		if err := rows.Scan(&offer.StudyID, &offer.Generation, &offer.BlockID, &offer.PresentationSHA256,
			&offer.wording, &offer.state, &offer.ask); err != nil {
			return nil, err
		}
		offer.ArtifactID = artifactID
		held[offer.BlockID] = offer
		if !slices.Contains(studies, offer.StudyID) {
			studies = append(studies, offer.StudyID)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	stopped, err := stoppedChoiceStudies(ctx, tx, issueKey, studies)
	if err != nil {
		return nil, err
	}
	for id, offer := range held {
		offer.stopped = stopped[offer.StudyID]
		held[id] = offer
	}
	return held, nil
}

func choiceBlockFingerprint(block askBlock) string {
	options := make([][2]string, len(block.options))
	for i, option := range block.options {
		options[i] = [2]string{option.Label, option.Description}
	}
	wording, _ := json.Marshal(struct {
		Question string
		Options  [][2]string
		Multiple bool
		Urgency  string
	}{block.question, options, block.multiple, block.urgency})
	digest := sha256.Sum256(wording)
	return hex.EncodeToString(digest[:])
}

func choiceBlockAt(tree *pmdoc.Node, blockID string) (*pmdoc.Node, bool) {
	var found *pmdoc.Node
	unique := true
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.ID() == blockID {
			if found != nil {
				unique = false
			}
			found = node
		}
		return unique
	})
	return found, unique
}

func choiceBlockOf(tree *pmdoc.Node, blockID string) (askBlock, error) {
	node, unique := choiceBlockAt(tree, blockID)
	if !unique || node == nil || node.Type != "ask" {
		return askBlock{}, choiceConflict("the exact registered ask block is missing or ambiguous")
	}
	if err := readAskBlockStrictly(node); err != nil {
		return askBlock{}, choiceConflict(err.Error())
	}
	return parseAskBlock(node)
}

func (l *Ledger) choiceOwner(ctx context.Context, issueKey, artifactID string) (artifactOwner, error) {
	var belongs bool
	if err := l.tx.QueryRow(ctx, `select exists(select 1 from artifacts where id = $1 and issue_key = $2 and kind = 'doc')`, artifactID, issueKey).Scan(&belongs); err != nil {
		return artifactOwner{}, err
	}
	if !belongs {
		return artifactOwner{}, choiceConflict("the offer document does not belong to this issue")
	}
	owner, open, err := lockArtifactOwner(ctx, l.tx, artifactID)
	if err != nil {
		return artifactOwner{}, err
	}
	if !open || owner.Removed || owner.Retired {
		return artifactOwner{}, choiceConflict("the offer document is unavailable")
	}
	return owner, nil
}

// RegisterChoiceOffer reserves a new block before any ordinary document settlement can open it.
func (l *Ledger) RegisterChoiceOffer(ctx context.Context, issueKey string, offer model.ChoiceOffer, words ChoiceOfferWords, markdown string, actor model.Actor) error {
	if _, err := l.choiceOwner(ctx, issueKey, offer.ArtifactID); err != nil {
		return err
	}
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		return choiceConflict(err.Error())
	}
	block, err := choiceBlockOf(tree, offer.BlockID)
	if err != nil {
		return err
	}
	if !words.matches(block) {
		return choiceConflict("the registered block differs from the intended question or option labels")
	}
	if err := l.service.JoinWrite(ctx, offer.ArtifactID); err != nil {
		return err
	}
	live, err := l.service.docTree(ctx, offer.ArtifactID)
	if err != nil {
		return err
	}
	if node, _ := choiceBlockAt(live, offer.BlockID); node != nil {
		return choiceConflict("register a fresh block before rendering it")
	}
	var used bool
	if err := l.tx.QueryRow(ctx, `select exists(select 1 from asks where block_artifact_id = $1 and block_id = $2)
		or exists(select 1 from choice_offers where artifact_id = $1 and block_id = $2)`, offer.ArtifactID, offer.BlockID).Scan(&used); err != nil {
		return err
	}
	if used {
		return choiceConflict("the offer block already has a history")
	}
	var previous int64
	var founder model.Actor
	err = l.tx.QueryRow(ctx, `select generation, registered_by from choice_offers
		where issue_key = $1 and study_id = $2 order by generation desc limit 1`, issueKey, offer.StudyID).Scan(&previous, &founder)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if offer.Generation != previous+1 || (previous != 0 && !founder.SameAs(actor)) {
		return choiceConflict("the offer must be the next generation registered by this study's actor")
	}
	state := "staged"
	if previous == 0 {
		state = "current"
	}
	_, err = l.tx.Exec(ctx, `insert into choice_offers
		(issue_key, study_id, generation, artifact_id, block_id, presentation_sha256, wording_sha256, registered_by, state)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, issueKey, offer.StudyID, offer.Generation,
		offer.ArtifactID, offer.BlockID, offer.PresentationSHA256, choiceBlockFingerprint(block), actor, state)
	return err
}

// OpenChoiceOffer opens the checked block and, when requested, retires an unopened predecessor.
func (l *Ledger) OpenChoiceOffer(ctx context.Context, issueKey string, receipt *model.ChoiceOfferEvent, words ChoiceOfferWords, replace bool, actor model.Actor) (string, *model.Event, error) {
	offer := receipt.ChoiceOffer
	owner, err := l.choiceOwner(ctx, issueKey, offer.ArtifactID)
	if err != nil {
		return "", nil, err
	}
	offers, err := documentChoiceOffers(ctx, l.tx, issueKey, offer.ArtifactID)
	if err != nil {
		return "", nil, err
	}
	held := offers[offer.BlockID]
	if held.ChoiceOffer != offer || held.ask != nil || held.stopped {
		return "", nil, choiceConflict("the intended offer is absent, already opened, or belongs to a stopped study")
	}
	var founder model.Actor
	if err := l.tx.QueryRow(ctx, `select registered_by from choice_offers where issue_key = $1 and study_id = $2 and generation = $3`,
		issueKey, offer.StudyID, offer.Generation).Scan(&founder); err != nil {
		return "", nil, err
	}
	if !founder.SameAs(actor) {
		return "", nil, choiceConflict("the request actor did not register this offer")
	}
	if receipt.PreviousGeneration == nil && held.state != "current" {
		return "", nil, choiceConflict("the offer is not current")
	}
	if err := l.service.JoinWrite(ctx, offer.ArtifactID); err != nil {
		return "", nil, err
	}
	if err := lockSettlementFence(ctx, l.tx, offer.ArtifactID); err != nil {
		return "", nil, err
	}
	latest, err := latestVersion(ctx, l.tx, offer.ArtifactID)
	if err != nil {
		return "", nil, err
	}
	receipt.DocumentSHA256 = choiceTextSHA(latest.markdown)
	tree, err := pmdoc.Parse(latest.markdown)
	if err != nil {
		return "", nil, err
	}
	block, err := choiceBlockOf(tree, offer.BlockID)
	if err != nil {
		return "", nil, err
	}
	if !words.matches(block) {
		return "", nil, choiceConflict("the registered block differs from the intended question or option labels")
	}
	live, err := l.service.docTree(ctx, offer.ArtifactID)
	if err != nil {
		return "", nil, err
	}
	liveBlock, err := choiceBlockOf(live, offer.BlockID)
	if err != nil {
		return "", nil, err
	}
	if choiceBlockFingerprint(block) != held.wording || choiceBlockFingerprint(liveBlock) != held.wording {
		return "", nil, choiceConflict("the stored or live ask wording differs from the registered offer")
	}
	read, err := readBlockAsks(ctx, l.tx, offer.ArtifactID, &owner, []askBlock{block}, copiedAskSources)
	if err != nil {
		return "", nil, err
	}
	_, exists := read.rows[block.id]
	_, copied := read.sources[block.id]
	if exists || copied {
		return "", nil, choiceConflict("the offer names an existing ask block")
	}
	if receipt.PreviousGeneration != nil {
		if err := l.advanceChoice(ctx, issueKey, offer, held, *receipt.PreviousGeneration, replace); err != nil {
			return "", nil, err
		}
	}
	return l.publishChoiceBlock(ctx, owner, block, tree, latest.Number, receipt, actor)
}

func (l *Ledger) advanceChoice(ctx context.Context, issueKey string, offer model.ChoiceOffer, held heldChoiceOffer, previous int64, replace bool) error {
	if held.state != "staged" || previous >= offer.Generation {
		return choiceConflict("the replacement is not a staged successor")
	}
	if replace {
		if err := l.checkChoicePredecessor(ctx, issueKey, offer.StudyID, previous); err != nil {
			return err
		}
	}
	state, condition := "retired", "ask_id is null"
	if !replace {
		state, condition = "past", "exists(select 1 from asks where id = ask_id and state = 'answered')"
	}
	changed, err := l.tx.Exec(ctx, `update choice_offers set state = $4 where issue_key = $1 and study_id = $2
		and state = 'current' and generation = $3 and `+condition, issueKey, offer.StudyID, previous, state)
	if err != nil {
		return err
	}
	if changed.RowsAffected() != 1 {
		return choiceConflict("the stated predecessor is no longer eligible")
	}
	_, err = l.tx.Exec(ctx, `update choice_offers set state = 'current' where issue_key = $1 and study_id = $2 and generation = $3`,
		issueKey, offer.StudyID, offer.Generation)
	return err
}

func (l *Ledger) checkChoicePredecessor(ctx context.Context, issueKey, studyID string, generation int64) error {
	var document, blockID, wording string
	err := l.tx.QueryRow(ctx, `select artifact_id::text, block_id, wording_sha256 from choice_offers
		where issue_key = $1 and study_id = $2 and generation = $3 and state = 'current' and ask_id is null`,
		issueKey, studyID, generation).Scan(&document, &blockID, &wording)
	if errors.Is(err, pgx.ErrNoRows) {
		return choiceConflict("the stated predecessor is no longer eligible")
	}
	if err != nil {
		return err
	}
	owner, err := l.choiceOwner(ctx, issueKey, document)
	if err != nil {
		return err
	}
	if err := l.service.JoinWrite(ctx, document); err != nil {
		return err
	}
	if err := lockSettlementFence(ctx, l.tx, document); err != nil {
		return err
	}
	tree, err := l.service.docTree(ctx, document)
	if err != nil {
		return err
	}
	block, err := choiceBlockOf(tree, blockID)
	if err != nil {
		return err
	}
	if choiceBlockFingerprint(block) != wording {
		return choiceConflict("the live predecessor wording differs from the registered offer")
	}
	read, err := readBlockAsks(ctx, l.tx, document, &owner, []askBlock{block}, copiedAskSources)
	if err != nil {
		return err
	}
	_, opened := read.rows[blockID]
	_, copied := read.sources[blockID]
	if opened || copied {
		return choiceConflict("the predecessor is no longer an unopened draft in its registered document")
	}
	return nil
}

func recordChoiceAsk(ctx context.Context, tx pgx.Tx, offer model.ChoiceOffer, askID string) error {
	return write(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue("record the registered offer's opening", `update choice_offers set ask_id = $3
			where artifact_id = $1 and block_id = $2 and state = 'current' and ask_id is null`,
			offer.ArtifactID, offer.BlockID, askID).Exec(func(tag pgconn.CommandTag) error {
			if tag.RowsAffected() != 1 {
				return choiceConflict("the offer lost its current generation before opening")
			}
			return nil
		})
		return nil
	})
}

func choiceTextSHA(markdown string) string {
	digest := sha256.Sum256([]byte(markdown))
	return hex.EncodeToString(digest[:])
}

func (l *Ledger) publishChoiceBlock(ctx context.Context, owner artifactOwner, block askBlock, tree *pmdoc.Node, version int, receipt *model.ChoiceOfferEvent, actor model.Actor) (string, *model.Event, error) {
	artifactID := receipt.ArtifactID
	ask, opening, changes, err := l.service.planNewBlockAsk(ctx, l.tx, artifactID, owner, block, actor)
	if err != nil {
		return "", nil, err
	}
	if err := recordChoiceAsk(ctx, l.tx, receipt.ChoiceOffer, ask.ID); err != nil {
		return "", nil, err
	}
	receipt.DocumentVersion = version
	payload := model.NewAskEventPayload(ask, changes, artifactID)
	payload.ChoiceOffer = receipt
	event := documentAskEvent(owner, artifactID, "ask.opened", actor, payload)
	reconciled := settlementReconciliation{opened: map[string]string{block.id: ask.ID}, events: []model.Event{event}}
	_, offsets, err := renderTreeWithOffsets(tree)
	if err != nil {
		return "", nil, err
	}
	if err := reconciled.writeOpenedAskTies(ctx, l.tx, artifactID, version, tree, offsets); err != nil {
		return "", nil, err
	}
	appended := new(model.Event)
	err = l.Queue(func(b *store.WriteBatch) error {
		if err := l.service.events.QueueAppendWithLogins(b, reconciled.events[0], settlementEventLogins(event), func(written model.Event) {
			*appended = written
			l.events = append(l.events, written)
		}); err != nil {
			return err
		}
		refs.QueueStamp(b, "ask", ask.ID)
		graphstore.QueueCaused(b, *opening.node, graphstore.LatestEvent)
		graphstore.QueueCaused(b, *opening.followed, graphstore.LatestEvent)
		if ties, found := reconciled.openedTies[ask.ID]; found {
			graphstore.QueueCaused(b, ties, graphstore.LatestEvent)
		}
		return nil
	})
	return ask.ID, appended, err
}
