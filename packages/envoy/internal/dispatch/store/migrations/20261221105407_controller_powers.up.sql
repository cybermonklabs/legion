-- A controller binding proves who may stop work even when the deployment does not grant P0.
-- Old publications existed only for P0-enabled deployments.
alter table project_controllers add column p0_enabled boolean not null default true;
