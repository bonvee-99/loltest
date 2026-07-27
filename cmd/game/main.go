package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"math/rand"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/bvinnick/loltest/internal/httputil"
)

const (
	defaultMinMatchSeconds = 15 * 60
	defaultMaxMatchSeconds = 60 * 60
	joinTimeout            = 2 * time.Minute
)

type sessionStatus string

const (
	statusWaiting   sessionStatus = "waiting"
	statusActive    sessionStatus = "active"
	statusFinished  sessionStatus = "finished"
	statusCancelled sessionStatus = "cancelled"
)

type session struct {
	mu        sync.Mutex
	id        string
	whitelist map[string]bool
	joined    map[string]bool
	status    sessionStatus
	duration  time.Duration // match length; the clock starts at startedAt, not creation
	createdAt time.Time
	startedAt time.Time     // set by runSession when the match starts; zero until then
	filled    chan struct{} // closed once every whitelisted player has joined
}

type server struct {
	mu              sync.RWMutex
	sessions        map[string]*session
	httpClient      *http.Client
	historyURL      string
	minMatchSeconds int
	maxMatchSeconds int
}

func main() {
	historyURL := os.Getenv("MATCH_HISTORY_SERVICE_URL")
	if historyURL == "" {
		log.Fatal("MATCH_HISTORY_SERVICE_URL is required")
	}

	minSeconds := envIntOr("MATCH_MIN_SECONDS", defaultMinMatchSeconds)
	maxSeconds := envIntOr("MATCH_MAX_SECONDS", defaultMaxMatchSeconds)
	if minSeconds < 1 {
		minSeconds = 1
	}
	if maxSeconds < minSeconds {
		maxSeconds = minSeconds
	}

	srv := &server{
		sessions:        make(map[string]*session),
		httpClient:      &http.Client{Timeout: 5 * time.Second},
		historyURL:      historyURL,
		minMatchSeconds: minSeconds,
		maxMatchSeconds: maxSeconds,
	}
	log.Printf("match length between %ds and %ds", minSeconds, maxSeconds)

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

// GET /health
func (s *server) health(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	w.Write([]byte("ok"))
}

// GET /sessions/{id}
// returns {"id", "status"}, plus a "message" once the game has ended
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
	sess.mu.Unlock()

	resp := map[string]any{
		"id":     id,
		"status": status,
	}
	if status == statusFinished || status == statusCancelled {
		resp["message"] = "game has already ended"
	}
	httputil.WriteJSON(w, http.StatusOK, resp)
}

// POST /sessions  (internal, called by matchmaking)
// body: {"id": "<match-id>", "player_ids": ["<id>", ...]}
func (s *server) createSession(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID        string   `json:"id"`
		PlayerIDs []string `json:"player_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if req.ID == "" || len(req.PlayerIDs) == 0 {
		http.Error(w, "id and player_ids required", http.StatusBadRequest)
		return
	}

	matchSeconds := s.minMatchSeconds + rand.Intn(s.maxMatchSeconds-s.minMatchSeconds+1)

	sess := &session{
		id:        req.ID,
		whitelist: make(map[string]bool, len(req.PlayerIDs)),
		joined:    make(map[string]bool),
		status:    statusWaiting,
		duration:  time.Duration(matchSeconds) * time.Second,
		createdAt: time.Now(),
		filled:    make(chan struct{}),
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
// body: {"user_id": "<id>"}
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
	if sess.status == statusFinished || sess.status == statusCancelled {
		http.Error(w, "game has already ended", http.StatusGone)
		return
	}
	if sess.status == statusActive {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"status": sess.status})
		return
	}

	// signal runSession on the transition to full, exactly once. wasFull guards
	// against a duplicate join re-closing the channel after it's already full.
	wasFull := len(sess.joined) == len(sess.whitelist)
	sess.joined[req.UserID] = true
	if !wasFull && len(sess.joined) == len(sess.whitelist) {
		close(sess.filled)
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{"status": sess.status})
}

// runSession owns a session's lifecycle: wait for the match to fill (or time
// out), then, if it started, run the game clock to completion.
func (s *server) runSession(sess *session) {
	if s.waitForPlayers(sess) {
		now := time.Now()
		sess.mu.Lock()
		sess.status = statusActive
		sess.startedAt = now
		sess.mu.Unlock()
		log.Printf("session %s: all %d players joined, started %v after creation",
			sess.id, len(sess.whitelist), now.Sub(sess.createdAt))

		time.Sleep(time.Until(now.Add(sess.duration)))

		sess.mu.Lock()
		sess.status = statusFinished
		sess.mu.Unlock()

		log.Printf("session %s finished", sess.id)
		s.reportResults(sess)
	}

	// keep the session briefly so late callers still see it finished/cancelled
	time.Sleep(2 * time.Minute)

	s.mu.Lock()
	delete(s.sessions, sess.id)
	s.mu.Unlock()
}

// waitForPlayers waits for the match to fill or the join deadline to pass. It
// returns true if every player joined (runSession then starts the match), or
// false if the deadline passed first.
//
// The cancel lives here, not in runSession, because marking the session
// cancelled must be atomic with the timeout decision. When the timer fires we
// check, under sess.mu, whether filled was closed at the last instant; if not,
// we set cancelled while still holding the lock. If we instead returned false
// and let runSession cancel, a final join could close 'filled' in the gap - the
// match would fill after we'd decided to abandon it. This may be okay to do but
// then we would have to return the players who didn't join as well as a player
// could still technically join the sess.joined list
func (s *server) waitForPlayers(sess *session) bool {
	timer := time.NewTimer(joinTimeout)
	defer timer.Stop()

	select {
	case <-sess.filled:
		return true
	case <-timer.C:
		sess.mu.Lock()
		defer sess.mu.Unlock()

		// the match may have filled right as the timer fired. close(filled) runs
		// under sess.mu, so this non-blocking check is decisive while we hold it.
		select {
		case <-sess.filled:
			return true
		default:
		}

		sess.status = statusCancelled
		missing := make([]string, 0, len(sess.whitelist)-len(sess.joined))
		for p := range sess.whitelist {
			if !sess.joined[p] {
				missing = append(missing, p)
			}
		}
		log.Printf("session %s cancelled: only %d/%d joined within %v, missing: %v",
			sess.id, len(sess.joined), len(sess.whitelist), joinTimeout, missing)
		return false
	}
}

func (s *server) reportResults(sess *session) {
	players := make([]string, 0, len(sess.whitelist))
	for p := range sess.whitelist {
		players = append(players, p)
	}
	rand.Shuffle(len(players), func(i, j int) { players[i], players[j] = players[j], players[i] })

	teams := []string{"blue", "red"}
	winningTeam := teams[rand.Intn(len(teams))]
	half := len(players) / 2

	type participant struct {
		UserID  string `json:"user_id"`
		Team    string `json:"team"`
		Kills   int    `json:"kills"`
		Deaths  int    `json:"deaths"`
		Assists int    `json:"assists"`
	}
	participants := make([]participant, 0, len(players))
	for i, p := range players {
		team := "blue"
		if i >= half {
			team = "red"
		}
		participants = append(participants, participant{
			UserID:  p,
			Team:    team,
			Kills:   rand.Intn(16),
			Deaths:  rand.Intn(16),
			Assists: rand.Intn(25),
		})
	}

	body, err := json.Marshal(map[string]any{
		"id":           sess.id,
		"started_at":   sess.startedAt,
		"ended_at":     time.Now(),
		"winning_team": winningTeam,
		"participants": participants,
	})
	if err != nil {
		log.Printf("session %s: marshal results: %v", sess.id, err)
		return
	}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, s.historyURL+"/matches", bytes.NewReader(body))
	if err != nil {
		log.Printf("session %s: build history request: %v", sess.id, err)
		return
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		// TODO: retry; results are lost if the match history service is down
		log.Printf("session %s: report results: %v", sess.id, err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		log.Printf("session %s: match history returned status %d", sess.id, resp.StatusCode)
	}
}

func envIntOr(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}
