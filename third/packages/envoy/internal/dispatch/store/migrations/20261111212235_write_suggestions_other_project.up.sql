-- replaces: 20261111212235_write_suggestions_other_project.up.sql sha256:7ebceff136c1da98dbc5e6312e4a4b65d6db2bd7319c802acc1903d60eec7284
-- replaces: 20261111212235_write_suggestions_other_project.up.sql sha256:e255606c31f3376918b74f06fc6114c93c25d46cf90144b19b03cc6a14585dc4
-- replaces: 20261111212235_write_suggestions_other_project.up.sql sha256:907797aa1b2b0022b56c2a3c581a5dcdfd0b731183c959cf605d1ad9ba1d3214
alter table write_suggestions
    drop constraint write_suggestions_role_check,
    add constraint write_suggestions_role_check check (role in ('related', 'decision', 'other_project')) not valid;
