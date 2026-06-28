package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"math/rand"
	"net/http"
	"os"
	"time"

	"github.com/bvinnick/loltest/internal/httputil"
	"github.com/bvinnick/loltest/internal/pgutil"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ranks = []string{"Iron", "Bronze", "Silver", "Gold", "Platinum", "Emerald", "Diamond", "Master", "Challenger"}

func validRank(rank string) bool {
	for _, r := range ranks {
		if r == rank {
			return true
		}
	}
	return false
}

type server struct {
	db *pgxpool.Pool
}

type User struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Rank     string `json:"rank"`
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
	mux.HandleFunc("POST /users", srv.createUser)
	mux.HandleFunc("GET /users/{id}", srv.getUser)

	addr := ":8080"
	log.Printf("profile service listening on %s", addr)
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

// POST /users
// body: {"username": "<name>", "rank": "<rank>"}  (rank optional; random if omitted)
func (s *server) createUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Rank     string `json:"rank"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if req.Username == "" {
		http.Error(w, "username is required", http.StatusBadRequest)
		return
	}

	rank := req.Rank
	if rank == "" {
		rank = ranks[rand.Intn(len(ranks))]
	} else if !validRank(rank) {
		http.Error(w, "invalid rank", http.StatusBadRequest)
		return
	}

	u := User{
		Username: req.Username,
		Rank:     rank,
	}

	err := s.db.QueryRow(r.Context(),
		`INSERT INTO users (username, rank) VALUES ($1, $2) RETURNING id`,
		u.Username, u.Rank,
	).Scan(&u.ID)
	if err != nil {
		log.Printf("createUser: %v", err)
		http.Error(w, "could not create user", http.StatusInternalServerError)
		return
	}

	httputil.WriteJSON(w, http.StatusCreated, u)
}

// GET /users/{id}
func (s *server) getUser(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	var u User
	err := s.db.QueryRow(r.Context(),
		`SELECT id, username, rank FROM users WHERE id = $1`, id,
	).Scan(&u.ID, &u.Username, &u.Rank)
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "user not found", http.StatusNotFound)
		return
	}
	if err != nil {
		log.Printf("getUser: %v", err)
		http.Error(w, "could not fetch user", http.StatusInternalServerError)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, u)
}
