DROP TABLE IF EXISTS spec_change_proposals;
DROP TABLE IF EXISTS spec_chunks;
DROP TABLE IF EXISTS specs;
DROP TABLE IF EXISTS audit_log;
DROP FUNCTION IF EXISTS reject_audit_log_change();
-- The vector extension is left installed: other database objects may use it.
