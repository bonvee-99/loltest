package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/bvinnick/loltest/internal/httputil"
	"github.com/bvinnick/loltest/internal/pgutil"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	defaultMatchSize   = 10
	matchmakerInterval = time.Second
)

var errUserNotFound = errors.New("user not found")

type server struct {
	db         *pgxpool.Pool
	httpClient *http.Client
	profileURL string
	gameURL    string
	matchSize  int
}

func main() {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		log.Fatal("DATABASE_URL is required")
	}
	profileURL := os.Getenv("PROFILE_SERVICE_URL")
	if profileURL == "" {
		log.Fatal("PROFILE_SERVICE_URL is required")
	}
	// TODO: how will this scale ? we will need to load balance game servers somehow
	gameURL := os.Getenv("GAME_SERVICE_URL")
	if gameURL == "" {
		log.Fatal("GAME_SERVICE_URL is required")
	}

	matchSize := defaultMatchSize
	if v := os.Getenv("MATCH_SIZE"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			matchSize = n
		}
	}

	ctx := context.Background()
	pool, err := pgutil.ConnectWithRetry(ctx, dsn, 10, 2*time.Second)
	if err != nil {
		log.Fatalf("connecting to db: %v", err)
	}
	defer pool.Close()

	srv := &server{
		db:         pool,
		httpClient: &http.Client{Timeout: 5 * time.Second},
		profileURL: profileURL,
		gameURL:    gameURL,
		matchSize:  matchSize,
	}

	go srv.runMatchmaker(ctx)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", srv.health)
	mux.HandleFunc("POST /queue", srv.joinQueue)
	mux.HandleFunc("GET /queue/{user_id}/status", srv.queueStatus)
	mux.HandleFunc("DELETE /queue/{user_id}", srv.leaveQueue)

	addr := ":8081"
	log.Printf("matchmaking service listening on %s (match_size=%d)", addr, matchSize)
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

// POST /queue
// body: {"user_id": "<id>"}
// Looks up the player's rank from the profile service, then queues them.
// Returns immediately; clients poll GET /queue/{user_id}/status for results.
func (s *server) joinQueue(w http.ResponseWriter, r *http.Request) {
	var req struct {
		UserID string `json:"user_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.UserID == "" {
		http.Error(w, "user_id required", http.StatusBadRequest)
		return
	}

	rank, err := s.fetchRank(r.Context(), req.UserID)
	if errors.Is(err, errUserNotFound) {
		http.Error(w, "user not found", http.StatusNotFound)
		return
	}
	if err != nil {
		log.Printf("fetchRank %s: %v", req.UserID, err)
		http.Error(w, "could not fetch player rank", http.StatusInternalServerError)
		return
	}

	// Upsert so a player whose last match is over can re-queue: a row left in
	// 'matched' state is reset to 'waiting'. A row that's still 'waiting' (a
	// double-join) fails the WHERE, updates nothing, and is reported as a 409.
	// NOTE: this trusts the client to only re-queue once their match is over -
	// nothing here stops a player still in an active game from re-queuing. Making
	// that airtight would require the game service to tell us when a match ends.
	tag, err := s.db.Exec(r.Context(), `
		INSERT INTO queue (user_id, rank, status, match_id, queued_at)
		VALUES ($1, $2, 'waiting', NULL, NOW())
		ON CONFLICT (user_id) DO UPDATE
			SET rank = EXCLUDED.rank, status = 'waiting', match_id = NULL, queued_at = NOW()
			WHERE queue.status = 'matched'
	`, req.UserID, rank)
	if err != nil {
		log.Printf("joinQueue %s: %v", req.UserID, err)
		http.Error(w, "could not join queue", http.StatusInternalServerError)
		return
	}
	if tag.RowsAffected() == 0 {
		http.Error(w, "already in queue", http.StatusConflict)
		return
	}

	httputil.WriteJSON(w, http.StatusAccepted, map[string]string{"status": "waiting"})
}

// GET /queue/{user_id}/status
func (s *server) queueStatus(w http.ResponseWriter, r *http.Request) {
	userID := r.PathValue("user_id")

	var status string
	var matchID *string
	err := s.db.QueryRow(r.Context(),
		`SELECT status, match_id FROM queue WHERE user_id = $1`, userID,
	).Scan(&status, &matchID)
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "not in queue", http.StatusNotFound)
		return
	}
	if err != nil {
		log.Printf("queueStatus %s: %v", userID, err)
		http.Error(w, "could not fetch status", http.StatusInternalServerError)
		return
	}

	resp := map[string]string{"status": status}
	if matchID != nil {
		resp["match_id"] = *matchID
	}
	httputil.WriteJSON(w, http.StatusOK, resp)
}

// DELETE /queue/{user_id}
func (s *server) leaveQueue(w http.ResponseWriter, r *http.Request) {
	userID := r.PathValue("user_id")

	tag, err := s.db.Exec(r.Context(),
		`DELETE FROM queue WHERE user_id = $1 AND status = 'waiting'`, userID,
	)
	if err != nil {
		log.Printf("leaveQueue %s: %v", userID, err)
		http.Error(w, "could not leave queue", http.StatusInternalServerError)
		return
	}
	if tag.RowsAffected() == 0 {
		http.Error(w, "not in queue or already matched", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// runMatchmaker ticks every matchmakerInterval and forms matches when enough
// same-rank players are waiting.
func (s *server) runMatchmaker(ctx context.Context) {
	ticker := time.NewTicker(matchmakerInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			for {
				formed, err := s.tryFormOneMatch(ctx)
				if err != nil {
					log.Printf("matchmaker: %v", err)
					break
				}
				if !formed {
					break
				}
			}
		case <-ctx.Done():
			return
		}
	}
}

// tryFormOneMatch finds the earliest group of same-rank players that fills a
// match, marks them matched in a transaction, then calls the game service to
// create the session. Returns true if a match was formed.
func (s *server) tryFormOneMatch(ctx context.Context) (bool, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)

	// Find the rank whose oldest waiting player has been waiting longest
	// and has at least matchSize players available.
	var rank string
	err = tx.QueryRow(ctx, `
		SELECT rank FROM queue
		WHERE status = 'waiting'
		GROUP BY rank
		HAVING COUNT(*) >= $1
		ORDER BY MIN(queued_at)
		LIMIT 1
	`, s.matchSize).Scan(&rank)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	rows, err := tx.Query(ctx, `
		SELECT user_id FROM queue
		WHERE status = 'waiting' AND rank = $1
		ORDER BY queued_at
		LIMIT $2
		FOR UPDATE SKIP LOCKED
	`, rank, s.matchSize) // SKIP LOCKED lets multiple matchmaking instances run safely - each skips rows another instance has already claimed
	if err != nil {
		return false, err
	}

	var playerIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return false, err
		}
		playerIDs = append(playerIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}

	if len(playerIDs) < s.matchSize {
		return false, nil
	}

	matchID := newMatchID()

	_, err = tx.Exec(ctx,
		`UPDATE queue SET status = 'matched', match_id = $1 WHERE user_id = ANY($2)`,
		matchID, playerIDs,
	)
	if err != nil {
		return false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return false, err
	}

	if err := s.callGameService(ctx, matchID, playerIDs); err != nil {
		// Players are marked matched but no session exists.
		// TODO: retry or requeue players on game service failure
		log.Printf("match %s: game service call failed: %v", matchID, err)
		return true, nil
	}

	log.Printf("match %s formed: %d players, rank %s", matchID, len(playerIDs), rank)
	return true, nil
}

func (s *server) fetchRank(ctx context.Context, userID string) (string, error) {
	url := fmt.Sprintf("%s/users/%s", s.profileURL, userID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", errUserNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("profile service: status %d", resp.StatusCode)
	}
	var u struct {
		Rank string `json:"rank"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&u); err != nil {
		return "", err
	}
	return u.Rank, nil
}

func (s *server) callGameService(ctx context.Context, matchID string, playerIDs []string) error {
	body, err := json.Marshal(map[string]any{
		"id":         matchID,
		"player_ids": playerIDs,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx,
		http.MethodPost, s.gameURL+"/sessions", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("game service: status %d", resp.StatusCode)
	}
	return nil
}

func newMatchID() string {
	return uuid.New().String()
}
