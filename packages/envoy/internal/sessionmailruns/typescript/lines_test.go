package typescript_test

import (
	"bytes"
	"encoding/json"
	"fmt"
)

type order struct {
	Do  string  `json:"do"`
	Now float64 `json:"now"`

	Seed     uint32              `json:"seed,omitempty"`
	Session  string              `json:"session,omitempty"`
	Process  string              `json:"process,omitempty"`
	Presence string              `json:"presence,omitempty"`
	Saved    *savedWords         `json:"saved,omitempty"`
	Conn     int                 `json:"conn"`
	Rights   *scope              `json:"rights,omitempty"`
	Context  string              `json:"context,omitempty"`
	Headers  map[string][]string `json:"headers,omitempty"`
	Body     []byte              `json:"body,omitempty"`
	Changes  []change            `json:"changes"`
	Within   *float64            `json:"within,omitempty"`
	Call     int                 `json:"call"`
	Give     int                 `json:"give"`
	Save     int                 `json:"save"`
	Whole    int                 `json:"whole"`
	Taken    bool                `json:"taken"`
	Word     string              `json:"word,omitempty"`
	Failed   bool                `json:"failed"`
	Known    bool                `json:"known"`
}

type scope struct {
	Scope             string   `json:"scope"`
	ReadOnly          bool     `json:"read_only"`
	ApproveOnly       bool     `json:"approve_only"`
	Projects          []string `json:"projects"`
	Owner             string   `json:"owner,omitempty"`
	BindingGeneration uint64   `json:"binding_generation"`
	OnBehalfOf        string   `json:"on_behalf_of"`
}

type change struct {
	ID          string `json:"id"`
	Topic       string `json:"topic"`
	Kind        string `json:"kind"`
	WasFollowed bool   `json:"wasFollowed,omitempty"`
}

type listAt struct {
	LogID   string `json:"logId"`
	ListSeq uint64 `json:"listSeq"`
	Write   string `json:"write"`
}

type savedList struct {
	Topics []string `json:"topics"`
	At     listAt   `json:"at"`
}

type savedWords struct {
	Changes         []change   `json:"changes"`
	ListConfirmedAt float64    `json:"listConfirmedAt"`
	IsNew           bool       `json:"isNew"`
	ListWasAsked    bool       `json:"listWasAsked"`
	ProjectRecord   string     `json:"projectRecord,omitempty"`
	PathChangeSaved string     `json:"pathChangeSaved,omitempty"`
	SavedList       *savedList `json:"savedList,omitempty"`
}

type act struct {
	Do      string   `json:"do"`
	Next    *float64 `json:"next"`
	Number  int      `json:"number"`
	Status  *status  `json:"status"`
	Call    int      `json:"call"`
	Conn    int      `json:"conn"`
	Verb    string   `json:"verb"`
	Context string   `json:"context"`
	Body    string   `json:"body"`
	Give    int      `json:"give"`
	Item    *item    `json:"item"`
	Save    int      `json:"save"`
	News    *news    `json:"news"`
	Whole   int      `json:"whole"`
	Notice  *notice  `json:"notice"`
	Text    string   `json:"text"`
}

type mailCopy struct {
	Session           string            `json:"session"`
	Seq               uint64            `json:"seq"`
	Before            uint64            `json:"before"`
	LogID             string            `json:"log_id"`
	LogSeq            uint64            `json:"log_seq"`
	ListSeq           uint64            `json:"list_seq"`
	MessageID         string            `json:"message_id"`
	Kind              string            `json:"kind"`
	HandledElsewhere  string            `json:"handled_elsewhere"`
	FirstAt           uint64            `json:"first_at"`
	PublicationDigest string            `json:"publication_digest"`
	Publisher         string            `json:"publisher"`
	MentionDedupeKeys map[string]string `json:"mention_dedupe_keys"`
	OriginSubject     string            `json:"origin_subject"`
	OriginProject     string            `json:"origin_project"`
	Body              string            `json:"body"`
}

type item struct {
	Kind      string    `json:"kind"`
	Mail      *mailCopy `json:"mail"`
	MessageID string    `json:"messageId"`
	Reason    *struct {
		Kind   string  `json:"kind"`
		Format float64 `json:"format"`
	} `json:"reason"`
	Gap *struct {
		GapID        string `json:"gap_id"`
		Kind         string `json:"kind"`
		Session      string `json:"session"`
		MailboxID    string `json:"mailbox_id"`
		LastLost     uint64 `json:"last_lost"`
		Since        uint64 `json:"since"`
		To           string `json:"to"`
		OpenStart    bool   `json:"open_start"`
		FollowsSlept bool   `json:"followsSlept"`
	} `json:"gap"`
}

type topicWord struct {
	Topic   string `json:"topic"`
	Reason  string `json:"reason"`
	Instead string `json:"instead"`
}

type news struct {
	Answered []string `json:"answered"`
	Changes  []change `json:"changes"`
	List     *struct {
		Topics    []string `json:"topics"`
		LeavesOut []struct {
			Topic string   `json:"topic"`
			What  []string `json:"what"`
		} `json:"leavesOut"`
		At listAt `json:"at"`
	} `json:"list"`
	Refused         []topicWord `json:"refused"`
	TakenOff        []topicWord `json:"takenOff"`
	TakenOn         []topicWord `json:"takenOn"`
	FollowsGone     bool        `json:"followsGone"`
	PathChangeSaved string      `json:"pathChangeSaved"`
	ListWasAsked    bool        `json:"listWasAsked"`
	ListAskIsOver   bool        `json:"listAskIsOver"`
	ProjectRecord   string      `json:"projectRecord"`
	Notices         []struct {
		Kind    string   `json:"kind"`
		Project string   `json:"project"`
		Since   *float64 `json:"since"`
		Until   *float64 `json:"until"`
	} `json:"notices"`
}

type notice struct {
	Kind      string   `json:"kind"`
	Since     float64  `json:"since"`
	Topics    []string `json:"topics"`
	MessageID string   `json:"messageId"`
	Call      string   `json:"call"`
	Project   string   `json:"project"`
	Code      string   `json:"code"`
	Field     string   `json:"field"`
	Differs   string   `json:"differs"`
}

type spot struct {
	Seq    uint64 `json:"seq"`
	LogSeq uint64 `json:"log_seq"`
	LogID  string `json:"log_id"`
}

type status struct {
	Number           spot               `json:"number"`
	Reach            uint64             `json:"reach"`
	Answered         *spot              `json:"answered"`
	MovedAt          *float64           `json:"movedAt"`
	OldestOpen       *float64           `json:"oldestOpen"`
	HandledAbove     uint64             `json:"handledAbove"`
	Live             uint64             `json:"live"`
	Page             uint64             `json:"page"`
	Dropped          uint64             `json:"dropped"`
	Reads            map[string]uint64  `json:"reads"`
	ListConfirmedAt  *float64           `json:"listConfirmedAt"`
	NothingMissingAt map[string]float64 `json:"nothingMissingAt"`
}

// readAct refuses a field that has no word here, so that nothing the library says is passed over.
func readAct(line []byte) (act, error) {
	var a act
	read := json.NewDecoder(bytes.NewReader(line))
	read.DisallowUnknownFields()
	if err := read.Decode(&a); err != nil {
		return act{}, fmt.Errorf("%w in %s", err, line)
	}
	return a, nil
}
