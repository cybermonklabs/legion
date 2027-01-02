-- The release before's admission: the insert into server_processes of processes.admit at main 71324478 (packages/envoy/internal/dispatch/processes/processes.go).
		insert into server_processes (instance, commit, dashboard_build, signing_keys,
			schema_version, schema_creatable, embedder_identity, file_store, owner_lock_protocol,
			legion_state_intake)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		on conflict (instance) do update set heartbeat_at = now()
