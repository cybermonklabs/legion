-- Attestations name both parts of a pull request or neither. Legacy writers can still omit both.
-- NOT VALID avoids scanning workflow nodes while Dispatch serves both builds.
alter table workflow_nodes add constraint workflow_nodes_attestation_pull_request check (
  kind <> 'attestation'
  or not (attributes ?| array['repo', 'pull_request'])
  or (
    jsonb_typeof(attributes->'repo') = 'string'
    and attributes->>'repo' <> ''
    and attributes->>'repo' = lower(attributes->>'repo')
    and jsonb_typeof(attributes->'pull_request') = 'number'
    and attributes->>'pull_request' ~ '^[1-9][0-9]*$'
  ) is true
) not valid;
