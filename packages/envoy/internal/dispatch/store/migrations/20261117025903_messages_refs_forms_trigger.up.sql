-- replaces: 20261117025903_messages_refs_forms_trigger.up.sql sha256:dcaade15fa6c5f194011c8fffe7f542279d07ac040c7385ba7a6f86924c6398e
-- replaces: 20261117025903_messages_refs_forms_trigger.up.sql sha256:72f5c0be9578655c6a9514de472b5c2aba93bc903a9fc6c6dc75367583b96049
-- replaces: 20261117025903_messages_refs_forms_trigger.up.sql sha256:1057173ed939966d29f333ad6b763da56146399c669e6a9d60c3ff1326f3f144
create trigger messages_refs_forms_owed after insert or update of body on messages
  for each row when (new.issue_key is not null) execute function refs_forms_owe('message');
