# Cheatsheet

## Start / stop containers

```bash
# Build images and start everything in the background
docker compose up -d --build

# Start without rebuilding (use existing images)
docker compose up -d

# Stop and remove containers (KEEPS the db volume / data)
docker compose down

# Follow logs
docker compose logs -f profile
```

## Update a schema (needs a data wipe)

`schema.sql` only runs the first time the db volume is created. After that,
init scripts are skipped - so editing `schema.sql` does nothing on a normal
restart. To re-apply it you must delete the volume (this WIPES all data):

```bash
docker compose down -v          # -v deletes the db volume = wipes all data
docker compose up -d --build    # fresh db, schema.sql runs again
```

> Later: once data is worth keeping, switch to a migration tool
> (golang-migrate / goose) instead of wiping. See README scaling notes.

## Go concepts

### context.Context
- `context.Background()` is an empty context - no deadline, no cancellation. Used in background goroutines (matchmaker loop, game timers) that aren't tied to any specific request.
- HTTP handler contexts (`r.Context()`) carry the client's cancellation signal. If the client disconnects, the context is cancelled and any in-flight DB queries or outbound HTTP calls using that context can abort early rather than running to completion for nobody.

### Transactions and FOR UPDATE SKIP LOCKED
- Postgres default isolation level is Read Committed - each statement sees a fresh snapshot of committed data. This means two transactions can read the same rows before either commits, so a transaction alone does not prevent two matchmaker instances from claiming the same players.
- `FOR UPDATE` locks the selected rows until the transaction commits, blocking anyone else from touching them.
- `SKIP LOCKED` makes a competing transaction skip already-locked rows instead of waiting - so a second matchmaker instance moves on to find different players rather than stacking up.
- Alternative: Serializable isolation would detect the conflict and abort one transaction automatically, but requires retry logic and is more expensive.

## Presence & heartbeats (design notes)

Presence is heartbeat + TTL: each `PUT /heartbeat` refreshes a per-user Redis key
with a short TTL, and `GET /online` counts the keys (DBSIZE). A player who stops
calling expires to offline on its own - no missed-heartbeat tracking needed.

The harness pools HTTP connections. One process simulating N players would
otherwise churn thousands of short-lived connections and overwhelm the local
Docker port forwarder ("connection reset by peer"). That's a load-generator
artifact, not a server problem - but it also means the harness under-represents a
real production cost: a live presence tier faces ~one open connection per online
user, which the pooling hides.

At "millions online" scale, two directions beyond HTTP heartbeat polling:
- UDP heartbeats: connectionless and loss-tolerant (a dropped beat is fine, the
  TTL covers it), so there's no connection state to manage.
- connection-as-presence: a long-lived WebSocket/TCP connection whose existence
  *is* the online signal; if it drops, the user is offline.

## Poke the running stack

```bash
# Hit the API
curl localhost:18080/health
curl -X POST localhost:18080/users -d '{"username":"faker"}'
curl localhost:18080/users/<id>

# Open a psql shell in the db container
docker compose exec profile-db psql -U loltest -d profile

# Check an env var inside the running service
docker compose exec profile env | grep DATABASE_URL
```
