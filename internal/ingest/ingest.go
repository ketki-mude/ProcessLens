// Package ingest validates incoming events and stores them.
package ingest

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/ketki-mude/processlens/internal/eventlog"
)

// Limits on what one request may contain.
const (
	MaxEvents          = 100_000 // events per request
	maxTextLength      = 256     // case_id, activity, resource (characters)
	maxAttributes      = 50      // attributes per event
	maxAttrKeyLength   = 64
	maxAttrValueLength = 1024
)

// Store is the storage the ingest service needs. It is defined here, where
// it is used, so tests can pass a fake; *store.Store satisfies it.
type Store interface {
	InsertEvents(ctx context.Context, logID int64, events []eventlog.Event) (int64, error)
}

// Service validates events and hands valid batches to a Store.
type Service struct {
	store Store
}

// NewService returns a Service that writes to store.
func NewService(store Store) *Service {
	return &Service{store: store}
}

// Ingest validates every event and then stores them all in one batch.
// If any event is invalid, nothing is stored and a *ValidationError is
// returned. Storage errors (such as store.ErrNotFound) are wrapped.
func (s *Service) Ingest(ctx context.Context, logID int64, events []eventlog.Event) (int64, error) {
	if err := Validate(events); err != nil {
		return 0, err
	}
	n, err := s.store.InsertEvents(ctx, logID, events)
	if err != nil {
		return 0, fmt.Errorf("storing events: %w", err)
	}
	return n, nil
}

// ValidationError describes the first problem found in a batch.
type ValidationError struct {
	Index   int // 0-based position of the bad event, or -1 for the whole batch
	Message string
}

func (e *ValidationError) Error() string {
	if e.Index < 0 {
		return e.Message
	}
	return fmt.Sprintf("event %d: %s", e.Index+1, e.Message)
}

// Validate checks a batch and returns a *ValidationError for the first
// problem, or nil if every event is valid.
func Validate(events []eventlog.Event) error {
	if len(events) == 0 {
		return &ValidationError{Index: -1, Message: "no events to ingest"}
	}
	if len(events) > MaxEvents {
		return &ValidationError{Index: -1, Message: fmt.Sprintf("too many events: %d (limit %d per request)", len(events), MaxEvents)}
	}
	for i, e := range events {
		if msg := checkEvent(e); msg != "" {
			return &ValidationError{Index: i, Message: msg}
		}
	}
	return nil
}

// checkEvent returns a description of the first problem, or "".
func checkEvent(e eventlog.Event) string {
	if msg := checkText("case_id", e.CaseID, true, maxTextLength); msg != "" {
		return msg
	}
	if msg := checkText("activity", e.Activity, true, maxTextLength); msg != "" {
		return msg
	}
	if e.Timestamp.IsZero() {
		return "timestamp is required"
	}
	if msg := checkText("resource", e.Resource, false, maxTextLength); msg != "" {
		return msg
	}

	if len(e.Attributes) > maxAttributes {
		return fmt.Sprintf("too many attributes: %d (limit %d)", len(e.Attributes), maxAttributes)
	}
	// Map order is random in Go; sorting the keys makes the reported
	// problem the same on every run.
	for _, key := range slices.Sorted(maps.Keys(e.Attributes)) {
		if msg := checkText("attribute name", key, true, maxAttrKeyLength); msg != "" {
			return msg
		}
		if msg := checkText("attribute "+key, e.Attributes[key], false, maxAttrValueLength); msg != "" {
			return msg
		}
	}
	return ""
}

// checkText validates one string field. PostgreSQL text can't hold invalid
// UTF-8 or NUL bytes, so those are rejected here with a clear message
// instead of failing later in the database.
func checkText(field, value string, required bool, maxLen int) string {
	switch {
	case required && strings.TrimSpace(value) == "":
		return field + " is required"
	case !utf8.ValidString(value):
		return field + " is not valid UTF-8"
	case strings.ContainsRune(value, 0):
		return field + " contains a NUL byte"
	case utf8.RuneCountInString(value) > maxLen:
		return fmt.Sprintf("%s is longer than %d characters", field, maxLen)
	}
	return ""
}
