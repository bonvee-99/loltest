package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/bvinnick/loltest/internal/httputil"
	"github.com/redis/go-redis/v9"
)

const defaultTTLSeconds = 1

type server struct {
	rdb *redis.Client
	ttl time.Duration
}

func main() {
	addr := os.Getenv("REDIS_ADDR")
	if addr == "" {
		log.Fatal("REDIS_ADDR is required")
	}

	ttl := defaultTTLSeconds * time.Second
	if v := os.Getenv("PRESENCE_TTL_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			ttl = time.Duration(n) * time.Second
		}
	}

	rdb := redis.NewClient(&redis.Options{Addr: addr})

	ctx := context.Background()
	var pingErr error
	for i := 0; i < 10; i++ {
		if pingErr = rdb.Ping(ctx).Err(); pingErr == nil {
			break
		}
		log.Printf("redis not ready (attempt %d/10): %v", i+1, pingErr)
		time.Sleep(2 * time.Second)
	}
	if pingErr != nil {
		log.Fatalf("connecting to redis: %v", pingErr)
	}
	defer rdb.Close()

	srv := &server{rdb: rdb, ttl: ttl}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", srv.health)
	mux.HandleFunc("PUT /heartbeat", srv.heartbeat)
	mux.HandleFunc("GET /online", srv.online)

	httpAddr := ":8084"
	log.Printf("presence service listening on %s (ttl=%v)", httpAddr, ttl)
	if err := http.ListenAndServe(httpAddr, mux); err != nil {
		log.Fatal(err)
	}
}

// GET /health
func (s *server) health(w http.ResponseWriter, r *http.Request) {
	if err := s.rdb.Ping(r.Context()).Err(); err != nil {
		http.Error(w, "redis unavailable", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
	w.Write([]byte("ok"))
}

// PUT /heartbeat
// body: {"user_id": "<id>"}
// Players call this every few seconds. It writes a key for the player with a
// TTL; calling again resets the TTL. When a player stops calling, Redis expires
// the key on its own, so "offline" needs no tracking.
func (s *server) heartbeat(w http.ResponseWriter, r *http.Request) {
	var req struct {
		UserID string `json:"user_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.UserID == "" {
		http.Error(w, "user_id required", http.StatusBadRequest)
		return
	}

	if err := s.rdb.Set(r.Context(), req.UserID, "1", s.ttl).Err(); err != nil {
		log.Printf("heartbeat %s: %v", req.UserID, err)
		http.Error(w, "could not record heartbeat", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// GET /online
// returns {"online_users": N}. This Redis instance holds one key per online
// player and nothing else, so DBSIZE (the total key count) is exactly the online
// count. Expired keys are already gone, so there is nothing to filter.
func (s *server) online(w http.ResponseWriter, r *http.Request) {
	n, err := s.rdb.DBSize(r.Context()).Result()
	if err != nil {
		log.Printf("online count: %v", err)
		http.Error(w, "could not count online users", http.StatusInternalServerError)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]int64{"online_users": n})
}
