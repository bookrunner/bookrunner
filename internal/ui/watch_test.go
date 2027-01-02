package ui

import (
	"context"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"
)

type hangReader struct{}

func (hangReader) Get(ctx context.Context, _ client.ObjectKey, _ client.Object, _ ...client.GetOption) error {
	<-ctx.Done()
	return ctx.Err()
}

func (hangReader) List(ctx context.Context, _ client.ObjectList, _ ...client.ListOption) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestAPIChecksTimeout(t *testing.T) {
	store := NewStore()
	now := time.Now().UTC()
	start := time.Now()
	CheckAPI(context.Background(), hangReader{}, store, "runbooks", now)
	PollLease(context.Background(), hangReader{}, store, "bookrunner-system", now)
	if time.Since(start) > 12*time.Second {
		t.Fatalf("checks took %s", time.Since(start))
	}
	if store.Snapshot(now.Add(31*time.Second)).Stale != true {
		t.Fatal("timed out API check did not become stale")
	}
}
