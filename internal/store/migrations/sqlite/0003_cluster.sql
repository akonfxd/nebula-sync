CREATE TABLE cluster_member (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    name         TEXT    NOT NULL UNIQUE,
    url          TEXT    NOT NULL DEFAULT '',
    token_enc    TEXT    NOT NULL DEFAULT '',
    is_self      INTEGER NOT NULL DEFAULT 0,
    enabled      INTEGER NOT NULL DEFAULT 1,
    priority     INTEGER NOT NULL DEFAULT 0,
    generation   INTEGER NOT NULL DEFAULT 0,
    last_seen_at TEXT,
    created_at   TEXT    NOT NULL,
    updated_at   TEXT    NOT NULL
);

CREATE UNIQUE INDEX cluster_member_single_self ON cluster_member (is_self) WHERE is_self = 1;

CREATE TABLE cluster_record (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    kind       TEXT    NOT NULL CHECK (kind IN ('hosts', 'cnameRecords')),
    value      TEXT    NOT NULL,
    enabled    INTEGER NOT NULL DEFAULT 1,
    created_at TEXT    NOT NULL,
    updated_at TEXT    NOT NULL,
    UNIQUE (kind, value)
);

CREATE TABLE cluster_contribution (
    member_id   INTEGER NOT NULL REFERENCES cluster_member (id) ON DELETE CASCADE,
    kind        TEXT    NOT NULL CHECK (kind IN ('hosts', 'cnameRecords')),
    generation  INTEGER NOT NULL DEFAULT 0,
    payload     TEXT    NOT NULL DEFAULT '[]',
    received_at TEXT    NOT NULL,
    PRIMARY KEY (member_id, kind)
);

CREATE TABLE cluster_footprint (
    kind       TEXT PRIMARY KEY CHECK (kind IN ('hosts', 'cnameRecords')),
    payload    TEXT NOT NULL DEFAULT '[]',
    written_at TEXT NOT NULL
);
