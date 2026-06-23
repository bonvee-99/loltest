CREATE TABLE IF NOT EXISTS queue (
    user_id   TEXT        PRIMARY KEY,
    rank      TEXT        NOT NULL,
    queued_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    status    TEXT        NOT NULL DEFAULT 'waiting',
    match_id  TEXT
);
