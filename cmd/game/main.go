package main

import (
	"encoding/json"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/bvinnick/loltest/internal/httputil"
)

type session struct {
	mu        sync.Mutex
	id        string
	whitelist map[string]bool
	joined    map[string]bool
	status    string // waiting, active, finished
	endsAt    time.Time
}

type server struct {
	mu       sync.RWMutex
	sessions map[string]*session
}

func main() {
	srv := &server{
		sessions: make(map[string]*session),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", srv.health)
	mux.HandleFunc("POST /sessions", srv.createSession)
	mux.HandleFunc("POST /sessions/{id}/join", srv.joinSession)
	mux.HandleFunc("GET /sessions/{id}", srv.getSession)

	addr := ":8082"
	log.Printf("game service listening on %s", addr)
	if err := http.ListenAndServe(addr, mux); err != nil {
		log.Fatal(err)
	}
}

func (s *server) health(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	w.Write([]byte("ok"))
}

// POST /sessions (internal — called by matchmaking)
func (s *server) createSession(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID              string   `json:"id"`
		PlayerIDs       []string `json:"player_ids"`
		DurationMinutes int      `json:"duration_minutes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if req.ID == "" || len(req.PlayerIDs) == 0 || req.DurationMinutes <= 0 {
		http.Error(w, "id, player_ids, and duration_minutes required", http.StatusBadRequest)
		return
	}

	sess := &session{
		id:        req.ID,
		whitelist: make(map[string]bool, len(req.PlayerIDs)),
		joined:    make(map[string]bool),
		status:    "waiting",
		endsAt:    time.Now().Add(time.Duration(req.DurationMinutes) * time.Minute),
	}
	for _, p := range req.PlayerIDs {
		sess.whitelist[p] = true
	}

	s.mu.Lock()
	s.sessions[sess.id] = sess
	s.mu.Unlock()

	go s.runSession(sess)

	w.WriteHeader(http.StatusCreated)
}

// POST /sessions/{id}/join
func (s *server) joinSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	var req struct {
		UserID string `json:"user_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.UserID == "" {
		http.Error(w, "user_id required", http.StatusBadRequest)
		return
	}

	s.mu.RLock()
	sess, ok := s.sessions[id]
	s.mu.RUnlock()
	if !ok {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}

	sess.mu.Lock()
	defer sess.mu.Unlock()

	if !sess.whitelist[req.UserID] {
		http.Error(w, "not whitelisted for this session", http.StatusForbidden)
		return
	}
	if sess.status == "finished" {
		http.Error(w, "session already finished", http.StatusGone)
		return
	}

	sess.joined[req.UserID] = true
	if len(sess.joined) == len(sess.whitelist) {
		sess.status = "active"
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": sess.status})
}

// GET /sessions/{id}
func (s *server) getSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	s.mu.RLock()
	sess, ok := s.sessions[id]
	s.mu.RUnlock()
	if !ok {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}

	sess.mu.Lock()
	status := sess.status
	endsAt := sess.endsAt
	sess.mu.Unlock()

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"id":      id,
		"status":  status,
		"ends_at": endsAt,
	})
}

// runSession is a goroutine that owns the game timer. One per active session —
// they spend almost all their time sleeping, so thousands can coexist cheaply.
func (s *server) runSession(sess *session) {
	time.Sleep(time.Until(sess.endsAt))

	sess.mu.Lock()
	sess.status = "finished"
	sess.mu.Unlock()

	log.Printf("session %s finished", sess.id)
	// TODO: send results to match history service

	// TODO: maybe remove this not sure what we will do here...
	// Keep the session around for a grace period so players can observe the
	// finished state before it's removed.
	time.Sleep(2 * time.Minute)

	s.mu.Lock()
	delete(s.sessions, sess.id)
	s.mu.Unlock()
}
