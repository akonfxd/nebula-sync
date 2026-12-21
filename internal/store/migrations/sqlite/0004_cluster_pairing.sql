ALTER TABLE cluster_member ADD COLUMN token_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE cluster_member ADD COLUMN scope TEXT NOT NULL DEFAULT '[]';

CREATE INDEX cluster_member_token_hash ON cluster_member (token_hash);

CREATE TABLE cluster_join_code (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    code_hash  TEXT    NOT NULL UNIQUE,
    scope      TEXT    NOT NULL DEFAULT '[]',
    priority   INTEGER NOT NULL DEFAULT 0,
    created_at TEXT    NOT NULL,
    expires_at TEXT    NOT NULL,
    used_at    TEXT
);
