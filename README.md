# Loltest

A microservice game backend in Go - matchmaking, presence, profiles, and match
history - with a built-in load-test harness that simulates thousands of
concurrent players. Inspired by Riot's writeup on
[scalability and load testing Valorant](https://www.riotgames.com/en/news/scalability-and-load-testing-valorant).

> **Status: active WIP.** The core services below are built and run end to end
> under Docker Compose. I'm actively extending it - see [Roadmap](#roadmap).

## What it does

A party of players queues for a ranked match. Matchmaking groups same-rank
players into a match, the game service stands up a session and runs it to
completion, and results are dumped to match history. The harness drives the
whole thing under load.

```
                       ┌─────────────┐
        players ─────▶ │  matchmaking│ ──forms match──▶ ┌──────┐
                       │   (queue)   │                  │ game │
                       └──────┬──────┘                  └───┬──┘
                              │ rank lookup                 │ results
                              ▼                             ▼
                       ┌──────────┐               ┌───────────────┐
                       │ profile  │               │ match history │
                       └──────────┘               └───────────────┘

        players ──heartbeat──▶ ┌──────────┐
                               │ presence │  (Redis TTL keys)
                               └──────────┘
```

## Services

| Service | Port | Store | Responsibility |
|---|---|---|---|
| **profile** | 18080 | Postgres | Users: create, look up, rank |
| **matchmaking** | 18081 | Postgres | Queue players, form same-rank matches |
| **game** | 18082 | in-memory | Session lifecycle: fill → run → report results |
| **matchhistory** | 18083 | Postgres | Record matches, per-player history & aggregate stats |
| **presence** | 18084 | Redis | Online tracking via heartbeat + TTL |
| **harness** | - | - | Load generator: spins up N concurrent bot players |

Each stateful service owns its own database (one Postgres instance per service,
Redis for presence) - no shared schema.

## Engineering highlights

A few things in here worth a closer look:

- **Concurrency-safe matchmaking.** Matches are formed inside a transaction using
  `SELECT … FOR UPDATE SKIP LOCKED`, so multiple matchmaking instances can run in
  parallel without ever claiming the same player twice. (See
  `cmd/matchmaking/main.go` and the [cheatsheet](cheatsheet.md) for the why.)
- **Race-free session lifecycle.** The game service coordinates join-timeout vs.
  match-fill under a single mutex so a last-instant join can't fill a match that's
  already been abandoned (`waitForPlayers` in `cmd/game/main.go`).
- **Presence as heartbeat + TTL.** Each `PUT /heartbeat` refreshes a per-user
  Redis key; offline needs no tracking because the key just expires. `GET /online`
  is a single `DBSIZE`.
- **Idempotent result recording.** Match history is idempotent on match id
  (`ON CONFLICT DO NOTHING`), so a retried report can't double-write.
- **Realistic load generation.** The harness pools one HTTP connection per
  simulated player and staggers heartbeat ticks - without pooling, a single
  process churns thousands of short-lived connections and exhausts the local port
  forwarder.

## Running it

```bash
docker compose up -d --build          # start all services + databases
curl localhost:18080/health           # profile service

# create a user, queue them, watch matchmaking
curl -X POST localhost:18080/users -d '{"username":"faker","rank":"Gold"}'
curl -X POST localhost:18081/queue   -d '{"user_id":"<id>"}'
curl localhost:18081/queue/<id>/status

# run the load harness (1000s of bot players heartbeating)
docker compose --profile harness up --build harness
```

See [cheatsheet.md](cheatsheet.md) for more commands and design notes.

## Roadmap

Built and working today: the six services above, per-service databases,
concurrency-safe matchmaking, full match lifecycle, and the load harness.

Next, in roughly the order I'm tackling them:

- **Tests + CI** - unit and integration coverage (testcontainers for
  Postgres/Redis), GitHub Actions running build/vet/test.
- **Observability** - Prometheus `/metrics` (request rate, latency histograms,
  queue depth) + a Grafana dashboard, to actually *see* behavior under harness load.
- **Resilience** - retry/requeue when the game service is unreachable; the result
  report currently logs and drops on failure.
- **Scaling experiments** - multiple instances per service, sharded databases,
  read caching with TTL invalidation. A migration tool (goose / golang-migrate) to
  replace the wipe-and-reinit dev flow.
- **Realism** - parties (not just solo queue), a skill-rating check for legal rank
  spread, and connection-as-presence (WebSocket) instead of HTTP heartbeat polling.

## Design assumptions

Deliberately simplified to keep the focus on the distributed-systems mechanics:
players are created with a fixed rank (no placements), there's no role or champion
selection.