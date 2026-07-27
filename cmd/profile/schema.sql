-- Human-readable incrementing player ids (1, 2, 3, ...). Stored as TEXT so the
-- value flows unchanged through the other services, which all treat user_id as
-- an opaque string.
CREATE SEQUENCE IF NOT EXISTS users_id_seq;

CREATE TABLE IF NOT EXISTS users (
    id       TEXT PRIMARY KEY DEFAULT nextval('users_id_seq')::text,
    username TEXT NOT NULL,
    rank     TEXT NOT NULL
);
