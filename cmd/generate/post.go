package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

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
	if err := postJSON(ctx, client, baseURL+"/api/logs", map[string]string{"name": logName}, &created); err != nil {
		return 0, fmt.Errorf("creating event log: %w", err)
	}

	url := fmt.Sprintf("%s/api/logs/%d/events", baseURL, created.ID)
	for start := 0; start < len(events); start += postBatchSize {
		end := min(start+postBatchSize, len(events))
		batch := map[string][]eventlog.Event{"events": events[start:end]}
		if err := postJSON(ctx, client, url, batch, nil); err != nil {
			return created.ID, fmt.Errorf("posting events %d-%d to log %d: %w", start+1, end, created.ID, err)
		}
	}
	return created.ID, nil
}

// postJSON sends body as JSON. On a 2xx reply it decodes the response into
// out (if out is not nil); otherwise it returns the API's error message.
func postJSON(ctx context.Context, client *http.Client, url string, body, out any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("encoding request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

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
