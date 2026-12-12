package rajomon

import (
	"context"
	"math/rand"
	"sync"
	"testing"
)

func newAdditiveTable(callMap map[string][]string) *PriceTable {
	return NewRajomon("node-1", callMap, map[string]interface{}{
		"priceAggregation": "additive",
		"initprice":        int64(0),
	})
}

func dsPrice(t *testing.T, pt *PriceTable, method string) int64 {
	t.Helper()
	p, err := pt.RetrieveDSPrice(context.Background(), method)
	if err != nil {
		t.Fatalf("RetrieveDSPrice(%s): %v", method, err)
	}
	return p
}

// A node called by two methods is counted once in each method's downstream price.
func TestUpdateDownstreamPrice_AdditiveSharedNode(t *testing.T) {
	pt := newAdditiveTable(map[string][]string{
		"A": {"X", "S"},
		"B": {"S"},
	})
	ctx := context.Background()
	steps := []struct {
		method, node string
		price        int64
		wantA, wantB int64
	}{
		{"A", "S", 10, 10, 10},
		{"B", "S", 10, 10, 10},
		{"A", "X", 5, 15, 10},
		{"B", "S", 30, 35, 30},
		{"A", "S", 0, 5, 0},
	}
	for i, s := range steps {
		if _, err := pt.UpdateDownstreamPrice(ctx, s.method, s.node, s.price); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		if a, b := dsPrice(t, pt, "A"), dsPrice(t, pt, "B"); a != s.wantA || b != s.wantB {
			t.Fatalf("step %d (%s-%s = %d): A = %d, B = %d; want %d, %d", i, s.method, s.node, s.price, a, b, s.wantA, s.wantB)
		}
	}
}

// Concurrent responses from different downstream nodes do not lose updates:
// afterwards the downstream price equals the sum of the nodes' latest prices.
func TestUpdateDownstreamPrice_AdditiveConcurrent(t *testing.T) {
	nodes := []string{"X", "Y", "Z"}
	pt := newAdditiveTable(map[string][]string{"A": nodes})
	ctx := context.Background()

	var wg sync.WaitGroup
	for g := 0; g < 48; g++ {
		wg.Add(1)
		go func(seed int64) {
			defer wg.Done()
			r := rand.New(rand.NewSource(seed))
			for i := 0; i < 2000; i++ {
				_, _ = pt.UpdateDownstreamPrice(ctx, "A", nodes[r.Intn(len(nodes))], r.Int63n(1000))
			}
		}(int64(g))
	}
	wg.Wait()

	// one final response per node with known prices
	var want int64
	for i, n := range nodes {
		p := int64(100 * (i + 1))
		if _, err := pt.UpdateDownstreamPrice(ctx, "A", n, p); err != nil {
			t.Fatal(err)
		}
		want += p
	}
	if got := dsPrice(t, pt, "A"); got != want {
		t.Fatalf("downstream price of A = %d; want %d (sum of node prices)", got, want)
	}
}
