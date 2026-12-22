-- A conflict or a drift the apply saw, collapsed: the same one seen again
-- counts up rather than adding a row, so a standing conflict cannot push the
-- rest of the history out.
CREATE TABLE cluster_event (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    type        TEXT    NOT NULL CHECK (type IN ('conflict', 'drift')),
    kind        TEXT    NOT NULL CHECK (kind IN ('hosts', 'cnameRecords')),
    name        TEXT    NOT NULL,
    winner      TEXT    NOT NULL DEFAULT '',
    loser       TEXT    NOT NULL DEFAULT '',
    kept        TEXT    NOT NULL DEFAULT '',
    dropped     TEXT    NOT NULL DEFAULT '',
    occurrences INTEGER NOT NULL DEFAULT 1,
    first_at    TEXT    NOT NULL,
    last_at     TEXT    NOT NULL,
    UNIQUE (type, kind, name, winner, loser, kept, dropped)
);

CREATE INDEX cluster_event_last_at ON cluster_event (last_at DESC);
