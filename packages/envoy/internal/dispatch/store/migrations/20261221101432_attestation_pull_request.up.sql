-- An attestation that names a pull request is a node of kind pull_request_attestation, which
-- states both parts of the pull request or, while its first write makes it, neither. An attestation
-- of kind attestation names no pull request. Every earlier Dispatch reads only kind attestation, so
-- a build rolled back below this one lists no named attestation, rather than listing each as a
-- verdict without a pull request, which a reader would count for the task's own pull request.
-- NOT VALID avoids scanning workflow nodes while Dispatch serves both builds.
alter table workflow_nodes add constraint workflow_nodes_attestation_pull_request check (
  case kind
    when 'attestation' then not (attributes ?| array['repo', 'pull_request'])
    when 'pull_request_attestation' then not (attributes ?| array['repo', 'pull_request']) or (
      jsonb_typeof(attributes->'repo') = 'string'
      and attributes->>'repo' <> ''
      and attributes->>'repo' = lower(attributes->>'repo')
      and jsonb_typeof(attributes->'pull_request') = 'number'
      and attributes->>'pull_request' ~ '^[1-9][0-9]*$'
    ) is true
    else true
  end
) not valid;
