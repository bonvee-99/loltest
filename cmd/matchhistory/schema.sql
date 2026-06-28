CREATE TABLE IF NOT EXISTS matches (
    id           TEXT        PRIMARY KEY,
    started_at   TIMESTAMPTZ NOT NULL,
    ended_at     TIMESTAMPTZ NOT NULL,
    winning_team TEXT        NOT NULL
);

CREATE TABLE IF NOT EXISTS match_participants (
    match_id TEXT NOT NULL REFERENCES matches(id) ON DELETE CASCADE,
    user_id  TEXT NOT NULL,
    team     TEXT NOT NULL,
    kills    INT  NOT NULL,
    deaths   INT  NOT NULL,
    assists  INT  NOT NULL,
    result   TEXT NOT NULL,
    PRIMARY KEY (match_id, user_id)
);

CREATE INDEX IF NOT EXISTS idx_match_participants_user_id ON match_participants(user_id);
