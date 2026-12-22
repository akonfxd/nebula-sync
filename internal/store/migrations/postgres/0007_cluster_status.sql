-- What a peer last said about itself. One row per member, replaced whole: a
-- status cannot be recomputed here, so the last one received is kept, and kept
-- when the site goes quiet.
CREATE TABLE cluster_member_status (
    member_id    BIGINT  PRIMARY KEY REFERENCES cluster_member (id) ON DELETE CASCADE,
    version      TEXT    NOT NULL DEFAULT '',
    generation   BIGINT  NOT NULL DEFAULT 0,
    peers        INTEGER NOT NULL DEFAULT 0,
    published    TEXT    NOT NULL DEFAULT '{}',
    has_run      BOOLEAN NOT NULL DEFAULT FALSE,
    run_at       TEXT,
    run_ms       BIGINT  NOT NULL DEFAULT 0,
    run_source   TEXT    NOT NULL DEFAULT '',
    run_success  BOOLEAN NOT NULL DEFAULT FALSE,
    run_error    TEXT    NOT NULL DEFAULT '',
    replicas     INTEGER NOT NULL DEFAULT 0,
    replicas_bad INTEGER NOT NULL DEFAULT 0,
    received_at  TEXT    NOT NULL
);
