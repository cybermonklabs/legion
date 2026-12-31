-- replaces: 20261114081434_delivery_queued_state.up.sql sha256:dc0ccd022d2dcfc25ce10382292e3aeda6dd625d277ff9ff5dea0d5f8f4cd1ca
-- replaces: 20261114081434_delivery_queued_state.up.sql sha256:beeef3679bc6d6b1f6f6b9f1f8b22c05ce38973a96acac2af18c84cdac9bb825
-- replaces: 20261114081434_delivery_queued_state.up.sql sha256:44698c468c8a69a7787aa54f6a7be2d6783363e2e0e664a53b865f71083c7b4b
-- replaces: 20261114081434_delivery_queued_state.up.sql sha256:d3d9aaf9d2f8037132f208de22db8e2785f91d704dfe91565a6798dd80a68f8b
-- replaces: 20261114081434_delivery_queued_state.up.sql sha256:c2137a8663ec03df4c704ac29c23eb749d4bfc3ac32be8621cfe2984e74c32e5
-- Rolling back past this migration is an image rollback alone
-- while no row carries 'queued'; once one does, the checks have to be widened again by hand
-- before an earlier set is restored.
alter table comment_deliveries
  drop constraint comment_deliveries_state_check,
  add constraint comment_deliveries_state_check
    check (state in ('pending', 'sent', 'queued', 'failed')) not valid;

alter table message_deliveries
  drop constraint message_deliveries_state_check,
  add constraint message_deliveries_state_check
    check (state in ('pending', 'sent', 'queued', 'failed')) not valid,
  add column connected_only text,
  add constraint message_deliveries_connected_only_check
    check (connected_only = 'connected_only') not valid;
