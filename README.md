# Loltest

Load testing league of legends type game inspired by: https://www.riotgames.com/en/news/scalability-and-load-testing-valorant

Why? To cure my league withdrawals

## Services
- online status
- parties (maybe just do solo queue for now, still use a party)
- profile service: username, rank?, etc
- skill ratings: checks if players are the same rank ?
- match making
~~- champion selection (maybe skip this. kinda complicated)~~
- match history

### Game Servers
- matchmaking service creates a game with the whitelisted players. whitelisted players can then join. game ends after X minutes.
- dumps random results to match history (winner, game length, date, etc)

party -> skill rankings (are these players the same rank)
party -> matchmaking (put us in rank X's queue)

For example, when a party queues up for a ranked game, the parties service will ask the skill ratings service to verify that the players in the party are within the allowed rank spread to play a competitive match together. If so, it will then ask the matchmaking service to add the party to the competitive queue. (user -> party service -> skill ratings service AND match making service)

### Simplifications
- users will have a rank when created. No ranked placements.
- no role selection. whole other issue
- limited champion pool
- when creating a lobby we just create some id ? any user can join - dont need to be friends

### Unsure
- some routes are private to users and some are not. how do we do this ? services probably need their own auth key?

## Logging
- prometheus/grafana

## Scaling things
#### V1
- 1 db per microservice
- no caching

#### Later
- shard db per microservice (maybe 2 or 4)
- multiple instances of each microservice
- caching + invalidation (TTL ?)
- auto scaling
- right now players are polling (both when in queue and potentially when in a match). bad

## Load Test 'Harness'
Essentially a harness is responsible for creating a player pool with each player having some scenario.
Idle players in the pool are picked up and put into a scenario like (matchmaking scenario)
1. player: healthchecks, helper functions for any functionality (calling services)
2. scenario: user A makes party, starts the queue, joins champion select, chooses player, locks in
3. player pool: creates idle players, and assigns them to scenarios. puts back into pool when done

### Plan
- create a scenario interface that way we can have multiple subtypes (only 1 for now)
1. matchmaking: join a party, queue up for a match, join a match
2. check stats: check my match history, look up other user profiles + their match histories

### Unsure
- once a player joins a game session, how does the harness know when the game is over so it can return the player to the pool?
  - option A: player polls GET /sessions/{id} until status = "finished", then returns to pool
  - option B: skip polling entirely — harness just waits a fixed duration (match length) before returning the player
  - option A is more realistic but adds polling load to the game service; option B is simpler but less accurate
