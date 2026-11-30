package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/ketki-mude/processlens/internal/eventlog"
)

// postBatchSize is how many events go into one POST /api/logs/{id}/events.
const postBatchSize = 1000

// postEvents creates an event log through the ingest API at baseURL and
// sends events to it in batches. It returns the new log's ID.
func postEvents(ctx context.Context, client *http.Client, baseURL, logName string, events []eventlog.Event) (int64, error) {
	var created struct {
		ID int64 `json:"id"`
	}
	if err := doJSON(ctx, client, http.MethodPost, baseURL+"/api/logs", map[string]string{"name": logName}, &created); err != nil {
		return 0, fmt.Errorf("creating event log: %w", err)
	}

	url := fmt.Sprintf("%s/api/logs/%d/events", baseURL, created.ID)
	for start := 0; start < len(events); start += postBatchSize {
		end := min(start+postBatchSize, len(events))
		batch := map[string][]eventlog.Event{"events": events[start:end]}
		if err := doJSON(ctx, client, http.MethodPost, url, batch, nil); err != nil {
			return created.ID, fmt.Errorf("posting events %d-%d to log %d: %w", start+1, end, created.ID, err)
		}
	}
	return created.ID, nil
}

// runInfo is the part of the API's run representation the generator needs.
type runInfo struct {
	ID        int64  `json:"id"`
	Status    string `json:"status"`
	Error     string `json:"error"`
	CaseCount int    `json:"case_count"`
}

// discoverLog starts a discovery run for logID and polls it every pollEvery
// until it succeeds or fails (or ctx ends).
func discoverLog(ctx context.Context, client *http.Client, baseURL string, logID int64, pollEvery time.Duration) (runInfo, error) {
	var run runInfo
	if err := doJSON(ctx, client, http.MethodPost, fmt.Sprintf("%s/api/logs/%d/discover", baseURL, logID), struct{}{}, &run); err != nil {
		return runInfo{}, fmt.Errorf("starting discovery for log %d: %w", logID, err)
	}

	ticker := time.NewTicker(pollEvery)
	defer ticker.Stop()
	for {
		switch run.Status {
		case "succeeded":
			return run, nil
		case "failed":
			return run, fmt.Errorf("discovery run %d failed: %s", run.ID, run.Error)
		}

		select {
		case <-ctx.Done():
			return run, fmt.Errorf("waiting for discovery run %d: %w", run.ID, ctx.Err())
		case <-ticker.C:
		}
		if err := doJSON(ctx, client, http.MethodGet, fmt.Sprintf("%s/api/runs/%d", baseURL, run.ID), nil, &run); err != nil {
			return run, fmt.Errorf("checking discovery run %d: %w", run.ID, err)
		}
	}
}

// doJSON sends a request (with body as JSON, if not nil). On a 2xx reply it
// decodes the response into out (if out is not nil); otherwise it returns
// the API's error message.
func doJSON(ctx context.Context, client *http.Client, method, url string, body, out any) error {
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encoding request: %w", err)
		}
		payload = bytes.NewReader(encoded)
	}

	req, err := http.NewRequestWithContext(ctx, method, url, payload)
	if err != nil {
		return fmt.Errorf("building request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("sending request: %w", err)
	}
	defer func() {
		// The body has been read (or abandoned on error) by this point; a
		// failure to close it leaves nothing we could do differently.
		_ = resp.Body.Close()
	}()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("server replied %s%s", resp.Status, apiErrorMessage(resp.Body))
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decoding response: %w", err)
	}
	return nil
}

// apiErrorMessage extracts ": <message>" from an {"error": "..."} body, or
// returns "" if the body isn't in that shape.
func apiErrorMessage(body io.Reader) string {
	var reply struct {
		Error string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(body, 1<<20)).Decode(&reply); err != nil || reply.Error == "" {
		return ""
	}
	return ": " + reply.Error
}
