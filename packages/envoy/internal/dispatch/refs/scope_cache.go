package refs

import (
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ScopeAccessEvidence binds a published revision and its snapshot's listener phase. Pending
// sources resolve through the caller's scope reader; no provisional publication is trusted.
func ScopeAccessEvidence(kind, id, viewer string) string {
	required := `true`
	if viewer != "" {
		required = access.SessionAccessRequired("dependent.session_id", viewer)
	}
	return `(select row(coalesce((select s.revision from public.scope_cache_sources s where s.source_kind=` + kind + ` and s.source_key=(` + id + `)::text),0),
		` + store.ScopeCacheIdentitySQL + `, ` + store.ScopeCacheSourceDirtySQL(kind, id) + `,
		exists(select from public.scope_cache_sessions dependent join public.scope_cache_sources s
			on (s.source_kind,s.source_key,s.publication)=(dependent.source_kind,dependent.source_key,dependent.publication)
			where dependent.source_kind=` + kind + ` and dependent.source_key=(` + id + `)::text
			and dependent.generation=(select generation from scope_trust) and dependent.listed and ` + required + `
			and coalesce((` + access.LiveRosterSQL() + `) ? dependent.session_id,false)))::text)`
}

// ScopePendingEvidence resolves each affected source in the validation snapshot, even when
// the same pending fact survived since the caller's previous answer.
func ScopePendingEvidence(kind, id, reader string) string {
	return `(case when ` + store.ScopeCacheSourceDirtySQL(kind, id) + ` then ` +
		ScopeColumnByKind(kind, id, reader) + ` end)`
}

func scopeCacheSessionOwner(kind, key, viewer string) string {
	return `dependent.owner_kind=` + kind + ` and dependent.owner_key=(` + key + `)::text
		and dependent.source_kind='comment' and dependent.generation=(select generation from scope_trust)
		and dependent.listed and ` + access.SessionAccessRequired("dependent.session_id", viewer)
}

// ScopeCacheOwnerPhase reads only the indexed session-dependent sources of one comment owner.
func ScopeCacheOwnerPhase(ownerKind, ownerKey, viewer string) string {
	return `exists(select from public.scope_cache_sessions dependent join public.scope_cache_sources s
		on (s.source_kind,s.source_key,s.publication)=(dependent.source_kind,dependent.source_key,dependent.publication)
		where ` + scopeCacheSessionOwner(ownerKind, ownerKey, viewer) + `
		and coalesce((` + access.LiveRosterSQL() + `) ? dependent.session_id,false))`
}

// ScopeCacheOwnerAffected identifies rows whose temporal input must be resolved again.
func ScopeCacheOwnerAffected(ownerKind, ownerKey, viewer string) string {
	return `select distinct dependent.source_key from public.scope_cache_sessions dependent join public.scope_cache_sources s
		on (s.source_kind,s.source_key,s.publication)=(dependent.source_kind,dependent.source_key,dependent.publication)
		where ` + scopeCacheSessionOwner(ownerKind, ownerKey, viewer)
}

var ScopeCacheReadySQL = store.ScopeCacheReadySQL
