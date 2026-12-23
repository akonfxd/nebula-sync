-- Why the last poll of a member failed, cleared by the next one that answers:
-- a peer that is down shows as down at once, not only after the stale window.
ALTER TABLE cluster_member ADD COLUMN poll_error TEXT NOT NULL DEFAULT '';
ALTER TABLE cluster_member ADD COLUMN poll_failed_at TEXT;
