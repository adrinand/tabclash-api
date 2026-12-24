package scheduling

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
)

type fakeStore struct {
	jobs            []Job
	requeued        int
	requeueMax      int
	completed       []uuid.UUID
	completeWorkers []string
	completeErr     error
	failed          []uuid.UUID
	failWorkers     []string
	failRetry       []*time.Time
	failMsg         []string
	failErr         error
	claimErr        error
}

func (f *fakeStore) RequeueStale(_ context.Context, _ time.Time, _ time.Duration, maxAttempts int) error {
	f.requeued++
	f.requeueMax = maxAttempts
	return nil
}

func (f *fakeStore) ClaimJob(context.Context, string, time.Time) (Job, bool, error) {
	if f.claimErr != nil {
		return Job{}, false, f.claimErr
	}
	if len(f.jobs) == 0 {
		return Job{}, false, nil
	}
	job := f.jobs[0]
	f.jobs = f.jobs[1:]
	return job, true, nil
}

func (f *fakeStore) CompleteJob(_ context.Context, jobID uuid.UUID, workerID string, _ time.Time) error {
	f.completed = append(f.completed, jobID)
	f.completeWorkers = append(f.completeWorkers, workerID)
	return f.completeErr
}

func (f *fakeStore) FailJob(_ context.Context, jobID uuid.UUID, workerID string, _ time.Time, retryAt *time.Time, message string) error {
	f.failed = append(f.failed, jobID)
	f.failWorkers = append(f.failWorkers, workerID)
	f.failRetry = append(f.failRetry, retryAt)
	f.failMsg = append(f.failMsg, message)
	return f.failErr
}

type fakeRating struct {
	matchID uuid.UUID
	calls   int
	err     error
}

func (f *fakeRating) Apply(_ context.Context, matchID uuid.UUID) error {
	f.calls++
	f.matchID = matchID
	return f.err
}

type fakeEngagement struct {
	validCalls  []uuid.UUID
	confirm     []uuid.UUID
	confirmUser []uuid.UUID
	backfills   int
}

func (f *fakeEngagement) ProcessMatchValid(_ context.Context, matchID uuid.UUID) error {
	f.validCalls = append(f.validCalls, matchID)
	return nil
}

func (f *fakeEngagement) ProcessConfirmation(_ context.Context, matchID, userID uuid.UUID) error {
	f.confirm = append(f.confirm, matchID)
	f.confirmUser = append(f.confirmUser, userID)
	return nil
}

func (f *fakeEngagement) Backfill(context.Context) error {
	f.backfills++
	return nil
}

type fakeLifecycle struct {
	reminded, expired, autoValidated []uuid.UUID
}

func (f *fakeLifecycle) RemindOpenMatch(_ context.Context, matchID uuid.UUID, _ time.Time) error {
	f.reminded = append(f.reminded, matchID)
	return nil
}

func (f *fakeLifecycle) ExpireMatch(_ context.Context, matchID uuid.UUID, _ time.Time) error {
	f.expired = append(f.expired, matchID)
	return nil
}

func (f *fakeLifecycle) AutoValidateMatch(_ context.Context, matchID uuid.UUID, _ time.Time) error {
	f.autoValidated = append(f.autoValidated, matchID)
	return nil
}

func testRunner(store Store, rating *fakeRating, engagement *fakeEngagement, lifecycle *fakeLifecycle) *Runner {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	runner := NewRunner(store, rating, engagement, lifecycle, Config{
		PollInterval: time.Second,
		LockTimeout:  time.Minute,
		MaxAttempts:  3,
		RetryBackoff: 10 * time.Second,
		WorkerID:     "worker-1",
	}, slog.New(slog.NewTextHandler(testWriter{}, nil)))
	runner.now = func() time.Time { return now }
	return runner
}

type testWriter struct{}

func (testWriter) Write(p []byte) (int, error) { return len(p), nil }

func TestRunnerDispatchesAllJobKinds(t *testing.T) {
	matchID, userID := uuid.New(), uuid.New()
	store := &fakeStore{jobs: []Job{
		{ID: uuid.New(), Kind: "match_reminder", Payload: mustJSON(t, map[string]any{"match_id": matchID}), Attempts: 1},
		{ID: uuid.New(), Kind: "match_expiry", Payload: mustJSON(t, map[string]any{"match_id": matchID}), Attempts: 1},
		{ID: uuid.New(), Kind: "result_auto_validate", Payload: mustJSON(t, map[string]any{"match_id": matchID}), Attempts: 1},
		{ID: uuid.New(), Kind: "rating_apply", Payload: mustJSON(t, map[string]any{"match_id": matchID}), Attempts: 1},
		{ID: uuid.New(), Kind: "engagement_match_valid", Payload: mustJSON(t, map[string]any{"match_id": matchID}), Attempts: 1},
		{ID: uuid.New(), Kind: "engagement_confirmation", Payload: mustJSON(t, map[string]any{"match_id": matchID, "user_id": userID}), Attempts: 1},
		{ID: uuid.New(), Kind: "achievement_backfill", Payload: json.RawMessage(`{}`), Attempts: 1},
	}}
	rating := &fakeRating{}
	engagement := &fakeEngagement{}
	lifecycle := &fakeLifecycle{}
	runner := testRunner(store, rating, engagement, lifecycle)
	ctx := context.Background()
	for i := 0; i < 7; i++ {
		processed, err := runner.ProcessNext(ctx)
		if err != nil || !processed {
			t.Fatalf("ProcessNext(%d) = %v, %v", i, processed, err)
		}
	}
	if len(store.completed) != 7 || len(store.failed) != 0 {
		t.Errorf("completed=%d failed=%d, want 7/0", len(store.completed), len(store.failed))
	}
	if len(lifecycle.reminded) != 1 || lifecycle.reminded[0] != matchID ||
		len(lifecycle.expired) != 1 || lifecycle.expired[0] != matchID ||
		len(lifecycle.autoValidated) != 1 || lifecycle.autoValidated[0] != matchID {
		t.Errorf("lifecycle calls = reminded %v expired %v auto %v", lifecycle.reminded, lifecycle.expired, lifecycle.autoValidated)
	}
	if rating.calls != 1 || rating.matchID != matchID {
		t.Errorf("rating call = %d %v, want match %v", rating.calls, rating.matchID, matchID)
	}
	if len(engagement.validCalls) != 1 || engagement.validCalls[0] != matchID ||
		len(engagement.confirm) != 1 || engagement.confirm[0] != matchID || engagement.confirmUser[0] != userID ||
		engagement.backfills != 1 {
		t.Errorf("engagement calls = %+v", engagement)
	}
}

func TestRunnerRetriesAndFails(t *testing.T) {
	matchID := uuid.New()
	store := &fakeStore{jobs: []Job{
		{ID: uuid.New(), Kind: "rating_apply", Payload: mustJSON(t, map[string]any{"match_id": matchID}), Attempts: 1},
		{ID: uuid.New(), Kind: "unknown_kind", Payload: json.RawMessage(`{}`), Attempts: 3},
		{ID: uuid.New(), Kind: "rating_apply", Payload: json.RawMessage(`not-json`), Attempts: 3},
	}}
	rating := &fakeRating{err: errors.New("rating failed")}
	runner := testRunner(store, rating, &fakeEngagement{}, &fakeLifecycle{})
	ctx := context.Background()

	// Retryable failure schedules a backoff retry.
	if processed, err := runner.ProcessNext(ctx); err != nil || !processed {
		t.Fatalf("ProcessNext() = %v, %v", processed, err)
	}
	if len(store.failed) != 1 || store.failRetry[0] == nil || store.failRetry[0].Equal(time.Time{}) {
		t.Fatalf("failed = %v retry = %v, want scheduled retry", store.failed, store.failRetry)
	}
	// Unknown job at max attempts fails permanently.
	if processed, err := runner.ProcessNext(ctx); err != nil || !processed {
		t.Fatalf("ProcessNext(unknown) = %v, %v", processed, err)
	}
	if store.failRetry[1] != nil {
		t.Errorf("max attempt failure retryAt = %v, want nil", store.failRetry[1])
	}
	// Malformed rating payload fails permanently.
	if processed, err := runner.ProcessNext(ctx); err != nil || !processed {
		t.Fatalf("ProcessNext(bad payload) = %v, %v", processed, err)
	}
	if store.failRetry[2] != nil {
		t.Errorf("bad payload retryAt = %v, want nil", store.failRetry[2])
	}
	// No more jobs reports processed=false.
	if processed, err := runner.ProcessNext(ctx); err != nil || processed {
		t.Errorf("ProcessNext(empty) = %v, %v; want false, nil", processed, err)
	}
}

func TestRunnerDrainRequeuesStaleAndStops(t *testing.T) {
	store := &fakeStore{}
	runner := testRunner(store, &fakeRating{}, &fakeEngagement{}, &fakeLifecycle{})
	runner.drain(context.Background())
	if store.requeued != 1 || store.requeueMax != 3 {
		t.Errorf("RequeueStale calls = %d maxAttempts=%d, want 1/3", store.requeued, store.requeueMax)
	}
}

func TestRunnerTreatsLostLeaseAsNonFatal(t *testing.T) {
	matchID := uuid.New()
	store := &fakeStore{
		jobs: []Job{
			{ID: uuid.New(), Kind: "rating_apply", Payload: mustJSON(t, map[string]any{"match_id": matchID}), Attempts: 1},
			{ID: uuid.New(), Kind: "unknown_kind", Payload: json.RawMessage(`{}`), Attempts: 1},
		},
		completeErr: ErrJobLeaseLost,
		failErr:     ErrJobLeaseLost,
	}
	runner := testRunner(store, &fakeRating{}, &fakeEngagement{}, &fakeLifecycle{})
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		processed, err := runner.ProcessNext(ctx)
		if err != nil || !processed {
			t.Fatalf("ProcessNext(%d) = %v, %v; want true, nil", i, processed, err)
		}
	}
	if len(store.completeWorkers) != 1 || store.completeWorkers[0] != "worker-1" {
		t.Errorf("complete workers = %v, want worker-1", store.completeWorkers)
	}
	if len(store.failWorkers) != 1 || store.failWorkers[0] != "worker-1" {
		t.Errorf("fail workers = %v, want worker-1", store.failWorkers)
	}
}

func mustJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal job payload: %v", err)
	}
	return raw
}
