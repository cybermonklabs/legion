-- pgmigrate:non-transactional
-- replaces: 20261215080457_refs_to_block_range.up.sql sha256:81056d8e714f1568b435ad8b1190c85b148fb3329e433ee1c12272342c99bf60
-- replaces: 20261215080457_refs_to_block_range.up.sql sha256:d3875bf52922c950af079dce667a50a8233c6eb1557ffe860c639c1b6f74f16f
-- replaces: 20261215080457_refs_to_block_range.up.sql sha256:69d9d85469c9cc3bfc939adaff5d89a7fd4ccbf0350db3ea857742ad42ca1e98
create index concurrently if not exists refs_to_block_range on refs (to_kind, to_id collate "C")
    where to_kind in ('block', 'comment_block', 'message_block', 'ask_block');
