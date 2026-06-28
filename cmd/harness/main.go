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

func main() {
	profileURL := envOr("PROFILE_SERVICE_URL", "http://localhost:18080")
	presenceURL := envOr("PRESENCE_SERVICE_URL", "http://localhost:18084")
	playerCount := envIntOr("PLAYER_COUNT", 1000)
	rank := envOr("PLAYER_RANK", "Gold")
	interval := time.Duration(envIntOr("HEARTBEAT_INTERVAL_MS", 500)) * time.Millisecond
	statusInterval := time.Duration(envIntOr("STATUS_INTERVAL_MS", 1000)) * time.Millisecond

	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			MaxIdleConns:        playerCount,
			MaxIdleConnsPerHost: playerCount,
			IdleConnTimeout:     90 * time.Second,
		},
	}

	var playerIDs []string
	for i := 0; i < playerCount; i++ {
		username := fmt.Sprintf("bot-%d", i)
		id, err := createPlayer(client, profileURL, username, rank)
		if err != nil {
			log.Fatalf("create player %s: %v", username, err)
		}
		playerIDs = append(playerIDs, id)
		log.Printf("created player %s (%s, rank %s)", username, id, rank)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var wg sync.WaitGroup
	for _, id := range playerIDs {
		wg.Add(1)
		go func(userID string) {
			defer wg.Done()
			runHeartbeat(ctx, client, presenceURL, userID, interval)
		}(id)
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		pollOnline(ctx, client, presenceURL, statusInterval)
	}()

	log.Printf("%d players heartbeating every %v (Ctrl+C to stop)", len(playerIDs), interval)
	wg.Wait()
	log.Print("harness stopped")
}

func createPlayer(client *http.Client, profileURL, username, rank string) (string, error) {
	body, err := json.Marshal(map[string]string{"username": username, "rank": rank})
	if err != nil {
		return "", err
	}
	resp, err := client.Post(profileURL+"/users", "application/json", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("profile service: status %d", resp.StatusCode)
	}
	var u struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&u); err != nil {
		return "", err
	}
	return u.ID, nil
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
