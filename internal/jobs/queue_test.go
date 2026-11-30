package jobs_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"testing"

	"github.com/redis/go-redis/v9"

	"github.com/ketki-mude/processlens/internal/jobs"
)

// fakeStore records spec job status changes.
type fakeStore struct {
	queued []int64
	failed map[int64]string
}

func (f *fakeStore) QueueSpecJob(_ context.Context, runID int64) error {
	f.queued = append(f.queued, runID)
	return nil
}

func (f *fakeStore) FailSpecJob(_ context.Context, runID int64, reason string) error {
	if f.failed == nil {
		f.failed = map[int64]string{}
	}
	f.failed[runID] = reason
	return nil
}

// testRedis connects to TEST_REDIS_URL, or skips the test.
func testRedis(t *testing.T) *redis.Client {
	t.Helper()
	url := os.Getenv("TEST_REDIS_URL")
	if url == "" {
		t.Skip("TEST_REDIS_URL is not set; skipping Redis test (run `make test`)")
	}
	opts, err := redis.ParseURL(url)
	if err != nil {
		t.Fatalf("parsing TEST_REDIS_URL: %v", err)
	}
	rdb := redis.NewClient(opts)
	t.Cleanup(func() {
		if err := rdb.Close(); err != nil {
			t.Errorf("closing Redis client: %v", err)
		}
	})
	return rdb
}

func TestRequestSpec(t *testing.T) {
	rdb := testRedis(t)
	ctx := t.Context()
	stream := fmt.Sprintf("test:spec-jobs:%x", rand.Uint64()) // isolated per test
	t.Cleanup(func() { rdb.Del(context.Background(), stream) })

	st := &fakeStore{}
	q := jobs.NewQueue(rdb, st, stream)

	if err := q.RequestSpec(ctx, 7); err != nil {
		t.Fatalf("RequestSpec() error: %v", err)
	}
	if err := q.RequestEmbedding(ctx, 12); err != nil {
		t.Fatalf("RequestEmbedding() error: %v", err)
	}

	msgs, err := rdb.XRange(ctx, stream, "-", "+").Result()
	if err != nil {
		t.Fatalf("reading stream: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("stream has %d messages, want 2", len(msgs))
	}
	if v := msgs[0].Values; v["type"] != jobs.TypeWriteSpec || v["run_id"] != "7" || v["attempt"] != "1" {
		t.Errorf("first message = %v, want a write_spec job for run 7", v)
	}
	if v := msgs[1].Values; v["type"] != jobs.TypeEmbedSpec || v["spec_id"] != "12" {
		t.Errorf("second message = %v, want an embed_spec job for spec 12", v)
	}
	if len(st.queued) != 1 || st.queued[0] != 7 {
		t.Errorf("queued status rows = %v, want [7]", st.queued)
	}
}

func TestRequestSpecMarksFailureWhenRedisIsDown(t *testing.T) {
	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1}) // nothing listens on port 1
	t.Cleanup(func() { _ = rdb.Close() })

	st := &fakeStore{}
	err := jobs.NewQueue(rdb, st, "unused").RequestSpec(t.Context(), 9)

	if err == nil {
		t.Fatal("RequestSpec() error = nil, want a connection error")
	}
	if st.failed[9] == "" {
		t.Errorf("the spec job was not marked failed: %v", st.failed)
	}
}
