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
init scripts are skipped — so editing `schema.sql` does nothing on a normal
restart. To re-apply it you must delete the volume (this WIPES all data):

```bash
docker compose down -v          # -v deletes the db volume = wipes all data
docker compose up -d --build    # fresh db, schema.sql runs again
```

> Later: once data is worth keeping, switch to a migration tool
> (golang-migrate / goose) instead of wiping. See README scaling notes.

## Poke the running stack

```bash
# Hit the API
`curl localhost:8080/health`
curl -X POST localhost:8080/users -d '{"username":"faker"}'
curl localhost:8080/users/<id>

# Open a psql shell in the db container
docker compose exec profile-db psql -U loltest -d profile

# Check an env var inside the running service
docker compose exec profile env | grep DATABASE_URL
```
