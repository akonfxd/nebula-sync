-- One row, like schedule. The threshold a member is called stale past belongs
-- where the label is shown, not where last_seen_at is written.
CREATE TABLE cluster_setting (
    id                  INTEGER PRIMARY KEY CHECK (id = 1),
    stale_after_minutes INTEGER NOT NULL DEFAULT 360
);

INSERT INTO cluster_setting (id) VALUES (1);
