-- The release before's admission: the statement of processes.admit at main 71324478 (packages/envoy/internal/dispatch/processes/processes.go), verbatim.
		with registered as (
			insert into server_processes (instance, commit, dashboard_build, signing_keys,
				schema_version, schema_creatable, embedder_identity, file_store, owner_lock_protocol,
				legion_state_intake)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			on conflict (instance) do update set heartbeat_at = now()
			returning instance
		), keywords as (
			insert into server_process_keyword_spec_vectors (instance, keyword_spec_vectors)
			select instance, $11::integer from registered
			on conflict (instance) do nothing
		)
		insert into server_process_excerpts_owed_by_document (instance)
		select instance from registered
		on conflict (instance) do nothing
