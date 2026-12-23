// Package natsholdwire keeps the broker's stored row distinct from its transaction's effective
// phase: an effective projection must never replace fields covered by the operator's signature.
package natsholdwire

// Row is the stored row, also used by write and conflict answers without read metadata.
type Row struct {
	// The generation covered by the operator's signature.
	Gen int64 `json:"gen"`
	// The stored signed phase: released, prepare or held.
	Phase string `json:"phase"`
	// The hold id covered by the operator's signature.
	HoldID string `json:"hold_id"`
	// Why the operator wrote the row.
	Reason string `json:"reason"`
	// When the database stored the row, RFC3339Nano UTC.
	UpdatedAt string `json:"updated_at"`
	// The operator account that wrote the row.
	UpdatedBy string `json:"updated_by"`
	// The operator's signing time, RFC3339Nano UTC.
	SignedAt string `json:"signed_at"`
	// The signature over the stored generation, phase, hold id and signing time.
	Sig string `json:"sig"`
}

// Effective is separate from Row because its projection is not a stored signed field.
type Effective struct {
	// The phase evaluated by the broker: released, prepare or held.
	Phase string `json:"effective_phase"`
	// Empty for an ordinary projection, bound for a verified bound release.
	Reason string `json:"effective_reason"`
	// The evaluated phase's instant, RFC3339Nano UTC.
	At string `json:"effective_at"`
}

// Read pairs the stored signed fields and effective projection with one database transaction.
type Read struct {
	Row
	// Database now() in the transaction that selected the row, RFC3339Nano UTC.
	Now string `json:"now"`
	Effective
}

// NoRow distinguishes an absent hold from an old broker that cannot report its hold-read switch.
type NoRow struct {
	// The no_row refusal code.
	Error string `json:"error"`
	// Why no row was answered.
	Message string `json:"message"`
	// Whether callout reads the hold; nil means missing evidence, never false.
	HoldRead *bool `json:"hold_read"`
}
