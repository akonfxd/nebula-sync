-- An administrator's answer to a tie: which member keeps a name two equal priorities claim.
-- Keyed by member name, the same identity the merge goes by; a revoked member's answer is ignored.
CREATE TABLE cluster_decision (
    kind       TEXT NOT NULL CHECK (kind IN ('hosts', 'cnameRecords')),
    name       TEXT NOT NULL,
    member     TEXT NOT NULL,
    decided_at TEXT NOT NULL,
    PRIMARY KEY (kind, name)
);

-- A record on the primary that no cluster member put there, waiting to be adopted or dismissed.
-- Rewritten by every apply, so a record removed by hand stops asking.
CREATE TABLE cluster_local_record (
    kind          TEXT    NOT NULL CHECK (kind IN ('hosts', 'cnameRecords')),
    value         TEXT    NOT NULL,
    first_seen_at TEXT    NOT NULL,
    dismissed     BOOLEAN NOT NULL DEFAULT FALSE,
    PRIMARY KEY (kind, value)
);
