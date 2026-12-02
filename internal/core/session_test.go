package core

import (
	"context"
	"sync"
	"testing"
	"time"

	"momo/internal/comm"
)

func TestSessionBargeInRetainsUnrepliedBatchWithoutDuplicates(t *testing.T) {
	turn1Started := make(chan struct{})
	turn1Cancelled := make(chan struct{})
	turn2Done := make(chan []comm.Message, 1)

	var callCount int
	var mu sync.Mutex

	sess := NewSession(
		"dm:zhangsan",
		func() time.Duration { return time.Hour },
		func(ctx context.Context, _ string, batch []comm.Message, tryMarkSent func() bool) {
			mu.Lock()
			callCount++
			n := callCount
			mu.Unlock()

			if n == 1 {
				close(turn1Started)
				<-ctx.Done()
				// Cancelled before sending any bubble -> tryMarkSent must return false
				if tryMarkSent() {
					t.Errorf("expected tryMarkSent=false after cancellation")
				}
				close(turn1Cancelled)
				return
			}
			// Turn 2 sends successfully
			if !tryMarkSent() {
				t.Errorf("expected tryMarkSent=true on turn 2")
			}
			turn2Done <- batch
		},
		nil,
	)
	defer sess.Stop()

	// Turn 1 starts with [m1, m2]
	sess.EnqueueBatch([]comm.Message{
		{ID: "m1", ConvKey: "dm:zhangsan"},
		{ID: "m2", ConvKey: "dm:zhangsan"},
	})

	select {
	case <-turn1Started:
	case <-time.After(time.Second):
		t.Fatal("turn 1 did not start")
	}

	// Barge-in before Turn 1 sends anything
	sess.NotifyInbound()

	select {
	case <-turn1Cancelled:
	case <-time.After(time.Second):
		t.Fatal("turn 1 was not cancelled on barge-in")
	}

	// Next batch arrives with [m2 (duplicate), m3] -> must merge to [m1, m2, m3]
	sess.EnqueueBatch([]comm.Message{
		{ID: "m2", ConvKey: "dm:zhangsan"},
		{ID: "m3", ConvKey: "dm:zhangsan"},
	})

	select {
	case got := <-turn2Done:
		if len(got) != 3 || got[0].ID != "m1" || got[1].ID != "m2" || got[2].ID != "m3" {
			t.Fatalf("expected merged [m1 m2 m3], got %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("turn 2 did not complete")
	}
}

func TestSessionBargeInDoesNotCarryAlreadyRepliedBatch(t *testing.T) {
	turn1Sent := make(chan struct{})
	turn2Done := make(chan []comm.Message, 1)

	var callCount int
	var mu sync.Mutex

	sess := NewSession(
		"dm:zhangsan",
		func() time.Duration { return time.Hour },
		func(ctx context.Context, _ string, batch []comm.Message, tryMarkSent func() bool) {
			mu.Lock()
			callCount++
			n := callCount
			mu.Unlock()

			if n == 1 {
				// Simulate having already sent bubble #1 before being interrupted during bubble #2 delay
				if !tryMarkSent() {
					t.Errorf("expected tryMarkSent=true")
				}
				close(turn1Sent)
				<-ctx.Done()
				return
			}
			turn2Done <- batch
		},
		nil,
	)
	defer sess.Stop()

	sess.EnqueueBatch([]comm.Message{{ID: "m1", ConvKey: "dm:zhangsan"}})
	<-turn1Sent

	// Barge-in AFTER bubble #1 was sent -> m1 must NOT be re-carried
	sess.NotifyInbound()
	sess.EnqueueBatch([]comm.Message{{ID: "m2", ConvKey: "dm:zhangsan"}})

	select {
	case got := <-turn2Done:
		if len(got) != 1 || got[0].ID != "m2" {
			t.Fatalf("expected only [m2] after already-replied turn, got %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("turn 2 did not complete")
	}
}
