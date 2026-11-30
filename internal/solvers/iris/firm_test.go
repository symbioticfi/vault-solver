package iris

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/symbioticfi/merkle-executor/sdk/transaction"
)

type busySender struct{ ready atomic.Bool }

func (s *busySender) Available() bool { return s.ready.Load() }
func (s *busySender) LaneReady() bool { return s.ready.Load() }
func (*busySender) SendAsync(context.Context, transaction.Request) (<-chan transaction.Result, bool) {
	panic("lane check must not send a transaction")
}

func TestFirmAdmissionWaitsForLaneOrDeadline(t *testing.T) {
	sender := &busySender{}
	solver := &Solver{sender: sender}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	ready := make(chan bool, 1)
	go func() { ready <- solver.waitFirmLane(t.Context(), ctx) }()
	select {
	case <-ready:
		t.Fatal("busy lane ended admission")
	case <-time.After(2 * lanePoll):
	}
	sender.ready.Store(true)
	if !<-ready {
		t.Fatal("request was lost while the lane was busy")
	}

	sender.ready.Store(false)
	expired, stop := context.WithTimeout(t.Context(), time.Millisecond)
	defer stop()
	if solver.waitFirmLane(t.Context(), expired) {
		t.Fatal("expired request was admitted")
	}
}
