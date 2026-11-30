package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ketki-mude/processlens/internal/agent"
	"github.com/ketki-mude/processlens/internal/store"
)

// Limits for POST /api/ask.
const (
	maxQuestionLen  = 2000 // characters
	maxSessionIDLen = 128
	maxActorLen     = 100
	// askWriteDeadline is longer than the agent's own 30s limit, so the
	// server's general WriteTimeout can't cut off a slow answer.
	askWriteDeadline = 45 * time.Second
)

type askRequest struct {
	LogID     int64  `json:"log_id"`
	Question  string `json:"question"`
	SessionID string `json:"session_id"`
}

// ask handles POST /api/ask: the agent answers a question about one log,
// and the reply includes every tool call behind the answer.
func (s *Server) ask(w http.ResponseWriter, r *http.Request) error {
	if s.agent == nil {
		return errorf(http.StatusServiceUnavailable, "the agent is not configured on this server (set GEMINI_API_KEY and GEMINI_MODEL)")
	}

	var req askRequest
	if err := decodeJSON(w, r, maxSmallBody, &req); err != nil {
		return err
	}
	question := strings.TrimSpace(req.Question)
	switch {
	case req.LogID < 1:
		return errorf(http.StatusBadRequest, "log_id must be a positive integer")
	case question == "":
		return errorf(http.StatusBadRequest, "question is required")
	case utf8.RuneCountInString(question) > maxQuestionLen:
		return errorf(http.StatusBadRequest, "question must be at most %d characters", maxQuestionLen)
	case !validSessionID(req.SessionID):
		return errorf(http.StatusBadRequest,
			"session_id may contain only letters, digits, '.', '_' and '-', at most %d characters", maxSessionIDLen)
	}
	actor, err := actorFrom(r)
	if err != nil {
		return err
	}

	if _, err := s.logs.GetLog(r.Context(), req.LogID); errors.Is(err, store.ErrNotFound) {
		return errorf(http.StatusNotFound, "event log %d not found", req.LogID)
	} else if err != nil {
		return fmt.Errorf("getting event log %d: %w", req.LogID, err)
	}

	rc := http.NewResponseController(w)
	if err := rc.SetWriteDeadline(time.Now().Add(askWriteDeadline)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return fmt.Errorf("extending write deadline: %w", err)
	}

	answer, err := s.agent.Ask(r.Context(), agent.Question{
		LogID:     req.LogID,
		Text:      question,
		SessionID: req.SessionID,
		Actor:     actor,
	})
	switch {
	case errors.Is(err, agent.ErrTimeout):
		s.logger.WarnContext(r.Context(), "agent timed out", "log_id", req.LogID, "err", err)
		return errorf(http.StatusGatewayTimeout, "the agent did not finish within its time limit; try a narrower question")
	case errors.Is(err, agent.ErrModel):
		s.logger.ErrorContext(r.Context(), "language model failed", "log_id", req.LogID, "err", err)
		return errorf(http.StatusBadGateway, "the language model failed; please try again")
	case err != nil:
		return fmt.Errorf("answering question about log %d: %w", req.LogID, err)
	}

	s.writeJSON(w, http.StatusOK, answer)
	return nil
}

// actorFrom reads the X-Actor header. There is no login in this project,
// so the header only labels audit entries; it is not proof of identity.
func actorFrom(r *http.Request) (string, error) {
	actor := strings.TrimSpace(r.Header.Get("X-Actor"))
	if actor == "" {
		return "anonymous", nil
	}
	if utf8.RuneCountInString(actor) > maxActorLen || strings.ContainsFunc(actor, unicode.IsControl) {
		return "", errorf(http.StatusBadRequest, "X-Actor must be at most %d printable characters", maxActorLen)
	}
	return actor, nil
}

// validSessionID accepts "" (no session) or a short ID of safe characters.
func validSessionID(id string) bool {
	if len(id) > maxSessionIDLen {
		return false
	}
	for _, c := range id {
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-'
		if !ok {
			return false
		}
	}
	return true
}
