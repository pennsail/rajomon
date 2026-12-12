package rajomon

import (
	"context"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const clientTestMethod = "Foo"

// newTestClient returns an end-user PriceTable with the given balance, a price
// of 0 (so every request passes the price check), uniform token strategy and no
// clientTimeOut (rateLimitWaiting false). The refill interval is long enough
// that the balance only changes when a test changes it.
func newTestClient(t *testing.T, balance int64) *PriceTable {
	t.Helper()
	pt := NewRajomon("client", map[string][]string{clientTestMethod: {"node-1"}}, map[string]interface{}{
		"rateLimiting":    true,
		"tokensLeft":      balance,
		"initprice":       int64(0),
		"tokenUpdateRate": time.Hour,
		"tokenStrategy":   "uniform",
	})
	pt.priceTableMap.Store(clientTestMethod, int64(0))
	return pt
}

func clientCtx() context.Context {
	return metadata.AppendToOutgoingContext(context.Background(), "method", clientTestMethod)
}

// recordingInvoker answers OK and adds the tokens attached to the request to *attached.
func recordingInvoker(attached *int64) grpc.UnaryInvoker {
	return func(ctx context.Context, method string, req, reply interface{}, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
		md, _ := metadata.FromOutgoingContext(ctx)
		v := md.Get("tokens")
		if len(v) != 1 {
			return status.Errorf(codes.Internal, "want one tokens value, got %v", v)
		}
		n, err := strconv.ParseInt(v[0], 10, 64)
		if err != nil {
			return err
		}
		atomic.AddInt64(attached, n)
		return nil
	}
}

// A request that passes the price check removes the tokens it carries from the
// client's balance.
func TestUnaryInterceptorEnduser_DeductsAttachedTokens(t *testing.T) {
	const start = int64(1000)
	pt := newTestClient(t, start)

	var total int64
	for i := 0; i < 50; i++ {
		before := pt.GetTokensLeft()
		var attached int64
		if err := pt.UnaryInterceptorEnduser(clientCtx(), "/Foo", nil, nil, nil, recordingInvoker(&attached)); err != nil {
			t.Fatalf("call %d: unexpected error %v", i, err)
		}
		if got := pt.GetTokensLeft(); got != before-attached {
			t.Fatalf("call %d: balance %d -> %d, but the request carried %d tokens", i, before, got, attached)
		}
		total += attached
	}
	if total == 0 {
		t.Fatal("no tokens were attached to any request")
	}
}

// Deductions from concurrent requests and a concurrent refill are not lost:
// final balance = start + refilled - attached. Run with -race.
func TestUnaryInterceptorEnduser_ConcurrentDeduction(t *testing.T) {
	const start = int64(50_000)
	const workers, callsPerWorker = 200, 50
	pt := newTestClient(t, start)

	var attached, refilled, drops int64
	stop := make(chan struct{})
	var refillWG sync.WaitGroup
	refillWG.Add(1)
	go func() { // stands in for tokenRefill
		defer refillWG.Done()
		for {
			select {
			case <-stop:
				return
			default:
				pt.AddTokens(10)
				atomic.AddInt64(&refilled, 10)
			}
		}
	}()

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < callsPerWorker; i++ {
				err := pt.UnaryInterceptorEnduser(clientCtx(), "/Foo", nil, nil, nil, recordingInvoker(&attached))
				if err != nil {
					// a request can lose a race for the balance and be dropped locally
					if status.Code(err) != codes.ResourceExhausted {
						t.Errorf("unexpected error %v", err)
					}
					atomic.AddInt64(&drops, 1)
				}
			}
		}()
	}
	wg.Wait()
	close(stop)
	refillWG.Wait()

	got := pt.GetTokensLeft()
	if got < 0 {
		t.Fatalf("balance went negative: %d", got)
	}
	if want := start + refilled - attached; got != want {
		t.Fatalf("final balance %d, want %d = start %d + refilled %d - attached %d (local drops %d)",
			got, want, start, refilled, attached, drops)
	}
}
