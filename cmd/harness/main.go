package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math/rand"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// endpoints holds every service URL a simulated player talks to.
type endpoints struct {
	profile     string
	presence    string
	matchmaking string
	game        string
	history     string
}

func main() {
	ep := endpoints{
		profile:     envOr("PROFILE_SERVICE_URL", "http://localhost:18080"),
		presence:    envOr("PRESENCE_SERVICE_URL", "http://localhost:18084"),
		matchmaking: envOr("MATCHMAKING_SERVICE_URL", "http://localhost:18081"),
		game:        envOr("GAME_SERVICE_URL", "http://localhost:18082"),
		history:     envOr("MATCH_HISTORY_SERVICE_URL", "http://localhost:18083"),
	}
	playerCount := envIntOr("PLAYER_COUNT", 1000)
	rank := envOr("PLAYER_RANK", "Gold")
	randomRanks := envBoolOr("RANDOM_RANKS", false)
	interval := time.Duration(envIntOr("HEARTBEAT_INTERVAL_MS", 500)) * time.Millisecond
	statusInterval := time.Duration(envIntOr("STATUS_INTERVAL_MS", 1000)) * time.Millisecond
	playMatches := envBoolOr("PLAY_MATCHES", true)
	matchLimit := envIntOr("MATCH_LIMIT", 0) // matches each player plays before stopping; 0 = unlimited
	queuePoll := time.Duration(envIntOr("QUEUE_POLL_INTERVAL_MS", 1000)) * time.Millisecond
	sessionPoll := time.Duration(envIntOr("SESSION_POLL_INTERVAL_MS", 2000)) * time.Millisecond
	requeueDelay := time.Duration(envIntOr("REQUEUE_DELAY_MS", 2000)) * time.Millisecond

	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			MaxIdleConns:        playerCount,
			MaxIdleConnsPerHost: playerCount,
			IdleConnTimeout:     90 * time.Second,
		},
	}

	// When randomRanks is set we send an empty rank so the profile service
	// assigns a random one per user; otherwise every user gets the same rank.
	createRank := rank
	if randomRanks {
		createRank = ""
	}

	var playerIDs []string
	for i := 0; i < playerCount; i++ {
		username := fmt.Sprintf("bot-%d", i)
		id, assignedRank, err := createPlayer(client, ep.profile, username, createRank)
		if err != nil {
			log.Fatalf("create player %s: %v", username, err)
		}
		playerIDs = append(playerIDs, id)
		log.Printf("created player %s (%s, rank %s)", username, id, assignedRank)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var wg sync.WaitGroup
	for _, id := range playerIDs {
		wg.Add(1)
		go func(userID string) {
			defer wg.Done()
			runHeartbeat(ctx, client, ep.presence, userID, interval)
		}(id)

		if playMatches {
			wg.Add(1)
			go func(userID string) {
				defer wg.Done()
				runMatches(ctx, client, ep, userID, queuePoll, sessionPoll, requeueDelay, matchLimit)
			}(id)
		}
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		pollOnline(ctx, client, ep.presence, statusInterval)
	}()

	log.Printf("%d players heartbeating every %v (play_matches=%v, match_limit=%d, Ctrl+C to stop)",
		len(playerIDs), interval, playMatches, matchLimit)
	wg.Wait()
	log.Print("harness stopped")
}

// createPlayer registers a user and returns its id and assigned rank. Passing an
// empty rank lets the profile service pick a random one.
func createPlayer(client *http.Client, profileURL, username, rank string) (string, string, error) {
	body, err := json.Marshal(map[string]string{"username": username, "rank": rank})
	if err != nil {
		return "", "", err
	}
	resp, err := client.Post(profileURL+"/users", "application/json", bytes.NewReader(body))
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return "", "", fmt.Errorf("profile service: status %d", resp.StatusCode)
	}
	var u struct {
		ID   string `json:"id"`
		Rank string `json:"rank"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&u); err != nil {
		return "", "", err
	}
	return u.ID, u.Rank, nil
}

func runHeartbeat(ctx context.Context, client *http.Client, presenceURL, userID string, interval time.Duration) {
	time.Sleep(time.Duration(rand.Int63n(int64(interval))))

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := heartbeat(ctx, client, presenceURL, userID); err != nil && ctx.Err() == nil {
			log.Printf("heartbeat %s: %v", userID, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func heartbeat(ctx context.Context, client *http.Client, presenceURL, userID string) error {
	body, err := json.Marshal(map[string]string{"user_id": userID})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, presenceURL+"/heartbeat", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("presence service: status %d", resp.StatusCode)
	}
	return nil
}

// runMatches loops a player through match after match - play one, wait a beat,
// re-queue. It stops after matchLimit matches (matchLimit == 0 means unlimited)
// or when the harness is cancelled. Heartbeats run on a separate goroutine, so
// the player stays "online" the whole time.
func runMatches(ctx context.Context, client *http.Client, ep endpoints, userID string, queuePoll, sessionPoll, requeueDelay time.Duration, matchLimit int) {
	for n := 0; matchLimit == 0 || n < matchLimit; n++ {
		if ctx.Err() != nil {
			return
		}
		playMatch(ctx, client, ep, userID, queuePoll, sessionPoll)

		// don't wait to re-queue if this was the last match we'll play
		if matchLimit != 0 && n+1 >= matchLimit {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(requeueDelay):
		}
	}
}

// playMatch drives one simulated player through a full match: queue up, wait to
// be matched, join the game session, wait for it to finish, then pull the
// player's aggregate stats. Each step logs and bails on error or context
// cancellation.
func playMatch(ctx context.Context, client *http.Client, ep endpoints, userID string, queuePoll, sessionPoll time.Duration) {
	if err := joinQueue(ctx, client, ep.matchmaking, userID); err != nil {
		if ctx.Err() == nil {
			log.Printf("player %s: join queue: %v", userID, err)
		}
		return
	}
	log.Printf("player %s: queued", userID)

	matchID, err := waitForMatch(ctx, client, ep.matchmaking, userID, queuePoll)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("player %s: wait for match: %v", userID, err)
		}
		return
	}
	log.Printf("player %s: matched into %s", userID, matchID)

	if err := joinSession(ctx, client, ep.game, matchID, userID); err != nil {
		if ctx.Err() == nil {
			log.Printf("player %s: join session %s: %v", userID, matchID, err)
		}
		return
	}
	log.Printf("player %s: joined session %s", userID, matchID)

	status, err := waitForMatchEnd(ctx, client, ep.game, matchID, sessionPoll)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("player %s: wait for match end %s: %v", userID, matchID, err)
		}
		return
	}
	log.Printf("player %s: session %s ended (%s)", userID, matchID, status)

	// Only a finished match reports results to history; a cancelled one has none.
	if status != "finished" {
		return
	}

	stats, err := fetchStats(ctx, client, ep.history, userID)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("player %s: fetch stats: %v", userID, err)
		}
		return
	}
	log.Printf("player %s stats: games=%d wins=%d losses=%d win_rate=%.2f kda=%.2f",
		userID, stats.GamesPlayed, stats.Wins, stats.Losses, stats.WinRate, stats.KDA)
}

// joinQueue puts a player in the matchmaking queue. A 409 means the player is
// already queued (e.g. a retried run), which we treat as success.
func joinQueue(ctx context.Context, client *http.Client, matchmakingURL, userID string) error {
	body, err := json.Marshal(map[string]string{"user_id": userID})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, matchmakingURL+"/queue", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusConflict {
		return fmt.Errorf("matchmaking service: status %d", resp.StatusCode)
	}
	return nil
}

// waitForMatch polls the player's queue status until they've been matched,
// returning the match id.
func waitForMatch(ctx context.Context, client *http.Client, matchmakingURL, userID string, interval time.Duration) (string, error) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		status, matchID, err := queueStatus(ctx, client, matchmakingURL, userID)
		if err != nil && ctx.Err() == nil {
			log.Printf("player %s: queue status: %v", userID, err)
		}
		if err == nil && status == "matched" && matchID != "" {
			return matchID, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticker.C:
		}
	}
}

func queueStatus(ctx context.Context, client *http.Client, matchmakingURL, userID string) (string, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, matchmakingURL+"/queue/"+userID+"/status", nil)
	if err != nil {
		return "", "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("matchmaking service: status %d", resp.StatusCode)
	}
	var body struct {
		Status  string `json:"status"`
		MatchID string `json:"match_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", "", err
	}
	return body.Status, body.MatchID, nil
}

func joinSession(ctx context.Context, client *http.Client, gameURL, matchID, userID string) error {
	body, err := json.Marshal(map[string]string{"user_id": userID})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, gameURL+"/sessions/"+matchID+"/join", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("game service: status %d", resp.StatusCode)
	}
	return nil
}

// waitForMatchEnd polls a session until it's finished or cancelled, returning
// the terminal status.
func waitForMatchEnd(ctx context.Context, client *http.Client, gameURL, matchID string, interval time.Duration) (string, error) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		status, err := sessionStatus(ctx, client, gameURL, matchID)
		if err != nil && ctx.Err() == nil {
			log.Printf("session %s: status: %v", matchID, err)
		}
		if err == nil && (status == "finished" || status == "cancelled") {
			return status, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticker.C:
		}
	}
}

func sessionStatus(ctx context.Context, client *http.Client, gameURL, matchID string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, gameURL+"/sessions/"+matchID, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("game service: status %d", resp.StatusCode)
	}
	var body struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", err
	}
	return body.Status, nil
}

type playerStats struct {
	GamesPlayed int     `json:"games_played"`
	Wins        int     `json:"wins"`
	Losses      int     `json:"losses"`
	WinRate     float64 `json:"win_rate"`
	KDA         float64 `json:"kda"`
}

func fetchStats(ctx context.Context, client *http.Client, historyURL, userID string) (playerStats, error) {
	var stats playerStats
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, historyURL+"/players/"+userID+"/stats", nil)
	if err != nil {
		return stats, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return stats, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return stats, fmt.Errorf("match history service: status %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&stats); err != nil {
		return stats, err
	}
	return stats, nil
}

func pollOnline(ctx context.Context, client *http.Client, presenceURL string, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			n, err := fetchOnline(ctx, client, presenceURL)
			if err != nil {
				if ctx.Err() == nil {
					log.Printf("online: %v", err)
				}
				continue
			}
			log.Printf("online users: %d", n)
		}
	}
}

func fetchOnline(ctx context.Context, client *http.Client, presenceURL string) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, presenceURL+"/online", nil)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("presence service: status %d", resp.StatusCode)
	}
	var body struct {
		OnlineUsers int64 `json:"online_users"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return 0, err
	}
	return body.OnlineUsers, nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envIntOr(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func envBoolOr(key string, def bool) bool {
	if v := os.Getenv(key); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return def
}
