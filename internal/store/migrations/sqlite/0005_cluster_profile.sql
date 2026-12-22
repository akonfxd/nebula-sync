-- The accept side of a cluster profile: which kinds this instance takes from a
-- member. Existing rows accept everything, which is what 6.3 did unconditionally.
ALTER TABLE cluster_member ADD COLUMN accept TEXT NOT NULL DEFAULT '["hosts","cnameRecords"]';
