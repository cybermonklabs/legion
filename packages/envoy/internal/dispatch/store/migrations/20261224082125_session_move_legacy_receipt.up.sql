-- An exact legacy retry must return its original evidence even after the new session registers.
alter table session_moves
    add column legacy_source_sandbox_uid uuid,
    add column prior_registration_principal text,
    add column prior_registration_key_thumbprint text,
    add constraint session_moves_legacy_receipt_check check (
        (legacy_source_sandbox_uid is null or (consumed_at is not null and legacy_source_sandbox_uid <> sandbox_uid))
        and (
            (prior_registration_principal is null and prior_registration_key_thumbprint is null)
            or (
                legacy_source_sandbox_uid is not null
                and coalesce(prior_registration_principal, '') <> ''
                and coalesce(prior_registration_key_thumbprint, '') <> ''
            )
        )
    ) not valid;
