-- Profile service schema. Mounted into the postgres container's init dir,
-- so it runs automatically the first time the DB volume is created.
CREATE EXTENSION IF NOT EXISTS pgcrypto;

CREATE TABLE IF NOT EXISTS users (
    id       UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    username TEXT NOT NULL,
    rank     TEXT NOT NULL
);
