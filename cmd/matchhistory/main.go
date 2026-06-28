package main

import (
	"context"
	"encoding/json"
	"log"
	"math"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/bvinnick/loltest/internal/httputil"
	"github.com/bvinnick/loltest/internal/pgutil"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	defaultHistoryLimit = 20
	maxHistoryLimit     = 100
)

type server struct {
	db *pgxpool.Pool
}

func main() {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		log.Fatal("DATABASE_URL is required")
	}

	ctx := context.Background()
	pool, err := pgutil.ConnectWithRetry(ctx, dsn, 10, 2*time.Second)
	if err != nil {
		log.Fatalf("connecting to db: %v", err)
	}
	defer pool.Close()

	srv := &server{db: pool}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", srv.health)
	mux.HandleFunc("POST /matches", srv.recordMatch)
	mux.HandleFunc("GET /players/{user_id}/matches", srv.playerHistory)
	mux.HandleFunc("GET /players/{user_id}/stats", srv.playerStats)

	addr := ":8083"
	log.Printf("match history service listening on %s", addr)
	if err := http.ListenAndServe(addr, mux); err != nil {
		log.Fatal(err)
	}
}

// GET /health
func (s *server) health(w http.ResponseWriter, r *http.Request) {
	if err := s.db.Ping(r.Context()); err != nil {
		http.Error(w, "db unavailable", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
	w.Write([]byte("ok"))
}

// POST /matches  (internal, called by the game service when a match ends)
// body: {id, started_at, ended_at, winning_team, participants:[{user_id, team, kills, deaths, assists}]}
// Idempotent on match id; a duplicate post (e.g. game retry) returns 200.
func (s *server) recordMatch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID           string    `json:"id"`
		StartedAt    time.Time `json:"started_at"`
		EndedAt      time.Time `json:"ended_at"`
		WinningTeam  string    `json:"winning_team"`
		Participants []struct {
			UserID  string `json:"user_id"`
			Team    string `json:"team"`
			Kills   int    `json:"kills"`
			Deaths  int    `json:"deaths"`
			Assists int    `json:"assists"`
		} `json:"participants"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if req.ID == "" || req.WinningTeam == "" || len(req.Participants) == 0 {
		http.Error(w, "id, winning_team, and participants required", http.StatusBadRequest)
		return
	}

	tx, err := s.db.Begin(r.Context())
	if err != nil {
		log.Printf("recordMatch %s: begin: %v", req.ID, err)
		http.Error(w, "could not record match", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback(r.Context())

	tag, err := tx.Exec(r.Context(),
		`INSERT INTO matches (id, started_at, ended_at, winning_team)
		 VALUES ($1, $2, $3, $4) ON CONFLICT (id) DO NOTHING`,
		req.ID, req.StartedAt, req.EndedAt, req.WinningTeam,
	)
	if err != nil {
		log.Printf("recordMatch %s: insert match: %v", req.ID, err)
		http.Error(w, "could not record match", http.StatusInternalServerError)
		return
	}
	if tag.RowsAffected() == 0 {
		w.WriteHeader(http.StatusOK)
		return
	}

	for _, p := range req.Participants {
		result := "loss"
		if p.Team == req.WinningTeam {
			result = "win"
		}
		_, err = tx.Exec(r.Context(),
			`INSERT INTO match_participants
			 (match_id, user_id, team, kills, deaths, assists, result)
			 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			req.ID, p.UserID, p.Team, p.Kills, p.Deaths, p.Assists, result,
		)
		if err != nil {
			log.Printf("recordMatch %s: insert participant %s: %v", req.ID, p.UserID, err)
			http.Error(w, "could not record match", http.StatusInternalServerError)
			return
		}
	}

	if err := tx.Commit(r.Context()); err != nil {
		log.Printf("recordMatch %s: commit: %v", req.ID, err)
		http.Error(w, "could not record match", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusCreated)
}

// GET /players/{user_id}/matches?limit=N
// Returns the player's most recent matches, newest first.
func (s *server) playerHistory(w http.ResponseWriter, r *http.Request) {
	userID := r.PathValue("user_id")

	limit := defaultHistoryLimit
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > maxHistoryLimit {
		limit = maxHistoryLimit
	}

	rows, err := s.db.Query(r.Context(), `
		SELECT m.id, m.started_at, m.ended_at, m.winning_team,
		       p.team, p.result, p.kills, p.deaths, p.assists
		FROM match_participants p
		JOIN matches m ON m.id = p.match_id
		WHERE p.user_id = $1
		ORDER BY m.ended_at DESC
		LIMIT $2
	`, userID, limit)
	if err != nil {
		log.Printf("playerHistory %s: %v", userID, err)
		http.Error(w, "could not fetch match history", http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	type matchEntry struct {
		MatchID     string    `json:"match_id"`
		StartedAt   time.Time `json:"started_at"`
		EndedAt     time.Time `json:"ended_at"`
		WinningTeam string    `json:"winning_team"`
		Team        string    `json:"team"`
		Result      string    `json:"result"`
		Kills       int       `json:"kills"`
		Deaths      int       `json:"deaths"`
		Assists     int       `json:"assists"`
	}

	matches := []matchEntry{}
	for rows.Next() {
		var e matchEntry
		if err := rows.Scan(&e.MatchID, &e.StartedAt, &e.EndedAt, &e.WinningTeam,
			&e.Team, &e.Result, &e.Kills, &e.Deaths, &e.Assists); err != nil {
			log.Printf("playerHistory %s: scan: %v", userID, err)
			http.Error(w, "could not fetch match history", http.StatusInternalServerError)
			return
		}
		matches = append(matches, e)
	}
	if err := rows.Err(); err != nil {
		log.Printf("playerHistory %s: rows: %v", userID, err)
		http.Error(w, "could not fetch match history", http.StatusInternalServerError)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"user_id": userID,
		"matches": matches,
	})
}

// GET /players/{user_id}/stats
// Aggregate performance: win/loss record, average KDA, and average match length.
// A player with no recorded matches returns zeroes, not 404; match history has
// no roster of its own to distinguish "no games" from "unknown user".
//
// SCALING NOTE: every aggregate is recomputed per request, scanning all of the
// player's participant rows and joining matches for the duration. Cheap now
// (indexed on user_id, modest row counts) but O(matches) per call. When it goes
// hot, maintain a per-player stats row (running totals) updated as matches are
// recorded, turning reads into a single point lookup.
func (s *server) playerStats(w http.ResponseWriter, r *http.Request) {
	userID := r.PathValue("user_id")

	var (
		total, wins                     int
		avgKills, avgDeaths, avgAssists float64
		avgLengthSeconds                float64
	)
	err := s.db.QueryRow(r.Context(), `
		SELECT
			count(*),
			count(*) FILTER (WHERE p.result = 'win'),
			COALESCE(avg(p.kills)::float8, 0),
			COALESCE(avg(p.deaths)::float8, 0),
			COALESCE(avg(p.assists)::float8, 0),
			COALESCE(avg(EXTRACT(EPOCH FROM (m.ended_at - m.started_at)))::float8, 0)
		FROM match_participants p
		JOIN matches m ON m.id = p.match_id
		WHERE p.user_id = $1
	`, userID).Scan(&total, &wins, &avgKills, &avgDeaths, &avgAssists, &avgLengthSeconds)
	if err != nil {
		log.Printf("playerStats %s: %v", userID, err)
		http.Error(w, "could not fetch player stats", http.StatusInternalServerError)
		return
	}

	var winRate float64
	if total > 0 {
		winRate = round(float64(wins)/float64(total), 4)
	}

	kda := avgKills + avgAssists
	if avgDeaths > 0 {
		kda = (avgKills + avgAssists) / avgDeaths
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"user_id":           userID,
		"games_played":      total,
		"wins":              wins,
		"losses":            total - wins,
		"win_rate":          winRate,
		"avg_kills":         round(avgKills, 2),
		"avg_deaths":        round(avgDeaths, 2),
		"avg_assists":       round(avgAssists, 2),
		"kda":               round(kda, 2),
		"avg_match_minutes": round(avgLengthSeconds/60, 1),
	})
}

func round(f float64, places int) float64 {
	p := math.Pow(10, float64(places))
	return math.Round(f*p) / p
}
