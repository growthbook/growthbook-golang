package growthbook

import (
	"context"
	"strconv"
	"testing"
)

type benchProduct struct {
	SKU   string
	Score float64
}

// benchLists returns two rankings of size items. overlap is the share of
// each list that the other also has, at a different position.
func benchLists(size int, overlap float64) map[string][]benchProduct {
	shared := int(float64(size) * overlap)
	lists := map[string][]benchProduct{}
	for i := 0; i < size; i++ {
		lists["popular"] = append(lists["popular"], benchProduct{SKU: "sku-" + strconv.Itoa(i)})
	}
	for i := 0; i < size; i++ {
		// The shared items first, in an order unlike the first list's
		n := (i*7919 + 13) % size
		if i >= shared {
			n = size + i
		}
		lists["buyers"] = append(lists["buyers"], benchProduct{SKU: "sku-" + strconv.Itoa(n)})
	}
	return lists
}

func benchOptions(lists map[string][]benchProduct, maxItems int) InterleaveOptions[benchProduct, caseRankerConfig] {
	return InterleaveOptions[benchProduct, caseRankerConfig]{
		Key:       "search",
		RankingID: "r1",
		MaxItems:  maxItems,
		GetItemID: func(p benchProduct) string { return p.SKU },
		GetList: func(_ context.Context, config caseRankerConfig) ([]benchProduct, error) {
			return lists[config.List], nil
		},
	}
}

var benchSizes = []int{100, 1000, 10000, 100000, 1000000}

// The whole of two long lists
func BenchmarkInterleaveFullList(b *testing.B) {
	client := testInterleaveClient(b, testInterleavePayload)
	for _, size := range benchSizes {
		opts := benchOptions(benchLists(size, 0.5), 0)
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := Interleave(context.Background(), client, opts); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// One page of 50 from two long candidate lists
func BenchmarkInterleavePage(b *testing.B) {
	client := testInterleaveClient(b, testInterleavePayload)
	for _, size := range benchSizes {
		opts := benchOptions(benchLists(size, 0.5), 50)
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := Interleave(context.Background(), client, opts); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// Many requests at once, each a page of 50 from 1000 candidates, with an
// exposure callback and an event logger
func BenchmarkInterleaveParallel(b *testing.B) {
	parent := testInterleaveClient(b, testInterleavePayload,
		WithInterleaveExposureCallback(func(context.Context, *InterleaveExposure, any) {}),
		WithEventLogger(func(context.Context, string, EventProperties, *EventUserContext) {}))
	opts := benchOptions(benchLists(1000, 0.5), 50)
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		client, _ := parent.WithAttributes(Attributes{"id": "u1"})
		for pb.Next() {
			if _, err := Interleave(context.Background(), client, opts); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// The same flag evaluated on its own, for what interleaving adds to it
func BenchmarkInterleaveFlagOnlyParallel(b *testing.B) {
	parent := testInterleaveClient(b, testInterleavePayload)
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		client, _ := parent.WithAttributes(Attributes{"id": "u1"})
		for pb.Next() {
			client.EvalFeature(context.Background(), "$interleave:search")
		}
	})
}
