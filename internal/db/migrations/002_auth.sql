-- Hashes are kept separately from the key metadata exposed to the operator.
CREATE TABLE api_keys (
    id INTEGER PRIMARY KEY,
    hash BLOB NOT NULL UNIQUE,
    prefix TEXT NOT NULL,
    name TEXT NOT NULL,
    note TEXT NOT NULL DEFAULT '',
    groups_json TEXT NOT NULL,
    origins_json TEXT NOT NULL,
    rate_limit INTEGER NOT NULL CHECK(rate_limit > 0),
    enabled INTEGER NOT NULL DEFAULT 1,
    created INTEGER NOT NULL,
    last_used INTEGER,
    expires INTEGER
);
CREATE TABLE policies (
    grp TEXT PRIMARY KEY,
    mode TEXT NOT NULL CHECK(mode IN ('key','public'))
);
INSERT INTO policies (grp,mode) VALUES ('tiles','key'),('routing','key'),('elevation','key'),('geocode','key');
INSERT INTO settings (name,value) VALUES ('public_rate_limit','1200'), ('cors_origins','[]');
