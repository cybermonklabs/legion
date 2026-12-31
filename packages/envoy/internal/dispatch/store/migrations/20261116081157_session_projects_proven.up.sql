-- replaces: 20261116081157_session_projects_proven.up.sql sha256:c945590efd3c3a9b99fca96668210ec6b974774ceafb9a96c67504d9041bb748
-- Empties session_projects and session_projects_filled, for a database in which an earlier build
-- wrote pairs by another rule. 20261231020937_session_projects_writers writes both tables: a pair
-- says that an act named the session, not that a credential proved it
-- (packages/envoy/ARCHITECTURE.md, Invariants).
delete from session_projects;
delete from session_projects_filled;
