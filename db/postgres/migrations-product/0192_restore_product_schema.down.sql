-- Keep legacy invariants on rollback: upgraded databases already owned these
-- objects at version 191. Earlier product migrations drop their owning tables.
SELECT 1;
